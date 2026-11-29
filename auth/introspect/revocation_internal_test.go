package introspect

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

type stubAssertion struct{}

func (stubAssertion) Assertion(context.Context) (string, error) { return "a", nil }
func (stubAssertion) ClientID() string                          { return "c" }

type testRig struct {
	v      *Verifier
	reader *sdkmetric.ManualReader
	spans  *tracetest.SpanRecorder
	logs   *bytes.Buffer
	clock  time.Time
}

func newRig(t *testing.T) *testRig {
	t.Helper()
	r := &testRig{reader: sdkmetric.NewManualReader(), spans: tracetest.NewSpanRecorder(), logs: &bytes.Buffer{}, clock: time.Unix(1_800_000_000, 0)}
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(r.reader))
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(r.spans))
	v, err := New(Config{
		Issuer: "https://issuer.example", Audience: "demo", CacheTTL: 30 * time.Second, InactiveTTL: 5 * time.Second,
		CacheSize: 100, InactiveCacheSize: 10, MaxConcurrent: 16, MaxCallsPerSecond: 1000, HTTPTimeout: 5 * time.Second,
	}, stubAssertion{}, WithMeterProvider(mp), WithTracerProvider(tp), WithClock(func() time.Time { return r.clock }))
	if err != nil {
		t.Fatal(err)
	}
	r.v = v
	return r
}

func (r *testRig) outcomes(t *testing.T) map[string]int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := r.reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	out := map[string]int64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != "constellation.introspect.revocations" {
				continue
			}
			for _, dp := range m.Data.(metricdata.Sum[int64]).DataPoints {
				v, _ := dp.Attributes.Value("outcome")
				out[v.AsString()] += dp.Value
			}
		}
	}
	return out
}

// U13 (part): an index item that points to an entry with another jti has no
// effect.
func TestU13StaleIndexItem(t *testing.T) {
	r := newRig(t)
	now := r.clock
	r.v.active.Set("key-a", activeEntry{jti: "id-b"}, now.Add(time.Minute))
	r.v.byJTI.Set("id-a", "key-a", now.Add(time.Minute))
	if r.v.Forget("id-a") {
		t.Fatal("Forget removed an entry with another jti")
	}
	if _, ok := r.v.active.Get("key-a", now); !ok {
		t.Error("the entry with the other jti is gone")
	}
	if !r.v.isRevoked("id-a", now) {
		t.Error("the ID is not in the revoked set")
	}
}

const revokedEvent = `{"specversion":"1.0","id":"evt-identity-001","source":"/identity","type":"identity.api_token.revoked",` +
	`"time":"2026-11-29T10:00:00Z","subject":"api-tokens/0192f4c0-7b1a-7c3e-9a55-3f2d1c0b9a88","datacontenttype":"application/json",` +
	`"data":{"tokenId":"0192f4c0-7b1a-7c3e-9a55-3f2d1c0b9a88","userId":"0192f4c0-7b1a-7c3e-9a55-3f2d1c0b9a89","reason":"user"},` +
	`"actor":"0192f4c0-7b1a-7c3e-9a55-3f2d1c0b9a89","actortype":"user"}`

func ev(typ, source, data string) string {
	return `{"specversion":"1.0","id":"e","source":"` + source + `","type":"` + typ + `","data":` + data + `}`
}

// U15: the entry parser. revokedEvent is the ApiTokenRevokedEvent of
// test/examples/identity-events.json of constellation-contracts v0.15.0.
func TestU15EntryParser(t *testing.T) {
	r := newRig(t)
	l := newRevocationListener(r.v, nil, RevocationConfig{PollInterval: time.Second})
	const id = "0192f4c0-7b1a-7c3e-9a55-3f2d1c0b9a88"
	r.v.active.Set("k", activeEntry{jti: id}, r.clock.Add(time.Minute))
	r.v.byJTI.Set(id, "k", r.clock.Add(time.Minute))

	cases := []struct {
		name  string
		entry streamEntry
		want  string
	}{
		{"valid", streamEntry{ID: "1-0", Fields: map[string]string{"event": revokedEvent}}, revForgotten},
		{"other type", streamEntry{ID: "2-0", Fields: map[string]string{"event": ev("identity.user.created", "/identity", `{}`)}}, revIgnored},
		{"other source", streamEntry{ID: "3-0", Fields: map[string]string{"event": ev(revokedEventType, "/other", `{"tokenId":"x"}`)}}, revIgnored},
		{"bad JSON", streamEntry{ID: "4-0", Fields: map[string]string{"event": `{"type":`}}, revBadEntry},
		{"missing tokenId", streamEntry{ID: "5-0", Fields: map[string]string{"event": ev(revokedEventType, "/identity", `{"userId":"u","reason":"user"}`)}}, revBadEntry},
		{"empty tokenId", streamEntry{ID: "6-0", Fields: map[string]string{"event": ev(revokedEventType, "/identity", `{"tokenId":""}`)}}, revBadEntry},
		{"unknown reason", streamEntry{ID: "7-0", Fields: map[string]string{"event": ev(revokedEventType, "/identity", `{"tokenId":"`+id+`","reason":"expired"}`)}}, revNotCached},
		{"extra field", streamEntry{ID: "8-0", Fields: map[string]string{"event": ev(revokedEventType, "/identity", `{"tokenId":"`+id+`","extra":1}`)}}, revNotCached},
		{"null tokenId", streamEntry{ID: "9-0", Fields: map[string]string{"event": ev(revokedEventType, "/identity", `{"tokenId":null}`)}}, revBadEntry},
		{"no event field", streamEntry{ID: "10-0", Fields: map[string]string{"other": "x"}}, revBadEntry},
	}
	for _, c := range cases {
		if got := l.handleEntry(c.entry); got != c.want {
			t.Errorf("%s: outcome %s, want %s", c.name, got, c.want)
		}
	}
}

// U14: the range of PollInterval.
func TestU14RevocationConfig(t *testing.T) {
	for d, ok := range map[time.Duration]bool{
		100 * time.Millisecond: false, 200 * time.Millisecond: true, 10 * time.Second: true, 11 * time.Second: false,
	} {
		err := RevocationConfig{PollInterval: d}.Validate()
		if ok && err != nil {
			t.Errorf("%s: %v", d, err)
		}
		if !ok && (err == nil || !strings.Contains(err.Error(), "AUTH__INTROSPECT__REVOCATION__POLL_INTERVAL")) {
			t.Errorf("%s: err %v", d, err)
		}
	}
}

// fakeReader is a stream reader for the tests of the loop.
type fakeReader struct {
	mu       sync.Mutex
	failures int
	calls    int
	pages    [][]streamEntry
	first_   string
}

func (f *fakeReader) lastID(context.Context) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.failures > 0 {
		f.failures--
		return "", errors.New("valkey down")
	}
	return "0-0", nil
}

func (f *fakeReader) after(context.Context, string, int) ([]streamEntry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.failures > 0 {
		f.failures--
		return nil, errors.New("valkey down")
	}
	if len(f.pages) == 0 {
		return nil, nil
	}
	p := f.pages[0]
	f.pages = f.pages[1:]
	return p, nil
}

func (f *fakeReader) first(context.Context) (string, error) { return f.first_, nil }

// U16: the backoff grows from PollInterval to 10 s, there is one warning in one
// minute, and each failed poll adds one poll_error count.
func TestU16Backoff(t *testing.T) {
	r := newRig(t)
	fr := &fakeReader{failures: 6}
	var logs bytes.Buffer
	l := newRevocationListener(r.v, fr, RevocationConfig{PollInterval: time.Second},
		WithRevocationLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	var waits []time.Duration
	ctx, cancel := context.WithCancel(t.Context())
	l.sleep = func(_ context.Context, d time.Duration) error {
		waits = append(waits, d)
		if len(waits) == 8 {
			cancel()
			return ctx.Err()
		}
		return nil
	}
	if err := l.Run(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run: %v", err)
	}
	want := []time.Duration{1, 2, 4, 8, 10, 10}
	for i, w := range want {
		if waits[i] != w*time.Second {
			t.Errorf("wait %d = %s, want %s", i, waits[i], w*time.Second)
		}
	}
	// After the first good read the wait is PollInterval again.
	if waits[6] != time.Second || waits[7] != time.Second {
		t.Errorf("waits after recovery: %v", waits[6:])
	}
	if got := strings.Count(logs.String(), "cannot read the identity stream"); got != 1 {
		t.Errorf("warnings = %d, want 1", got)
	}
	if got := r.outcomes(t)[revPollError]; got != 6 {
		t.Errorf("poll_error = %d, want 6", got)
	}
}

// U17: the log and the span of a bad entry and of a valid entry have the entry
// ID. They do not have the token ID, the user ID, or the reason.
func TestU17NoIdentifiersInTelemetry(t *testing.T) {
	r := newRig(t)
	var logs bytes.Buffer
	l := newRevocationListener(r.v, nil, RevocationConfig{PollInterval: time.Second},
		WithRevocationLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	bad := ev(revokedEventType, "/identity", `{"tokenId":"","userId":"user-secret-7","reason":"admin"}`)
	l.handle(t.Context(), firstID, []streamEntry{
		{ID: "1-0", Fields: map[string]string{"event": revokedEvent}},
		{ID: "2-0", Fields: map[string]string{"event": bad}},
		{ID: "3-0", Fields: map[string]string{"event": `{"tokenId":"token-secret-9"`}},
	})
	text := logs.String()
	for _, sp := range r.spans.Ended() {
		text += sp.Name()
		for _, a := range sp.Attributes() {
			text += " " + string(a.Key) + "=" + a.Value.String()
		}
	}
	for _, secret := range []string{"0192f4c0", "user-secret-7", "token-secret-9", "admin", "reason"} {
		if strings.Contains(text, secret) {
			t.Errorf("telemetry has %q: %s", secret, text)
		}
	}
	if !strings.Contains(text, "2-0") || !strings.Contains(text, "3-0") {
		t.Errorf("the log has no entry ID: %s", text)
	}
	if got := r.outcomes(t); got[revBadEntry] != 2 || got[revNotCached] != 1 {
		t.Errorf("outcomes %v", got)
	}
}

// The loop reads again with no wait when a page is full, and ignores the old
// entries that came before the start ID.
func TestRunReadsFullPages(t *testing.T) {
	r := newRig(t)
	full := make([]streamEntry, revocationPageSize)
	for i := range full {
		full[i] = streamEntry{ID: "1-" + string(rune('a'+i%26)), Fields: map[string]string{"event": ev("other.type", "/x", `{}`)}}
	}
	fr := &fakeReader{pages: [][]streamEntry{full, {{ID: "2-0", Fields: map[string]string{"event": revokedEvent}}}}}
	l := newRevocationListener(r.v, fr, RevocationConfig{PollInterval: time.Second})
	ctx, cancel := context.WithCancel(t.Context())
	sleeps := 0
	l.sleep = func(context.Context, time.Duration) error {
		sleeps++
		if sleeps == 2 {
			cancel()
			return ctx.Err()
		}
		return nil
	}
	_ = l.Run(ctx)
	got := r.outcomes(t)
	if got[revIgnored] != int64(revocationPageSize) || got[revNotCached] != 1 {
		t.Errorf("outcomes %v", got)
	}
	// The full page has no wait before the next read.
	if sleeps != 2 {
		t.Errorf("sleeps = %d, want 2", sleeps)
	}
}

// R10: the stream ID compare for the lost entries check.
func TestR10IDAfter(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"10-0", "9-5", true},
		{"10-2", "10-1", true},
		{"10-1", "10-1", false},
		{"9-0", "10-0", false},
		{"bad", "1-0", false},
	} {
		if got := idAfter(c.a, c.b); got != c.want {
			t.Errorf("idAfter(%q, %q) = %v", c.a, c.b, got)
		}
	}
}
