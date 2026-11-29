package egress_test

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/techorionai/constellation-platform-go/egress"
)

// fakeLookup returns a lookup function with fixed answers and a call counter.
func fakeLookup(calls *atomic.Int32, answers map[string][]string) egress.LookupFunc {
	return func(_ context.Context, _, host string) ([]netip.Addr, error) {
		calls.Add(1)
		var out []netip.Addr
		for _, s := range answers[host] {
			out = append(out, netip.MustParseAddr(s))
		}
		return out, nil
	}
}

func refusedCounts(t *testing.T, r *sdkmetric.ManualReader) map[string]int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := r.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	got := map[string]int64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != "constellation.egress.refused" {
				continue
			}
			for _, dp := range m.Data.(metricdata.Sum[int64]).DataPoints {
				v, _ := dp.Attributes.Value("reason")
				got[v.AsString()] += dp.Value
			}
		}
	}
	return got
}

func allowLoop() egress.Policy {
	return egress.Policy{Allowed: prefs("127.0.0.1/32", "::1/128")}
}

// U1
func TestU1IsUnspecified(t *testing.T) {
	for _, s := range []string{"0.0.0.0", "0.1.2.3", "::", "::ffff:0.0.0.0", "::ffff:0:0.0.0.0", "64:ff9b::0.0.0.0", "::2"} {
		if !egress.IsUnspecified(netip.MustParseAddr(s)) {
			t.Errorf("%s: want true", s)
		}
	}
}

// U2
func TestU2IsNotUnspecified(t *testing.T) {
	for _, s := range []string{"::1", "127.0.0.1", "1.2.3.4", "2001:db8::1"} {
		if egress.IsUnspecified(netip.MustParseAddr(s)) {
			t.Errorf("%s: want false", s)
		}
	}
}

type refusedResult struct {
	calls  int32
	hits   int32
	counts map[string]int64
	err    error
}

func runRefused(t *testing.T, p egress.Policy, answers map[string][]string, host string) refusedResult {
	t.Helper()
	var calls, hits atomic.Int32
	srv := newServer(t, func(http.ResponseWriter, *http.Request) { hits.Add(1) })
	r := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(r))
	c := egress.NewClientWithLookup(p, egress.Options{MeterProvider: mp, Timeout: 3 * time.Second}, fakeLookup(&calls, answers))
	resp, err := request(c, http.MethodGet, "http://"+host+":"+portOf(t, srv.URL)+"/") //nolint:bodyclose // Drain closes it
	egress.Drain(resp)
	return refusedResult{calls: calls.Load(), hits: hits.Load(), counts: refusedCounts(t, r), err: err}
}

func checkRefused(t *testing.T, res refusedResult) {
	t.Helper()
	if !errors.Is(res.err, egress.ErrAddressRefused) {
		t.Fatalf("err %v", res.err)
	}
	if egress.Kind(res.err) != "address_refused" {
		t.Fatalf("kind %s", egress.Kind(res.err))
	}
	if res.hits != 0 {
		t.Fatal("server got a request")
	}
	if res.counts["always"] != 1 || len(res.counts) != 1 {
		t.Fatalf("counts %v", res.counts)
	}
}

// U3, U4, U5, U6
func TestU3ToU6NameResolvesUnspecified(t *testing.T) {
	for name, ans := range map[string][]string{
		"U3": {"0.0.0.0"}, "U4": {"::"}, "U5": {"::ffff:0.0.0.0"}, "U6": {"1.2.3.4", "0.0.0.0"},
	} {
		t.Run(name, func(t *testing.T) {
			checkRefused(t, runRefused(t, allowLoop(), map[string][]string{"zero.test": ans}, "zero.test"))
		})
	}
}

// U7
func TestU7LiteralUnspecified(t *testing.T) {
	for _, h := range []string{"0.0.0.0", "[::]", "[::ffff:0.0.0.0]"} {
		res := runRefused(t, allowLoop(), nil, h)
		checkRefused(t, res)
		if res.calls != 0 {
			t.Errorf("%s: lookup called", h)
		}
	}
}

// U8
func TestU8NumericHosts(t *testing.T) {
	for _, h := range []string{"127.1", "2130706433", "0x7f.1", "0X7F.1", "127.1.", "0177.0.0.1"} {
		res := runRefused(t, allowLoop(), nil, h)
		checkRefused(t, res)
		if res.calls != 0 {
			t.Errorf("%s: lookup called", h)
		}
	}
}

func okRequest(t *testing.T, p egress.Policy, answers map[string][]string, host string) (int, int32) {
	t.Helper()
	var calls atomic.Int32
	srv := newServer(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) })
	c := egress.NewClientWithLookup(p, egress.Options{Timeout: 3 * time.Second}, fakeLookup(&calls, answers))
	resp, err := request(c, http.MethodGet, "http://"+host+":"+portOf(t, srv.URL)+"/") //nolint:bodyclose // Drain closes it
	if err != nil {
		t.Fatal(err)
	}
	defer egress.Drain(resp)
	return resp.StatusCode, calls.Load()
}

// U9
func TestU9AllowedLoopbackName(t *testing.T) {
	code, calls := okRequest(t, allowLoop(), map[string][]string{"loop.test": {"127.0.0.1"}}, "loop.test")
	if code != 200 || calls != 1 {
		t.Fatalf("code %d calls %d", code, calls)
	}
}

// U10
func TestU10DefaultPolicyRefusesLoopbackName(t *testing.T) {
	checkRefused(t, runRefused(t, egress.Policy{}, map[string][]string{"loop.test": {"127.0.0.1"}}, "loop.test"))
}

// U11
func TestU11SecondAddress(t *testing.T) {
	code, calls := okRequest(t, egress.Policy{Allowed: prefs("127.0.0.0/8")},
		map[string][]string{"multi.test": {"127.0.0.2", "127.0.0.1"}}, "multi.test")
	if code != 200 || calls != 1 {
		t.Fatalf("code %d calls %d", code, calls)
	}
}

// U12
func TestU12LookupError(t *testing.T) {
	dnsErr := &net.DNSError{Err: "server misbehaving", Name: "x.test"}
	c := egress.NewClientWithLookup(egress.Policy{}, egress.Options{Timeout: 2 * time.Second},
		func(context.Context, string, string) ([]netip.Addr, error) { return nil, dnsErr })
	_, err := request(c, http.MethodGet, "http://x.test/secret/path?token=1") //nolint:bodyclose // error path
	var de *net.DNSError
	if !errors.As(err, &de) {
		t.Fatalf("err %v", err)
	}
	if egress.Kind(err) != "connection" {
		t.Fatalf("kind %s", egress.Kind(err))
	}
	if s := err.Error(); strings.Contains(s, "secret") || strings.Contains(s, "token") {
		t.Fatalf("error has path: %s", s)
	}
}

// U18
func TestU18EmptyLookup(t *testing.T) {
	c := egress.NewClientWithLookup(egress.Policy{}, egress.Options{Timeout: 2 * time.Second},
		func(context.Context, string, string) ([]netip.Addr, error) { return nil, nil })
	_, err := request(c, http.MethodGet, "http://empty.test/") //nolint:bodyclose // error path
	var de *net.DNSError
	if !errors.As(err, &de) || !de.IsNotFound {
		t.Fatalf("err %v", err)
	}
}

// U19
func TestU19LookupDeadline(t *testing.T) {
	var hasDeadline atomic.Bool
	c := egress.NewClientWithLookup(egress.Policy{}, egress.Options{DialTimeout: 50 * time.Millisecond, Timeout: 5 * time.Second},
		func(ctx context.Context, _, _ string) ([]netip.Addr, error) {
			_, ok := ctx.Deadline()
			hasDeadline.Store(ok)
			<-ctx.Done()
			return nil, ctx.Err()
		})
	start := time.Now()
	_, err := request(c, http.MethodGet, "http://slow.test/") //nolint:bodyclose // error path
	if err == nil || time.Since(start) > time.Second {
		t.Fatalf("err %v after %v", err, time.Since(start))
	}
	if egress.Kind(err) != "timeout" {
		t.Fatalf("kind %s", egress.Kind(err))
	}
	if !hasDeadline.Load() {
		t.Fatal("lookup context has no deadline")
	}
}

// U20
func TestU20MappedAddress(t *testing.T) {
	code, calls := okRequest(t, egress.Policy{Allowed: prefs("127.0.0.0/8")},
		map[string][]string{"mapped.test": {"::ffff:127.0.0.1"}}, "mapped.test")
	if code != 200 || calls != 1 {
		t.Fatalf("code %d calls %d", code, calls)
	}
}

// U21
func TestU21LiteralNoLookup(t *testing.T) {
	code, calls := okRequest(t, egress.Policy{Allowed: prefs("127.0.0.0/8")}, nil, "127.0.0.1")
	if code != 200 || calls != 0 {
		t.Fatalf("code %d calls %d", code, calls)
	}
}

// R1 of review 043. The first address hangs. The next address gets a share of
// the time.
func TestR1HangingFirstAddress(t *testing.T) {
	srv := newServer(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) })
	port := portOf(t, srv.URL)
	d := &net.Dialer{ControlContext: func(ctx context.Context, _, address string, _ syscall.RawConn) error {
		if strings.HasPrefix(address, "127.0.0.2:") {
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	}}
	lookup := func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("127.0.0.2"), netip.MustParseAddr("127.0.0.1")}, nil
	}
	start := time.Now()
	conn, err := egress.DialChecked(context.Background(), d, egress.Policy{Allowed: prefs("127.0.0.0/8")}, lookup,
		"hang.test:"+port, 2*time.Second, func(context.Context, string) {})
	if err != nil {
		t.Fatalf("err %v after %v", err, time.Since(start))
	}
	_ = conn.Close()
	if time.Since(start) > 1900*time.Millisecond {
		t.Fatalf("took %v", time.Since(start))
	}
}

// R2 of review 043. A name with several refused addresses counts one refusal.
func TestR2OneRefusalForManyAddresses(t *testing.T) {
	res := runRefused(t, egress.Policy{}, map[string][]string{"many.test": {"127.0.0.1", "127.0.0.2", "127.0.0.3"}}, "many.test")
	checkRefused(t, res)
}

// R7 of review 043. A host with IDNA dot characters or full width digits is
// not canonical, so CheckURL refuses it.
func TestR7NonASCIIHost(t *testing.T) {
	p := egress.Policy{Allowed: prefs("127.0.0.0/8")}
	for _, in := range []string{
		"http://127。0。0。1/", "http://0。0。0。0/",
		"http://０．０．０．０/", "http://exaémple.com/",
	} {
		if _, err := egress.CheckURL(in, p, true); !errors.Is(err, egress.ErrInvalidURL) && !errors.Is(err, egress.ErrAddressRefused) {
			t.Errorf("%q: %v", in, err)
		}
	}
}
