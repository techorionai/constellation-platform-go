//go:build integration

package integration_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	authjwt "github.com/techorionai/constellation-platform-go/auth/jwt"
	"github.com/techorionai/constellation-platform-go/clients/email"
	"github.com/techorionai/constellation-platform-go/resources/test/issuer"
)

const inboundScope = "email:inbound:read"

const inboundBody = `{"id":"22222222-2222-4222-8222-222222222222","receivedAt":"2026-01-01T00:00:00Z","recipients":["b@example.com"],"sizeBytes":10,"from":[{"address":"a@example.com"}],"autoSubmitted":false,"textTruncated":false,"htmlTruncated":false,"attachments":[],"verdicts":{"spf":"pass","dkim":"pass","dmarc":"pass","spam":"pass","virus":"none"}}`

// inboundServer is a local server that checks the token with auth/jwt and the
// scope email:inbound:read. The raw operation returns raw.
func inboundServer(t *testing.T, iss *issuer.Issuer, raw []byte) *httptest.Server {
	t.Helper()
	v, err := authjwt.New(authjwt.Config{Issuer: iss.Issuer(), Audience: email.Audience, JWKSURL: iss.URL(), AllowInsecureHTTP: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(v.Close)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		const prefix = "Bearer "
		h := r.Header.Get("Authorization")
		if len(h) <= len(prefix) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		p, err := v.Verify(r.Context(), h[len(prefix):])
		if err != nil || !p.HasScopes(inboundScope) || p.Audience != email.Audience {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/raw") {
			w.Header().Set("Content-Type", "message/rfc822")
			_, _ = w.Write(raw)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(inboundBody))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// I1b: InboundMessagesGet with a token of the test issuer.
func TestI1bInboundGetWithIssuerToken(t *testing.T) {
	iss := issuer.New(t)
	srv := inboundServer(t, iss, nil)
	mk := func(scope string) *email.ClientWithResponses {
		ts := tokenFunc(func(_ context.Context, aud string, _ ...string) (string, error) {
			return iss.Mint(t, issuer.Claims{Audience: aud, Scope: scope}), nil
		})
		c, err := email.New(email.Config{URL: srv.URL, Timeout: 5 * time.Second, AllowInsecureHTTP: true}, ts, []string{inboundScope})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	resp, err := mk(inboundScope).InboundMessagesGetWithResponse(context.Background(), email.ResourceId{})
	if err != nil {
		t.Fatal(err)
	}
	if resp.JSON200 == nil || len(resp.JSON200.From) != 1 {
		t.Fatalf("status %d, body %s", resp.StatusCode(), resp.Body)
	}
	resp, err = mk("email:message:read").InboundMessagesGetWithResponse(context.Background(), email.ResourceId{})
	if err != nil {
		t.Fatal(err)
	}
	if got := email.ResponseError(resp.HTTPResponse, resp.Body); !errors.Is(got, email.ErrDenied) {
		t.Errorf("err = %v", got)
	}
}

// I2b: a raw message of 5 MiB with the large limit and with the default limit.
func TestI2bInboundRawLimit(t *testing.T) {
	iss := issuer.New(t)
	raw := bytes.Repeat([]byte("x"), 5<<20)
	srv := inboundServer(t, iss, raw)
	ts := tokenFunc(func(_ context.Context, aud string, _ ...string) (string, error) {
		return iss.Mint(t, issuer.Claims{Audience: aud, Scope: inboundScope}), nil
	})
	cfg := email.Config{URL: srv.URL, Timeout: 10 * time.Second, AllowInsecureHTTP: true}
	big, err := email.New(cfg, ts, []string{inboundScope}, email.WithMaxResponseBytes(64<<20))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := big.InboundMessagesGetRawWithResponse(context.Background(), email.ResourceId{})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(resp.Body, raw) {
		t.Errorf("body has %d bytes", len(resp.Body))
	}
	small, err := email.New(cfg, ts, []string{inboundScope})
	if err != nil {
		t.Fatal(err)
	}
	_, err = small.InboundMessagesGetRawWithResponse(context.Background(), email.ResourceId{})
	got := email.RequestError(err)
	if !errors.Is(got, email.ErrResponseTooLarge) || !errors.Is(got, email.ErrRejected) || errors.Is(got, email.ErrUnavailable) {
		t.Errorf("err = %v", got)
	}
}

// I2: a 503 with a 2 MiB body on the inbound raw read, with an issuer token.
func TestI2InboundRaw503TooLarge(t *testing.T) {
	iss := issuer.New(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write(bytes.Repeat([]byte("x"), 2<<20))
	}))
	t.Cleanup(srv.Close)
	ts := tokenFunc(func(_ context.Context, aud string, _ ...string) (string, error) {
		return iss.Mint(t, issuer.Claims{Audience: aud, Scope: inboundScope}), nil
	})
	c, err := email.New(email.Config{URL: srv.URL, Timeout: 10 * time.Second, AllowInsecureHTTP: true}, ts, []string{inboundScope})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.InboundMessagesGetRawWithResponse(context.Background(), email.ResourceId{})
	got := email.RequestError(err)
	var ee *email.Error
	if !errors.Is(got, email.ErrUnavailable) || !errors.Is(got, email.ErrResponseTooLarge) || !errors.As(got, &ee) || ee.Status != http.StatusServiceUnavailable {
		t.Errorf("err = %v", got)
	}
}
