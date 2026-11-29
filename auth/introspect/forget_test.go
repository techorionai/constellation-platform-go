package introspect_test

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/techorionai/constellation-platform-go/auth"
	"github.com/techorionai/constellation-platform-go/auth/introspect"
)

// jtiOf returns the token ID that the test server gives for a token. Token n has
// the ID "id-n".
func jtiOf(tok string) string {
	n, _ := strconv.Atoi(strings.TrimLeft(strings.TrimPrefix(tok, "cpat_"), "0"))
	return fmt.Sprintf("id-%d", n)
}

func withJTI(f *fixture) {
	f.handler = func(w http.ResponseWriter, r *http.Request, _ int) {
		writeJSON(w, 200, activeBody(f.clock.now().Unix()+3600, func(m map[string]any) {
			m["jti"] = jtiOf(r.PostForm.Get("token"))
		}))
	}
}

// U10: Forget removes the cached result.
func TestU10Forget(t *testing.T) {
	f := newFixture(t, setup{})
	withJTI(f)
	ctx := t.Context()
	if _, err := f.v.Verify(ctx, token(1)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.v.Verify(ctx, token(1)); err != nil || f.httpCalls() != 1 {
		t.Fatalf("second call: err %v calls %d", err, f.httpCalls())
	}
	if !f.v.Forget("id-1") {
		t.Fatal("Forget returned false")
	}
	if _, err := f.v.Verify(ctx, token(1)); !errors.Is(err, auth.ErrInvalidToken) {
		// The ID is in the revoked set, so the new active result is refused.
		t.Fatalf("after Forget: err %v", err)
	}
	if f.httpCalls() != 2 {
		t.Errorf("calls = %d, want 2", f.httpCalls())
	}
}

// U11: Forget of an ID that is not in the cache. A later active result with the
// ID is refused for CacheTTL.
func TestU11ForgetNotCached(t *testing.T) {
	f := newFixture(t, setup{})
	withJTI(f)
	ctx := t.Context()
	if f.v.Forget("id-1") {
		t.Fatal("Forget returned true")
	}
	for i := range 2 {
		if _, err := f.v.Verify(ctx, token(1)); !errors.Is(err, auth.ErrInvalidToken) {
			t.Fatalf("call %d: err %v", i, err)
		}
	}
	if f.httpCalls() != 2 {
		t.Errorf("calls = %d, want 2 (no cache entry)", f.httpCalls())
	}
	f.clock.advance(31 * time.Second)
	if _, err := f.v.Verify(ctx, token(1)); err != nil {
		t.Fatalf("after CacheTTL: %v", err)
	}
	if _, err := f.v.Verify(ctx, token(1)); err != nil || f.httpCalls() != 3 {
		t.Fatalf("cached: err %v calls %d", err, f.httpCalls())
	}
}

// U12: a response with no jti is cached as before. Forget of "" is false.
func TestU12NoJTI(t *testing.T) {
	f := newFixture(t, setup{})
	ctx := t.Context()
	for range 2 {
		if _, err := f.v.Verify(ctx, token(1)); err != nil {
			t.Fatal(err)
		}
	}
	if f.httpCalls() != 1 {
		t.Errorf("calls = %d, want 1", f.httpCalls())
	}
	if f.v.Forget("") {
		t.Error("Forget(\"\") returned true")
	}
}

// U13: an eviction and an expiry. Forget gives false, and the ID goes in the
// revoked set.
func TestU13ForgetEvictedAndExpired(t *testing.T) {
	f := newFixture(t, setup{})
	withJTI(f)
	ctx := t.Context()
	for i := 1; i <= 101; i++ { // CacheSize is 100.
		if _, err := f.v.Verify(ctx, token(i)); err != nil {
			t.Fatal(err)
		}
	}
	if f.v.Forget("id-1") {
		t.Error("Forget of an evicted entry returned true")
	}
	if _, err := f.v.Verify(ctx, token(1)); !errors.Is(err, auth.ErrInvalidToken) {
		t.Errorf("evicted token after Forget: %v", err)
	}
	f.clock.advance(31 * time.Second)
	if f.v.Forget("id-101") {
		t.Error("Forget of an expired entry returned true")
	}
	if _, err := f.v.Verify(ctx, token(101)); !errors.Is(err, auth.ErrInvalidToken) {
		t.Errorf("expired token after Forget: %v", err)
	}
}

// U21: with InactiveTTL 0 and InactiveCacheSize 0, the revoked set still works.
func TestU21ForgetWithoutInactiveCache(t *testing.T) {
	f := newFixture(t, setup{cfg: func(c *introspect.Config) { c.InactiveTTL, c.InactiveCacheSize = 0, 0 }})
	withJTI(f)
	for i := 1; i <= 3; i++ {
		f.v.Forget(fmt.Sprintf("id-%d", i))
	}
	for i := 1; i <= 3; i++ {
		if _, err := f.v.Verify(t.Context(), token(i)); !errors.Is(err, auth.ErrInvalidToken) {
			t.Errorf("token %d: err %v", i, err)
		}
	}
}

// R1: a token that is in frequent use keeps its index item. Forget removes the
// result of a hot token, and Verify refuses the token.
func TestR1ForgetHotToken(t *testing.T) {
	f := newFixture(t, setup{})
	withJTI(f)
	ctx := t.Context()
	if _, err := f.v.Verify(ctx, token(1)); err != nil {
		t.Fatal(err)
	}
	for i := 2; i <= 101; i++ { // CacheSize is 100.
		if _, err := f.v.Verify(ctx, token(1)); err != nil {
			t.Fatal(err)
		}
		if _, err := f.v.Verify(ctx, token(i)); err != nil {
			t.Fatal(err)
		}
	}
	calls := f.httpCalls()
	if !f.v.Forget("id-1") {
		t.Fatal("Forget of a hot token returned false")
	}
	if _, err := f.v.Verify(ctx, token(1)); !errors.Is(err, auth.ErrInvalidToken) {
		t.Fatalf("after Forget: err %v", err)
	}
	if f.httpCalls() != calls+1 {
		t.Errorf("calls = %d, want %d", f.httpCalls(), calls+1)
	}
}
