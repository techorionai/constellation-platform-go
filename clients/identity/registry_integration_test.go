//go:build integration

package identity_test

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

	"github.com/techorionai/constellation-platform-go/auth/clientcred"
	"github.com/techorionai/constellation-platform-go/clients/identity"
	"github.com/techorionai/constellation-platform-go/config"
	"github.com/techorionai/constellation-platform-go/manifest"
	"github.com/techorionai/constellation-platform-go/resources/test/issuer"
)

// I1: a response above the size limit gives ErrRejected with a real client
// credentials token source, and the registry does not retry.
func TestI1ResponseTooLargeRejected(t *testing.T) {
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
		PrivateKey: config.Secret(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})), AllowInsecureHTTP: true, HTTPTimeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}

	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"pad":"`))
		_, _ = w.Write([]byte(strings.Repeat("x", 2<<20)))
		_, _ = w.Write([]byte(`"}`))
	}))
	t.Cleanup(srv.Close)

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
}
