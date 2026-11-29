//go:build integration

package integration_test

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/techorionai/constellation-platform-go/auth"
	"github.com/techorionai/constellation-platform-go/auth/clientcred"
	"github.com/techorionai/constellation-platform-go/clients/events"
	"github.com/techorionai/constellation-platform-go/clients/identity"
	"github.com/techorionai/constellation-platform-go/config"
	"github.com/techorionai/constellation-platform-go/eventtypes"
	"github.com/techorionai/constellation-platform-go/manifest"
	"github.com/techorionai/constellation-platform-go/resources/test/issuer"
)

// tokenSource returns a real client credentials token source with a test
// token endpoint.
func tokenSource(t *testing.T) auth.TokenSource {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(issuer.GenerateKey(t))
	if err != nil {
		t.Fatal(err)
	}
	tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"tok","expires_in":300}`))
	}))
	t.Cleanup(tokenSrv.Close)
	ts, err := clientcred.New(clientcred.Config{
		ID: "svc", KeyID: "k1", Issuer: tokenSrv.URL, TokenURL: tokenSrv.URL,
		PrivateKey:        config.Secret(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
		AllowInsecureHTTP: true, HTTPTimeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	return ts
}

// bigServer answers with a body of 2 MiB and counts the requests.
func bigServer(t *testing.T, calls *atomic.Int32) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"pad":"`))
		_, _ = w.Write([]byte(strings.Repeat("x", 2<<20)))
		_, _ = w.Write([]byte(`"}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// I1: a response above the size limit gives ErrRejected with a real client
// credentials token source, and the registry does not retry.
func TestI1ResponseTooLargeRejected(t *testing.T) {
	ts := tokenSource(t)

	t.Run("identity", func(t *testing.T) {
		var calls atomic.Int32
		srv := bigServer(t, &calls)
		c, err := identity.New(identity.Config{URL: srv.URL, Timeout: 5 * time.Second, AllowInsecureHTTP: true}, ts, []string{"identity:manifest:publish"})
		if err != nil {
			t.Fatal(err)
		}
		err = identity.NewManifestRegistry(c).Publish(context.Background(), manifest.PermissionManifest{App: "helpdesk"})
		if !errors.Is(err, manifest.ErrRejected) || !errors.Is(err, identity.ErrResponseTooLarge) || errors.Is(err, manifest.ErrUnavailable) {
			t.Fatalf("err = %v", err)
		}
		if got := calls.Load(); got != 1 {
			t.Errorf("requests = %d, want 1 (no retry)", got)
		}
	})

	t.Run("events", func(t *testing.T) {
		var calls atomic.Int32
		srv := bigServer(t, &calls)
		c, err := events.New(events.Config{URL: srv.URL, Timeout: 5 * time.Second, AllowInsecureHTTP: true}, ts, []string{"events:event_type:register"})
		if err != nil {
			t.Fatal(err)
		}
		_, err = events.NewEventTypeRegistry(c).Register(context.Background(), eventtypes.Registration{
			App: "helpdesk", Source: "/helpdesk",
			EventTypes: []eventtypes.EventType{{Type: "helpdesk.ticket.created", Description: "Created.", DataSchema: []byte(`{"type":"object"}`)}},
		})
		if !errors.Is(err, eventtypes.ErrRejected) || !errors.Is(err, events.ErrResponseTooLarge) || errors.Is(err, eventtypes.ErrUnavailable) {
			t.Fatalf("err = %v", err)
		}
		if _, ok := eventtypes.RetryAfter(err); ok {
			t.Error("RetryAfter is true")
		}
		if got := calls.Load(); got != 1 {
			t.Errorf("requests = %d, want 1 (no retry)", got)
		}
	})
}
