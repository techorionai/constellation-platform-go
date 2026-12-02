//go:build integration

package integration_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/techorionai/constellation-platform-go/auth"
	authjwt "github.com/techorionai/constellation-platform-go/auth/jwt"
	"github.com/techorionai/constellation-platform-go/clients/email"
	"github.com/techorionai/constellation-platform-go/resources/test/issuer"
)

// I1: a token from the test issuer goes through the client to a server that
// checks the token with auth/jwt.
func TestI1SendWithIssuerToken(t *testing.T) {
	iss := issuer.New(t)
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
		if err != nil || !p.HasScopes("email:message:send") || p.Audience != email.Audience {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(messageBody))
	}))
	t.Cleanup(srv.Close)

	ts := tokenFunc(func(_ context.Context, aud string, scopes ...string) (string, error) {
		return iss.Mint(t, issuer.Claims{Audience: aud, Scope: scopes[0]}), nil
	})
	c, err := email.New(email.Config{URL: srv.URL, Timeout: 5 * time.Second, AllowInsecureHTTP: true}, ts, []string{"email:message:send"})
	if err != nil {
		t.Fatal(err)
	}
	var body email.SendMessageRequest
	if err := body.FromContentSendRequest(email.ContentSendRequest{
		From: "a@example.com", To: []email.EmailAddress{"b@example.com"},
		Content: email.MessageContent{Subject: "s", Text: "t"},
	}); err != nil {
		t.Fatal(err)
	}
	key := "k1"
	resp, err := c.MessagesSendWithResponse(context.Background(), &email.MessagesSendParams{IdempotencyKey: &key}, body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode() != http.StatusAccepted {
		t.Fatalf("status = %d", resp.StatusCode())
	}
}

type tokenFunc func(ctx context.Context, audience string, scopes ...string) (string, error)

func (f tokenFunc) Token(ctx context.Context, audience string, scopes ...string) (string, error) {
	return f(ctx, audience, scopes...)
}

var _ auth.TokenSource = tokenFunc(nil)

const messageBody = `{"id":"11111111-1111-4111-8111-111111111111","app":"demo","status":"queued","from":"a@example.com","to":["b@example.com"],"subject":"s","sendAt":"2026-01-01T00:00:00Z","createdAt":"2026-01-01T00:00:00Z","updatedAt":"2026-01-01T00:00:00Z"}`

// I1: MessagesGet with a token of the test issuer reads messageIdHeader and sentAt.
func TestI1MessageIdHeaderGet(t *testing.T) {
	iss := issuer.New(t)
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
		if err != nil || !p.HasScopes("email:message:read") || p.Audience != email.Audience {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(sentMessageBody))
	}))
	t.Cleanup(srv.Close)
	ts := tokenFunc(func(_ context.Context, aud string, scopes ...string) (string, error) {
		return iss.Mint(t, issuer.Claims{Audience: aud, Scope: scopes[0]}), nil
	})
	c, err := email.New(email.Config{URL: srv.URL, Timeout: 5 * time.Second, AllowInsecureHTTP: true}, ts, []string{"email:message:read"})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.MessagesGetWithResponse(context.Background(), email.ResourceId{})
	if err != nil {
		t.Fatal(err)
	}
	if resp.JSON200 == nil || resp.JSON200.SentAt == nil {
		t.Fatalf("status %d, body %.200s", resp.StatusCode(), resp.Body)
	}
	if h := resp.JSON200.MessageIdHeader; h == nil || *h != "<a@email.amazonses.com>" {
		t.Fatalf("MessageIdHeader = %v", h)
	}
}

const sentMessageBody = `{"id":"11111111-1111-4111-8111-111111111111","app":"demo","status":"sent","from":"a@example.com","to":["b@example.com"],"subject":"s","sendAt":"2026-01-01T00:00:00Z","createdAt":"2026-01-01T00:00:00Z","updatedAt":"2026-01-01T00:00:00Z","sentAt":"2026-01-01T00:00:01Z","messageIdHeader":"<a@email.amazonses.com>"}`
