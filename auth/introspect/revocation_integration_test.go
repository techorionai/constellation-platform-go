//go:build integration

package introspect_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	valkeygo "github.com/valkey-io/valkey-go"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/techorionai/constellation-platform-go/auth"
	"github.com/techorionai/constellation-platform-go/auth/introspect"
	"github.com/techorionai/constellation-platform-go/resources/test/containers"
	streamsvalkey "github.com/techorionai/constellation-platform-go/streams/valkey"
)

const identityStream = "events.stream:identity"

// revokedEventFor is the ApiTokenRevokedEvent of test/examples/identity-events.json
// of constellation-contracts v0.15.0 with the token ID of the test token.
func revokedEventFor(tokenID string) string {
	return `{"specversion":"1.0","id":"evt-identity-001","source":"/identity","type":"identity.api_token.revoked",` +
		`"time":"2026-11-29T10:00:00Z","subject":"api-tokens/` + tokenID + `","datacontenttype":"application/json",` +
		`"data":{"tokenId":"` + tokenID + `","userId":"0192f4c0-7b1a-7c3e-9a55-3f2d1c0b9a89","reason":"user"},` +
		`"actor":"0192f4c0-7b1a-7c3e-9a55-3f2d1c0b9a89","actortype":"user"}`
}

func otherEvent(i int) string {
	return fmt.Sprintf(`{"specversion":"1.0","id":"o%d","source":"/identity","type":"identity.user.created","data":{}}`, i)
}

func addEvent(t *testing.T, c valkeygo.Client, event string) {
	t.Helper()
	if err := c.Do(t.Context(), c.B().Xadd().Key(identityStream).Id("*").FieldValue().FieldValue("event", event).Build()).Error(); err != nil {
		t.Fatal(err)
	}
}

func revocationOutcomes(t *testing.T, f *fixture) map[string]int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := f.reader.Collect(context.Background(), &rm); err != nil {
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

// startListener starts the listener and stops it at cleanup. It waits so that
// the listener has its start position.
func startListener(t *testing.T, f *fixture, c valkeygo.Client, interval time.Duration) {
	t.Helper()
	l, err := introspect.NewRevocationListener(f.v, c, introspect.RevocationConfig{PollInterval: interval})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- l.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Errorf("Run: %v", err)
		}
	})
	time.Sleep(time.Second)
}

func waitOutcome(t *testing.T, f *fixture, outcome string, want int64, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if revocationOutcomes(t, f)[outcome] >= want {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("outcome %s: %v, want %d", outcome, revocationOutcomes(t, f), want)
}

// I3: a revoke event removes the cached result.
func TestI3RevokeEventForgetsToken(t *testing.T) {
	vk := containers.Valkey(t)
	admin := vk.Admin(t)
	f := newFixture(t, setup{})
	withJTI(f)
	if _, err := f.v.Verify(t.Context(), token(1)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.v.Verify(t.Context(), token(1)); err != nil || f.httpCalls() != 1 {
		t.Fatalf("not cached: %v %d", err, f.httpCalls())
	}
	startListener(t, f, admin, 200*time.Millisecond)
	addEvent(t, admin, revokedEventFor("id-1"))
	waitOutcome(t, f, "forgotten", 1, 200*time.Millisecond+time.Second)
	if _, err := f.v.Verify(t.Context(), token(1)); !errors.Is(err, auth.ErrInvalidToken) {
		t.Errorf("Verify after revoke: %v", err)
	}
	if f.httpCalls() != 2 {
		t.Errorf("calls = %d, want 2", f.httpCalls())
	}
}

// I4: the listener works with the ACL user of a service. It has no NOPERM
// error.
func TestI4ServiceACLUser(t *testing.T) {
	vk := containers.Valkey(t)
	admin := vk.Admin(t)
	user, password := vk.NewACLUser(t, "helpdesk", containers.ValkeyACLEvents(streamsvalkey.ReadStreams("identity")))
	c, err := valkeygo.NewClient(valkeygo.ClientOption{
		InitAddress: []string{vk.Address()}, Username: user, Password: string(password), DisableCache: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	f := newFixture(t, setup{})
	withJTI(f)
	if _, err := f.v.Verify(t.Context(), token(1)); err != nil {
		t.Fatal(err)
	}
	startListener(t, f, c, 200*time.Millisecond)
	addEvent(t, admin, revokedEventFor("id-1"))
	waitOutcome(t, f, "forgotten", 1, 3*time.Second)
	if n := revocationOutcomes(t, f)["poll_error"]; n != 0 {
		t.Errorf("poll_error = %d", n)
	}
}

// proxy is a TCP proxy that a test can stop and start again.
type proxy struct {
	target string
	addr   string

	mu    sync.Mutex
	ln    net.Listener
	conns []net.Conn
}

func newProxy(t *testing.T, target string) *proxy {
	t.Helper()
	p := &proxy{target: target}
	p.up(t)
	t.Cleanup(p.down)
	return p
}

func (p *proxy) up(t *testing.T) {
	t.Helper()
	addr := p.addr
	if addr == "" {
		addr = "127.0.0.1:0"
	}
	var ln net.Listener
	var err error
	for range 50 {
		if ln, err = (&net.ListenConfig{}).Listen(context.Background(), "tcp", addr); err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	p.ln, p.addr = ln, ln.Addr().String()
	p.mu.Unlock()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			up, err := (&net.Dialer{}).DialContext(context.Background(), "tcp", p.target)
			if err != nil {
				_ = c.Close()
				continue
			}
			p.mu.Lock()
			p.conns = append(p.conns, c, up)
			p.mu.Unlock()
			go func() { _, _ = io.Copy(up, c); _ = up.Close() }()
			go func() { _, _ = io.Copy(c, up); _ = c.Close() }()
		}
	}()
}

func (p *proxy) down() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ln != nil {
		_ = p.ln.Close()
		p.ln = nil
	}
	for _, c := range p.conns {
		_ = c.Close()
	}
	p.conns = nil
}

// I5: the connection to Valkey is down for 5 s. The listener continues.
func TestI5ValkeyOutage(t *testing.T) {
	vk := containers.Valkey(t)
	admin := vk.Admin(t)
	px := newProxy(t, vk.Address())
	c, err := valkeygo.NewClient(valkeygo.ClientOption{
		InitAddress: []string{px.addr}, Password: string(vk.AdminPassword()), DisableCache: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	f := newFixture(t, setup{})
	withJTI(f)
	if _, err := f.v.Verify(t.Context(), token(1)); err != nil {
		t.Fatal(err)
	}
	startListener(t, f, c, 200*time.Millisecond)
	px.down()
	time.Sleep(5 * time.Second)
	px.up(t)
	addEvent(t, admin, revokedEventFor("id-1"))
	waitOutcome(t, f, "forgotten", 1, 20*time.Second)
}

// I6: the listener reads all pages.
func TestI6ManyEntries(t *testing.T) {
	vk := containers.Valkey(t)
	admin := vk.Admin(t)
	f := newFixture(t, setup{})
	withJTI(f)
	if _, err := f.v.Verify(t.Context(), token(1)); err != nil {
		t.Fatal(err)
	}
	startListener(t, f, admin, 200*time.Millisecond)
	cmds := make(valkeygo.Commands, 0, 1200)
	for i := range 1200 {
		cmds = append(cmds, admin.B().Xadd().Key(identityStream).Id("*").FieldValue().FieldValue("event", otherEvent(i)).Build())
	}
	for _, r := range admin.DoMulti(t.Context(), cmds...) {
		if err := r.Error(); err != nil {
			t.Fatal(err)
		}
	}
	addEvent(t, admin, revokedEventFor("id-1"))
	waitOutcome(t, f, "forgotten", 1, 5*time.Second)
	if got := revocationOutcomes(t, f)["ignored"]; got != 1200 {
		t.Errorf("ignored = %d, want 1200", got)
	}
}

// I7: the listener starts with no stream, and with a stream that has old
// entries.
func TestI7StartPosition(t *testing.T) {
	vk := containers.Valkey(t)
	admin := vk.Admin(t)

	// No stream.
	f := newFixture(t, setup{})
	withJTI(f)
	if _, err := f.v.Verify(t.Context(), token(1)); err != nil {
		t.Fatal(err)
	}
	if exists, _ := admin.Do(t.Context(), admin.B().Exists().Key(identityStream).Build()).AsInt64(); exists != 0 {
		t.Fatal("the stream exists")
	}
	startListener(t, f, admin, 200*time.Millisecond)
	addEvent(t, admin, revokedEventFor("id-1"))
	waitOutcome(t, f, "forgotten", 1, 3*time.Second)

	// A stream with 3 old entries before the listener starts.
	f2 := newFixture(t, setup{})
	withJTI(f2)
	for i := 2; i <= 4; i++ {
		if _, err := f2.v.Verify(t.Context(), token(i)); err != nil {
			t.Fatal(err)
		}
	}
	for i := 2; i <= 4; i++ {
		addEvent(t, admin, revokedEventFor(fmt.Sprintf("id-%d", i)))
	}
	startListener(t, f2, admin, 200*time.Millisecond)
	if got := revocationOutcomes(t, f2); len(got) != 0 {
		t.Errorf("the listener handled old entries: %v", got)
	}
	addEvent(t, admin, revokedEventFor("id-2"))
	waitOutcome(t, f2, "forgotten", 1, 3*time.Second)
	if got := revocationOutcomes(t, f2); got["forgotten"] != 1 || strings.Contains(fmt.Sprint(got), "bad_entry") {
		t.Errorf("outcomes %v", got)
	}
}
