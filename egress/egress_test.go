package egress_test

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/techorionai/constellation-platform-go/egress"
)

func addrs(t *testing.T, list ...string) []netip.Addr {
	t.Helper()
	out := make([]netip.Addr, len(list))
	for i, s := range list {
		a, err := netip.ParseAddr(s)
		if err != nil {
			t.Fatal(err)
		}
		out[i] = a
	}
	return out
}

func prefs(list ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(list))
	for i, s := range list {
		out[i] = netip.MustParsePrefix(s)
	}
	return out
}

func checkAll(t *testing.T, p egress.Policy, wantRefused bool, list ...string) {
	t.Helper()
	for _, a := range addrs(t, list...) {
		err := p.Check(a)
		if wantRefused && !errors.Is(err, egress.ErrAddressRefused) {
			t.Errorf("%s: want refused, got %v", a, err)
		}
		if !wantRefused && err != nil {
			t.Errorf("%s: want accepted, got %v", a, err)
		}
	}
}

// U10
func TestU10DefaultPolicy(t *testing.T) {
	checkAll(t, egress.Policy{}, true,
		// group 1
		"0.0.0.0", "::", "0.1.2.3", "127.0.0.1", "127.9.9.9", "::1", "169.254.1.1", "fe80::1",
		"224.0.0.1", "ff02::1", "255.255.255.255", "240.0.0.1", "169.254.169.254", "fd00:ec2::254",
		"100.100.100.200", "::1.2.3.4", "2002::1", "2001::1", "64:ff9b:1::1", "fec0::1",
		// group 2
		"10.0.0.1", "172.16.0.1", "172.31.255.255", "192.168.1.1", "100.64.0.1", "fc00::1", "fd12::1",
		"198.18.0.1", "198.19.255.255", "192.0.0.1", "192.0.2.1", "198.51.100.1", "203.0.113.1", "2001:db8::1",
	)
	checkAll(t, egress.Policy{}, false, "8.8.8.8", "2001:4860:4860::8888", "172.32.0.1", "11.0.0.1")
}

// U11
func TestU11AllowPrivate(t *testing.T) {
	p := egress.Policy{AllowPrivate: true}
	checkAll(t, p, false, "10.1.2.3", "192.168.1.1", "fd12::1", "192.0.2.1")
	checkAll(t, p, true, "127.0.0.1", "169.254.169.254", "fe80::1", "2002:7f00:1::1", "100.100.100.200")
}

// U12
func TestU12Allowed(t *testing.T) {
	p := egress.Policy{Allowed: prefs("127.0.0.0/8", "169.254.169.254/32")}
	checkAll(t, p, false, "127.0.0.1")
	checkAll(t, p, true, "169.254.169.254", "10.0.0.1")

	all := egress.Policy{Allowed: prefs("0.0.0.0/0", "::/0")}
	checkAll(t, all, false, "127.0.0.1", "169.254.1.1", "10.0.0.1", "fe80::1", "::1")
	checkAll(t, all, true, "0.0.0.0", "::", "224.0.0.1", "255.255.255.255", "240.0.0.1",
		"169.254.169.254", "fd00:ec2::254", "100.100.100.200", "2002::1")
}

// U13
func TestU13Embedded(t *testing.T) {
	checkAll(t, egress.Policy{}, true,
		"::ffff:127.0.0.1", "::ffff:169.254.169.254", "64:ff9b::a9fe:a9fe", "2002:7f00:1::1",
		"::127.0.0.1", "::ffff:10.0.0.1", "2001::1", "64:ff9b:1::1", "fec0::1", "fe80::1%eth0")
	checkAll(t, egress.Policy{}, false, "::ffff:8.8.8.8")
	checkAll(t, egress.Policy{Allowed: prefs("::/0")}, true, "::ffff:169.254.169.254")
}

// U14
func TestU14CheckURL(t *testing.T) {
	long := "https://a.example/" + strings.Repeat("a", 2040)
	invalid := []string{"ftp://a.example/", "http://a.example/", "https://u:p@a.example/", "https://a.example/#f", long, "/hook", "https:///hook"}
	for _, in := range invalid {
		if _, err := egress.CheckURL(in, egress.Policy{}, false); !errors.Is(err, egress.ErrInvalidURL) {
			t.Errorf("%.40s: got %v", in, err)
		}
	}
	refused := []string{"https://localhost/", "https://a.localhost/", "https://LOCALHOST/", "https://localhost./", "https://[::1]/", "https://10.0.0.1/"}
	for _, in := range refused {
		if _, err := egress.CheckURL(in, egress.Policy{}, false); !errors.Is(err, egress.ErrAddressRefused) {
			t.Errorf("%s: got %v", in, err)
		}
	}
	if _, err := egress.CheckURL("https://example.com/hook?x=1", egress.Policy{}, false); err != nil {
		t.Error(err)
	}
	if _, err := egress.CheckURL("http://a.example/", egress.Policy{}, true); err != nil {
		t.Error(err)
	}
}

// U26
func TestU26CheckURLAllowed(t *testing.T) {
	p := egress.Policy{Allowed: prefs("127.0.0.0/8")}
	for _, in := range []string{"https://localhost/", "https://a.localhost/", "https://127.0.0.1/"} {
		if _, err := egress.CheckURL(in, p, false); err != nil {
			t.Errorf("%s: %v", in, err)
		}
	}
}

// U15
func TestU15ClientSettings(t *testing.T) {
	c := egress.NewClient(egress.Policy{}, egress.Options{}).Inner()
	tr, ok := c.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("transport %T", c.Transport)
	}
	if tr.Proxy != nil {
		t.Error("proxy set")
	}
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://a.example/", nil)
	if err := c.CheckRedirect(req, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Errorf("redirect: %v", err)
	}
	if tr.TLSClientConfig.MinVersion != tls.VersionTLS12 {
		t.Error("min TLS")
	}
	if tr.TLSHandshakeTimeout != egress.DefaultTLSHandshakeTimeout ||
		tr.ResponseHeaderTimeout != egress.DefaultResponseHeaderTimeout ||
		tr.MaxIdleConns != egress.DefaultMaxIdleConns || c.Timeout != egress.DefaultTimeout {
		t.Error("defaults")
	}
}

// U16
func TestU16Kind(t *testing.T) {
	tests := []struct {
		err  error
		want string
	}{
		{context.DeadlineExceeded, "timeout"},
		{context.Canceled, "canceled"},
		{fmt.Errorf("wrap: %w", context.Canceled), "canceled"},
		{egress.ErrAddressRefused, "address_refused"},
		{&tls.CertificateVerificationError{}, "tls"},
		{tls.RecordHeaderError{}, "tls"},
		{errors.New("connection refused"), "connection"},
	}
	for _, tc := range tests {
		if got := egress.Kind(tc.err); got != tc.want {
			t.Errorf("%v: got %s want %s", tc.err, got, tc.want)
		}
	}
}

// U17
func TestU17RefusedMetric(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	c := egress.NewClient(egress.Policy{}, egress.Options{MeterProvider: mp, Timeout: 2 * time.Second})
	for _, u := range []string{"http://127.0.0.1:1/", "http://10.0.0.1:1/"} {
		_, err := request(c, http.MethodGet, u) //nolint:bodyclose // error path
		if !errors.Is(err, egress.ErrAddressRefused) {
			t.Fatalf("%s: %v", u, err)
		}
	}
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	got := map[string]int64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != "constellation.egress.refused" {
				continue
			}
			for _, dp := range m.Data.(metricdata.Sum[int64]).DataPoints {
				if dp.Attributes.Len() != 1 {
					t.Errorf("attributes: %v", dp.Attributes)
				}
				v, _ := dp.Attributes.Value("reason")
				got[v.AsString()] += dp.Value
			}
		}
	}
	if got["always"] != 1 || got["private"] != 1 {
		t.Fatalf("got %v", got)
	}
}

// U24
func TestU24NoSpan(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	prev := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	defer otel.SetTracerProvider(prev)

	srv := newServer(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) })
	c := egress.NewClient(egress.Policy{Allowed: prefs("127.0.0.0/8")}, egress.Options{})
	resp, err := request(c, http.MethodGet, srv.URL+"/hook?token=x") //nolint:bodyclose // Drain closes it
	if err != nil {
		t.Fatal(err)
	}
	egress.Drain(resp)
	if n := len(rec.Ended()) + len(rec.Started()); n != 0 {
		t.Fatalf("%d spans", n)
	}
}

// R3: the error of Do has no path and no query.
func TestClientErrorHasNoURLPath(t *testing.T) {
	c := egress.NewClient(egress.Policy{}, egress.Options{})
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "http://127.0.0.1:9/hook/PATHSECRET?token=SECRET123", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Do(req) //nolint:bodyclose // no response on error
	if err == nil {
		egress.Drain(resp)
		t.Fatal("want error")
	}
	for _, s := range []string{"SECRET123", "PATHSECRET", "token", "/hook"} {
		if strings.Contains(err.Error(), s) {
			t.Errorf("error has %q: %v", s, err)
		}
	}
	if !errors.Is(err, egress.ErrAddressRefused) || egress.Kind(err) != "address_refused" {
		t.Errorf("cause lost: %v", err)
	}
	var ue *url.Error
	if !errors.As(err, &ue) || ue.URL != "http://127.0.0.1:9" {
		t.Errorf("url: %v", err)
	}
}

// R3: a canceled context gives the kind canceled and no URL path.
func TestClientErrorCanceled(t *testing.T) {
	c := egress.NewClient(egress.Policy{Allowed: prefs("127.0.0.0/8")}, egress.Options{})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:9/p?token=SECRET123", nil)
	resp, err := c.Do(req) //nolint:bodyclose // no response on error
	if err == nil {
		egress.Drain(resp)
		t.Fatal("want error")
	}
	if strings.Contains(err.Error(), "SECRET123") || egress.Kind(err) != "canceled" {
		t.Errorf("got %v kind %s", err, egress.Kind(err))
	}
}

// R5: Allowed matches only the normalized address.
func TestR5AllowedNormalized(t *testing.T) {
	p := egress.Policy{Allowed: prefs("64:ff9b::/96", "::/0")}
	checkAll(t, p, true, "64:ff9b::7f00:1", "64:ff9b::a00:1", "::ffff:0:7f00:1")
}

// R6: more credential endpoints.
func TestR6Metadata(t *testing.T) {
	list := []string{"169.254.170.2", "169.254.170.23", "fd00:ec2::23", "192.0.0.192", "168.63.129.16", "64:ff9b::a9fe:aa02"}
	checkAll(t, egress.Policy{AllowPrivate: true}, true, list...)
	checkAll(t, egress.Policy{Allowed: prefs("0.0.0.0/0", "::/0")}, true, list...)
}

// R8: SIIT and special-purpose ranges.
func TestR8Siit(t *testing.T) {
	checkAll(t, egress.Policy{}, true, "::ffff:0:7f00:1", "::ffff:0:a9fe:a9fe", "::ffff:0:a00:1",
		"100::1", "2001:1::1", "3fff::1", "5f00::1", "192.88.99.1")
	checkAll(t, egress.Policy{Allowed: prefs("::/0")}, true, "::ffff:0:a9fe:a9fe", "100::1", "3fff::1")
	checkAll(t, egress.Policy{}, false, "::ffff:0:808:808", "2001:4860:4860::8888")
}

// R7: numeric hosts and local names.
func TestR7CheckURLHosts(t *testing.T) {
	for _, in := range []string{"https://2130706433/", "https://0x7f000001/", "https://127.1/", "https://0x7f.1/", "https://010.0.0.1/"} {
		if _, err := egress.CheckURL(in, egress.Policy{}, false); !errors.Is(err, egress.ErrInvalidURL) {
			t.Errorf("%s: got %v", in, err)
		}
	}
	for _, in := range []string{"https://ip6-localhost/", "https://localhost../", "https://ip6-loopback/", "https://a.localhost.../"} {
		if _, err := egress.CheckURL(in, egress.Policy{}, false); !errors.Is(err, egress.ErrAddressRefused) {
			t.Errorf("%s: got %v", in, err)
		}
	}
	if _, err := egress.CheckURL("https://a1.example.com/", egress.Policy{}, false); err != nil {
		t.Error(err)
	}
}

// R9: localhost with a policy for ::1 only.
func TestR9CheckURLLocalhostIPv6(t *testing.T) {
	p := egress.Policy{Allowed: prefs("::1/128")}
	if _, err := egress.CheckURL("https://localhost/", p, false); err != nil {
		t.Error(err)
	}
}
