//go:build integration

package egress_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/techorionai/constellation-platform-go/egress"
	"github.com/techorionai/constellation-platform-go/webhook"
)

// I1
func TestI1DefaultPolicyRefusesLoopback(t *testing.T) {
	var hits atomic.Int32
	srv := newServer(t, func(http.ResponseWriter, *http.Request) { hits.Add(1) })
	c := egress.NewClient(egress.Policy{}, egress.Options{})
	_, err := request(c, http.MethodPost, srv.URL) //nolint:bodyclose // error path
	if err == nil {
		t.Fatal("want error")
	}
	if got := egress.Kind(err); got != "address_refused" {
		t.Fatalf("kind %s: %v", got, err)
	}
	if hits.Load() != 0 {
		t.Fatal("server got a request")
	}
}

// I2
func TestI2AllowedLoopback(t *testing.T) {
	var hits atomic.Int32
	srv := newServer(t, func(w http.ResponseWriter, _ *http.Request) { hits.Add(1) })
	c := egress.NewClient(egress.Policy{Allowed: prefs("127.0.0.0/8")}, egress.Options{})
	resp, err := request(c, http.MethodPost, srv.URL) //nolint:bodyclose // Drain closes it
	if err != nil {
		t.Fatal(err)
	}
	defer egress.Drain(resp)
	if resp.StatusCode != 200 || hits.Load() != 1 {
		t.Fatalf("status %d hits %d", resp.StatusCode, hits.Load())
	}
}

// I3
func TestI3NoRedirect(t *testing.T) {
	var hits atomic.Int32
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Redirect(w, r, "http://169.254.169.254/", http.StatusFound)
	})
	c := egress.NewClient(egress.Policy{Allowed: prefs("127.0.0.0/8")}, egress.Options{})
	resp, err := request(c, http.MethodGet, srv.URL) //nolint:bodyclose // Drain closes it
	if err != nil {
		t.Fatal(err)
	}
	defer egress.Drain(resp)
	if resp.StatusCode != http.StatusFound || hits.Load() != 1 {
		t.Fatalf("status %d hits %d", resp.StatusCode, hits.Load())
	}
}

// I4
func TestI4HostNameResolvesToLoopback(t *testing.T) {
	var hits atomic.Int32
	srv := newServer(t, func(http.ResponseWriter, *http.Request) { hits.Add(1) })
	port := portOf(t, srv.URL)
	c := egress.NewClient(egress.Policy{}, egress.Options{Timeout: 5 * time.Second})
	_, err := request(c, http.MethodGet, "http://localhost:"+port+"/") //nolint:bodyclose // error path
	if err == nil || egress.Kind(err) != "address_refused" {
		t.Fatalf("got %v", err)
	}
	if hits.Load() != 0 {
		t.Fatal("server got a request")
	}
}

// I5
func TestI5ProxyIgnored(t *testing.T) {
	var proxyHits atomic.Int32
	proxy := newServer(t, func(http.ResponseWriter, *http.Request) { proxyHits.Add(1) })
	t.Setenv("HTTP_PROXY", proxy.URL)
	t.Setenv("http_proxy", proxy.URL)
	t.Setenv("NO_PROXY", "")
	srv := newServer(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) })
	c := egress.NewClient(egress.Policy{Allowed: prefs("127.0.0.0/8")}, egress.Options{})
	resp, err := request(c, http.MethodGet, srv.URL) //nolint:bodyclose // Drain closes it
	if err != nil {
		t.Fatal(err)
	}
	egress.Drain(resp)
	if proxyHits.Load() != 0 {
		t.Fatal("proxy got a request")
	}
}

// I6
func TestI6SignedRequest(t *testing.T) {
	secret, err := webhook.ParseSecret(webhook.GenerateSecret())
	if err != nil {
		t.Fatal(err)
	}
	var verr atomic.Value
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if err := webhook.Verify(r.Header, body, time.Now(), webhook.DefaultTolerance, secret); err != nil {
			verr.Store(err)
			w.WriteHeader(401)
			return
		}
		w.WriteHeader(200)
	})
	body := []byte(`{"a":1}`)
	now := time.Now()
	sig, err := webhook.Sign("msg_1", now, body, secret)
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, srv.URL, bytesReader(body))
	req.Header.Set(webhook.HeaderID, "msg_1")
	req.Header.Set(webhook.HeaderTimestamp, strconv.FormatInt(now.Unix(), 10))
	req.Header.Set(webhook.HeaderSignature, sig)
	c := egress.NewClient(egress.Policy{Allowed: prefs("127.0.0.0/8")}, egress.Options{})
	resp, err := c.Do(req) //nolint:bodyclose // Drain closes it
	if err != nil {
		t.Fatal(err)
	}
	defer egress.Drain(resp)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d verify error %v", resp.StatusCode, verr.Load())
	}
	if res := webhook.Classify(resp.StatusCode, resp.Header, nil, now); res.Outcome != webhook.Success {
		t.Fatalf("%+v", res)
	}
}

// I1 of plan 021. On windows and freebsd, Go changes a dial to an unspecified
// address into a loopback dial. The check before the dial stops it. This test
// uses literal hosts only. It does not use the system resolver. The tests U3 to
// U6 cover the name path with a lookup function.
func TestR5UnspecifiedLiteralRefused(t *testing.T) {
	var hits atomic.Int32
	srv := newServer(t, func(http.ResponseWriter, *http.Request) { hits.Add(1) })
	port := portOf(t, srv.URL)
	c := egress.NewClient(egress.Policy{Allowed: prefs("127.0.0.0/8", "::1/128")}, egress.Options{Timeout: 3 * time.Second})
	for _, h := range []string{"0.0.0.0", "[::]"} {
		_, err := request(c, http.MethodGet, "http://"+h+":"+port+"/") //nolint:bodyclose // error path
		if !errors.Is(err, egress.ErrAddressRefused) {
			t.Errorf("%s: %v", h, err)
		}
	}
	if hits.Load() != 0 {
		t.Fatal("server got a request")
	}
}
