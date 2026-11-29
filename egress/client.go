package egress

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// Defaults of Options.
const (
	DefaultDialTimeout           = 5 * time.Second
	DefaultTLSHandshakeTimeout   = 5 * time.Second
	DefaultTimeout               = 15 * time.Second
	DefaultResponseHeaderTimeout = 10 * time.Second
	DefaultMaxIdleConns          = 100
)

const drainLimit = 64 << 10

// Options sets the client. A zero value gives the default.
type Options struct {
	DialTimeout           time.Duration
	TLSHandshakeTimeout   time.Duration
	Timeout               time.Duration
	ResponseHeaderTimeout time.Duration
	MaxIdleConns          int
	// MeterProvider is for the metric constellation.egress.refused. The default
	// is otel.GetMeterProvider().
	MeterProvider metric.MeterProvider
}

func orDur(v, d time.Duration) time.Duration {
	if v <= 0 {
		return d
	}
	return v
}

// Client is an HTTP client that checks the address of each connection. It
// wraps an http.Client. The errors of Do never have the path or the query of
// the URL, because a webhook URL can hold a token of the receiver.
type Client struct {
	hc *http.Client
}

// Do sends the request. The error has the scheme and the host of the URL only.
// The error keeps the cause, so errors.Is and Kind work.
func (c *Client) Do(req *http.Request) (*http.Response, error) {
	resp, err := c.hc.Do(req) //nolint:gosec // The dialer checks the address of each connection.
	if err != nil {
		return resp, redact(err)
	}
	return resp, nil
}

// CloseIdleConnections closes the idle connections of the client.
func (c *Client) CloseIdleConnections() { c.hc.CloseIdleConnections() }

// redact removes the path, the query, and the user info from the URL of a
// *url.Error.
func redact(err error) error {
	var ue *url.Error
	if !errors.As(err, &ue) {
		return err
	}
	short := "<invalid url>"
	if u, perr := url.Parse(ue.URL); perr == nil && u.Host != "" {
		short = u.Scheme + "://" + u.Host
	}
	return &url.Error{Op: ue.Op, URL: short, Err: ue.Err}
}

// NewClient returns an HTTP client that checks the address of each connection
// with the policy, after DNS resolution. It follows no redirect and uses no
// proxy. It makes no trace span.
func NewClient(p Policy, o Options) *Client {
	return newClient(p, o, defaultLookup)
}

// lookupFunc resolves a host name to IP addresses. The network is `ip`, `ip4`,
// or `ip6`.
type lookupFunc func(ctx context.Context, network, host string) ([]netip.Addr, error)

func defaultLookup(ctx context.Context, network, host string) ([]netip.Addr, error) {
	return net.DefaultResolver.LookupNetIP(ctx, network, host)
}

// newClient makes the client with a lookup function. Tests set the function.
func newClient(p Policy, o Options, lookup lookupFunc) *Client {
	mp := o.MeterProvider
	if mp == nil {
		mp = otel.GetMeterProvider()
	}
	refused, _ := mp.Meter("github.com/techorionai/constellation-platform-go/egress").Int64Counter(
		"constellation.egress.refused",
		metric.WithUnit("{connection}"),
		metric.WithDescription("Connections that the egress policy refused."),
	)
	dialTimeout := orDur(o.DialTimeout, DefaultDialTimeout)
	dialer := &net.Dialer{
		Timeout: dialTimeout,
		ControlContext: func(ctx context.Context, _, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil {
				return ErrAddressRefused
			}
			if reason := p.check(ap.Addr()); reason != "" {
				if refused != nil {
					refused.Add(ctx, 1, metric.WithAttributes(attribute.String("reason", reason)))
				}
				return ErrAddressRefused
			}
			return nil
		},
	}
	dial := func(ctx context.Context, network, address string) (net.Conn, error) {
		return dialChecked(ctx, dialer, p, lookup, network, address, dialTimeout, func(c context.Context, reason string) {
			if refused != nil {
				refused.Add(c, 1, metric.WithAttributes(attribute.String("reason", reason)))
			}
		})
	}
	maxIdle := o.MaxIdleConns
	if maxIdle <= 0 {
		maxIdle = DefaultMaxIdleConns
	}
	tr := &http.Transport{
		Proxy:                 nil,
		DialContext:           dial,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:   orDur(o.TLSHandshakeTimeout, DefaultTLSHandshakeTimeout),
		ResponseHeaderTimeout: orDur(o.ResponseHeaderTimeout, DefaultResponseHeaderTimeout),
		MaxIdleConns:          maxIdle,
		IdleConnTimeout:       90 * time.Second,
		ForceAttemptHTTP2:     true,
	}
	return &Client{hc: &http.Client{
		Transport: tr,
		Timeout:   orDur(o.Timeout, DefaultTimeout),
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}
}

// dialChecked resolves the host one time, refuses unspecified addresses and
// numeric hosts, and dials only the checked IP addresses. On some systems, Go
// changes a dial to an unspecified address into a dial to a loopback address
// before the ControlContext check runs, so the check must come before the dial.
func dialChecked(
	ctx context.Context, dialer *net.Dialer, p Policy, lookup lookupFunc, network, address string,
	timeout time.Duration, countRefused func(context.Context, string),
) (net.Conn, error) {
	opErr := func(err error) error { return &net.OpError{Op: "dial", Net: network, Err: err} }
	refuse := func(reason string) (net.Conn, error) {
		countRefused(ctx, reason)
		return nil, opErr(ErrAddressRefused)
	}
	host, portText, err := net.SplitHostPort(address)
	if err != nil {
		return nil, opErr(err)
	}
	port, err := strconv.ParseUint(portText, 10, 16)
	if err != nil {
		return nil, opErr(&net.AddrError{Err: "invalid port", Addr: address})
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var ips []netip.Addr
	if ip, perr := netip.ParseAddr(host); perr == nil {
		ips = []netip.Addr{ip}
	} else {
		if numericHost(strings.TrimRight(strings.ToLower(host), ".")) {
			return refuse(reasonAlways)
		}
		lookupNet := "ip"
		switch network {
		case "tcp4":
			lookupNet = "ip4"
		case "tcp6":
			lookupNet = "ip6"
		}
		ips, err = lookup(ctx, lookupNet, host)
		if err != nil {
			return nil, opErr(err)
		}
		if len(ips) == 0 {
			return nil, opErr(&net.DNSError{Err: "no such host", Name: host, IsNotFound: true})
		}
	}
	// Check the policy one time for the connection, so a name with several
	// refused addresses counts one refusal.
	var allowed []netip.Addr
	firstReason := ""
	for _, ip := range ips {
		if isUnspecified(ip) {
			return refuse(reasonAlways)
		}
		if reason := p.check(ip); reason != "" {
			if firstReason == "" {
				firstReason = reason
			}
			continue
		}
		allowed = append(allowed, ip)
	}
	if len(allowed) == 0 {
		return refuse(firstReason)
	}
	// Each dial gets an equal share of the time that is left, so an address that
	// hangs does not use all the time of the next addresses.
	deadline, _ := ctx.Deadline()
	var first error
	for i, ip := range allowed {
		share := time.Until(deadline) / time.Duration(len(allowed)-i)
		dctx, dcancel := context.WithTimeout(ctx, share)
		conn, derr := dialer.DialContext(dctx, network, netip.AddrPortFrom(ip.Unmap(), uint16(port)).String())
		dcancel()
		if derr == nil {
			return conn, nil
		}
		if first == nil {
			first = derr
		}
		if ctx.Err() != nil {
			break
		}
	}
	return nil, first
}

// Drain reads at most 64 KiB of the body of a response and closes it, so the
// connection can be used again. It accepts a nil response.
func Drain(resp *http.Response) {
	if resp == nil || resp.Body == nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, drainLimit))
	_ = resp.Body.Close()
}

// KindCanceled is the kind of an error that the end of a context caused, for
// example at a shutdown. It is not a failure of the receiver.
const KindCanceled = "canceled"

// Kind maps an error of a request to `canceled`, `timeout`, `address_refused`,
// `tls`, or `connection`.
func Kind(err error) string {
	var (
		netErr  net.Error
		certErr *tls.CertificateVerificationError
		hdrErr  tls.RecordHeaderError
		alert   tls.AlertError
	)
	switch {
	case errors.Is(err, context.Canceled):
		return KindCanceled
	case errors.Is(err, ErrAddressRefused):
		return "address_refused"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		return "timeout"
	case errors.As(err, &certErr), errors.As(err, &hdrErr), errors.As(err, &alert):
		return "tls"
	}
	return "connection"
}
