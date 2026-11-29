package egress

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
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

// NewClient returns an HTTP client that checks the address of each connection
// with the policy, after DNS resolution. It follows no redirect and uses no
// proxy. It makes no trace span.
func NewClient(p Policy, o Options) *http.Client {
	mp := o.MeterProvider
	if mp == nil {
		mp = otel.GetMeterProvider()
	}
	refused, _ := mp.Meter("github.com/techorionai/constellation-platform-go/egress").Int64Counter(
		"constellation.egress.refused",
		metric.WithUnit("{connection}"),
		metric.WithDescription("Connections that the egress policy refused."),
	)
	dialer := &net.Dialer{
		Timeout: orDur(o.DialTimeout, DefaultDialTimeout),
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
	maxIdle := o.MaxIdleConns
	if maxIdle <= 0 {
		maxIdle = DefaultMaxIdleConns
	}
	tr := &http.Transport{
		Proxy:                 nil,
		DialContext:           dialer.DialContext,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:   orDur(o.TLSHandshakeTimeout, DefaultTLSHandshakeTimeout),
		ResponseHeaderTimeout: orDur(o.ResponseHeaderTimeout, DefaultResponseHeaderTimeout),
		MaxIdleConns:          maxIdle,
		IdleConnTimeout:       90 * time.Second,
		ForceAttemptHTTP2:     true,
	}
	return &http.Client{
		Transport: tr,
		Timeout:   orDur(o.Timeout, DefaultTimeout),
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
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

// Kind maps an error of a request to `timeout`, `address_refused`, `tls`, or
// `connection`.
func Kind(err error) string {
	var (
		netErr  net.Error
		certErr *tls.CertificateVerificationError
		hdrErr  tls.RecordHeaderError
		alert   tls.AlertError
	)
	switch {
	case errors.Is(err, ErrAddressRefused):
		return "address_refused"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		return "timeout"
	case errors.As(err, &certErr), errors.As(err, &hdrErr), errors.As(err, &alert):
		return "tls"
	}
	return "connection"
}
