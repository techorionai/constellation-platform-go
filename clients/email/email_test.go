package email_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/techorionai/constellation-platform-go/auth"
	"github.com/techorionai/constellation-platform-go/clients/email"
	"github.com/techorionai/constellation-platform-go/resources/test/mock"
)

func okTokens() *mock.TokenSource {
	return &mock.TokenSource{TokenFunc: func(context.Context, string, ...string) (string, error) { return "tok", nil }}
}

var scopes = []string{"email:message:send"}

func newClient(t *testing.T, url string, ts auth.TokenSource, opts ...email.Option) *email.ClientWithResponses {
	t.Helper()
	c, err := email.New(email.Config{URL: url, Timeout: 2 * time.Second, AllowInsecureHTTP: true}, ts, scopes, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

const messageJSON = `{"id":"11111111-1111-4111-8111-111111111111","app":"demo","status":"queued","from":"a@example.com","to":["b@example.com"],"subject":"s","sendAt":"2026-01-01T00:00:00Z","createdAt":"2026-01-01T00:00:00Z","updatedAt":"2026-01-01T00:00:00Z"}`

// U1: the contract version and the generated names.
func TestU1ContractV0190(t *testing.T) {
	raw, err := os.ReadFile("../../api/openapi/CONTRACTS_VERSION")
	if err != nil || strings.TrimSpace(string(raw)) != "v0.19.0" {
		t.Fatalf("CONTRACTS_VERSION = %q, %v", raw, err)
	}
	// The code compiles only if the generated names exist.
	_ = (*email.ClientWithResponses).MessagesSendWithResponse
	_ = (*email.ClientWithResponses).MessagesGetWithResponse
	_ = (*email.ClientWithResponses).MessagesListWithResponse
	_ = (*email.ClientWithResponses).TemplatesListWithResponse
	_ = (*email.ClientWithResponses).TemplatesGetWithResponse
	_ = (*email.ClientWithResponses).TemplatesCreateWithResponse
	_ = (*email.ClientWithResponses).TemplatesUpdateWithResponse
	_ = (*email.ClientWithResponses).TemplatesDeleteWithResponse
	_ = (*email.ClientWithResponses).SenderRulesListWithResponse
	_ = (*email.ClientWithResponses).SenderRulesCreateWithResponse
	_ = (*email.ClientWithResponses).SenderRulesDeleteWithResponse
	_ = (*email.ClientWithResponses).SuppressionsListWithResponse
	_ = (*email.ClientWithResponses).SuppressionsLookupWithResponse
	_ = (*email.ClientWithResponses).SuppressionsCreateWithResponse
	_ = (*email.ClientWithResponses).SuppressionsDeleteWithResponse
	_ = (*email.ClientWithResponses).InboundMessagesListWithResponse
	_ = (*email.ClientWithResponses).InboundMessagesGetWithResponse
	_ = (*email.ClientWithResponses).InboundMessagesGetRawWithResponse
	_ = (*email.ClientWithResponses).InboundMessagesGetAttachmentWithResponse
	_ = []email.InboundAddress(email.InboundMessage{}.From)
	key := "k"
	_ = email.MessagesSendParams{IdempotencyKey: &key}
	var r email.MessagesSendResponse
	_, _, _, _ = r.ApplicationproblemJSON409, r.ApplicationproblemJSON422, r.ApplicationproblemJSON429, r.ApplicationproblemJSON503
	var u email.SendMessageRequest
	_ = u.FromTemplateSendRequest
	_ = u.FromContentSendRequest
	for _, f := range []string{"Constellation.Identity.openapi.yaml", "Constellation.Events.openapi.yaml", "Constellation.Email.openapi.yaml"} {
		if _, err := os.Stat("../../api/openapi/" + f); err != nil {
			t.Errorf("%s: %v", f, err)
		}
	}
	gen, err := os.ReadFile("email.gen.go")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(gen), "ProviderNotificationsReceive") {
		t.Error("the client has ProviderNotificationsReceive")
	}
}

// U2: config rules.
func TestU2Config(t *testing.T) {
	good := email.Config{URL: "http://localhost", Timeout: time.Second, AllowInsecureHTTP: true}
	for _, tc := range []struct {
		name string
		cfg  email.Config
		ts   auth.TokenSource
		sc   []string
		want string
	}{
		{"no url", email.Config{Timeout: time.Second}, okTokens(), scopes, "EMAIL__URL"},
		{"no host", email.Config{URL: "http://", Timeout: time.Second, AllowInsecureHTTP: true}, okTokens(), scopes, "EMAIL__URL"},
		{"http", email.Config{URL: "http://email:8080", Timeout: time.Second}, okTokens(), scopes, "EMAIL__URL"},
		{"no timeout", email.Config{URL: "http://localhost", AllowInsecureHTTP: true}, okTokens(), scopes, "EMAIL__TIMEOUT"},
		{"no token source", good, nil, scopes, "token source"},
		{"no scopes", good, okTokens(), nil, "scope"},
	} {
		_, err := email.New(tc.cfg, tc.ts, tc.sc)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want text %q", tc.name, err, tc.want)
		}
	}
	if _, err := email.New(email.Config{URL: "http://email:8080", Timeout: time.Second, AllowInsecureHTTP: true}, okTokens(), scopes); err != nil {
		t.Errorf("valid config: %v", err)
	}
}

// U3: template send and content send with an Idempotency-Key.
func TestU3Send(t *testing.T) {
	type seen struct {
		path, auth, key string
		body            map[string]json.RawMessage
	}
	var got []seen
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s := seen{path: r.Method + " " + r.URL.Path, auth: r.Header.Get("Authorization"), key: r.Header.Get("Idempotency-Key")}
		_ = json.NewDecoder(r.Body).Decode(&s.body)
		got = append(got, s)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(messageJSON))
	}))
	t.Cleanup(srv.Close)
	var aud string
	ts := &mock.TokenSource{TokenFunc: func(_ context.Context, a string, _ ...string) (string, error) { aud = a; return "tok", nil }}
	c := newClient(t, srv.URL, ts)

	var tpl email.SendMessageRequest
	if err := tpl.FromTemplateSendRequest(email.TemplateSendRequest{
		From: "a@example.com", To: []email.EmailAddress{"b@example.com"},
		Template: email.TemplateReference{Key: "welcome", Variables: map[string]email.TemplateVariableValue{}},
	}); err != nil {
		t.Fatal(err)
	}
	var cnt email.SendMessageRequest
	if err := cnt.FromContentSendRequest(email.ContentSendRequest{
		From: "a@example.com", To: []email.EmailAddress{"b@example.com"},
		Content: email.MessageContent{Subject: "s", Text: "t"},
	}); err != nil {
		t.Fatal(err)
	}
	for i, body := range []email.SendMessageRequest{tpl, cnt} {
		key := []string{"key-1", "key-2"}[i]
		resp, err := c.MessagesSendWithResponse(context.Background(), &email.MessagesSendParams{IdempotencyKey: &key}, body)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode() != 202 || resp.JSON202 == nil {
			t.Fatalf("status %d", resp.StatusCode())
		}
		if err := email.ResponseError(resp.HTTPResponse, resp.Body); err != nil {
			t.Errorf("ResponseError = %v", err)
		}
	}
	if aud != "email" {
		t.Errorf("audience = %q", aud)
	}
	if len(got) != 2 {
		t.Fatalf("requests = %d", len(got))
	}
	for i, s := range got {
		if s.path != "POST /v1/messages" || s.auth != "Bearer tok" || s.key != []string{"key-1", "key-2"}[i] {
			t.Errorf("request %d = %+v", i, s)
		}
		_, hasT := s.body["template"]
		_, hasC := s.body["content"]
		if hasT == hasC || hasT != (i == 0) {
			t.Errorf("request %d body keys: template %v content %v", i, hasT, hasC)
		}
	}
}

// U4: the error map.
func TestU4ErrorMap(t *testing.T) {
	type tc struct {
		name   string
		status int
		code   string
		header map[string]string
		want   error
		wait   time.Duration
		hasRA  bool
	}
	cases := []tc{
		{name: "400", status: 400, want: email.ErrInvalid},
		{name: "413", status: 413, want: email.ErrInvalid},
		{name: "401", status: 401, want: email.ErrDenied},
		{name: "403", status: 403, want: email.ErrDenied},
		{name: "404 message", status: 404, code: "message_not_found", want: email.ErrNotFound},
		{name: "404 template", status: 404, code: "template_not_found", want: email.ErrNotFound},
		{name: "404 inbound", status: 404, code: "inbound_message_not_found", want: email.ErrNotFound},
		{name: "404 attachment", status: 404, code: "attachment_not_found", want: email.ErrNotFound},
		{name: "409 in progress", status: 409, code: "idempotency_request_in_progress", header: map[string]string{"Retry-After": "7"}, want: email.ErrIdempotencyInProgress, wait: 7 * time.Second, hasRA: true},
		{name: "409 in progress no header", status: 409, code: "idempotency_request_in_progress", want: email.ErrIdempotencyInProgress},
		{name: "409 template key", status: 409, code: "template_key_taken", want: email.ErrConflict},
		{name: "409 sender rule", status: 409, code: "sender_rule_exists", want: email.ErrConflict},
		{name: "409 suppression", status: 409, code: "suppression_exists", want: email.ErrConflict},
		{name: "422 reused", status: 422, code: "idempotency_key_reused", want: email.ErrIdempotencyKeyReused},
		{name: "422 sender", status: 422, code: "sender_not_allowed", want: email.ErrSenderNotAllowed},
		{name: "422 template", status: 422, code: "template_not_found", want: email.ErrTemplateNotFound},
		{name: "422 variables", status: 422, code: "template_variables_invalid", want: email.ErrTemplateVariablesInvalid},
		{name: "422 validation", status: 422, code: "validation_failed", want: email.ErrInvalid},
		{name: "422 syntax", status: 422, code: "template_syntax_invalid", want: email.ErrInvalid},
		{name: "422 no body", status: 422, want: email.ErrInvalid},
		{name: "408", status: 408, want: email.ErrUnavailable},
		{name: "429", status: 429, header: map[string]string{"Retry-After": "7"}, want: email.ErrUnavailable, wait: 7 * time.Second, hasRA: true},
		{name: "429 no header", status: 429, want: email.ErrUnavailable},
		{name: "500", status: 500, want: email.ErrUnavailable},
		{name: "503 no header", status: 503, want: email.ErrUnavailable},
		{name: "503 header", status: 503, header: map[string]string{"Retry-After": "30"}, want: email.ErrUnavailable, wait: 30 * time.Second, hasRA: true},
		{name: "502", status: 502, want: email.ErrUnavailable},
		{name: "405", status: 405, want: email.ErrRejected},
		{name: "410", status: 410, want: email.ErrRejected},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				for k, v := range c.header {
					w.Header().Set(k, v)
				}
				if c.code != "" {
					w.Header().Set("Content-Type", "application/problem+json")
				}
				w.WriteHeader(c.status)
				if c.code != "" {
					_ = json.NewEncoder(w).Encode(map[string]any{"type": "about:blank", "title": "t", "status": c.status, "code": c.code})
				}
			}))
			t.Cleanup(srv.Close)
			resp, err := newClient(t, srv.URL, okTokens()).MessagesGetWithResponse(context.Background(), email.ResourceId{})
			if err != nil {
				t.Fatal(err)
			}
			got := email.ResponseError(resp.HTTPResponse, resp.Body)
			if !errors.Is(got, c.want) {
				t.Fatalf("err = %v, want %v", got, c.want)
			}
			var e *email.Error
			if !errors.As(got, &e) || e.Status != c.status || e.Code != c.code {
				t.Errorf("error = %+v", e)
			}
			d, ok := email.RetryAfter(got)
			if ok != c.hasRA || d != c.wait {
				t.Errorf("RetryAfter = %v %v", d, ok)
			}
		})
	}

	// 2xx and nil.
	if err := email.ResponseError(&http.Response{StatusCode: 202}, nil); err != nil {
		t.Errorf("202: %v", err)
	}
	if err := email.RequestError(nil); err != nil {
		t.Errorf("nil: %v", err)
	}

	// Request errors.
	for _, rc := range []struct {
		name string
		err  error
		want error
		wait time.Duration
		ok   bool
	}{
		{"invalid_client", &auth.OAuthError{Code: "invalid_client"}, email.ErrDenied, 0, false},
		{"invalid_scope", &auth.OAuthError{Code: "invalid_scope"}, email.ErrDenied, 0, false},
		{"unauthorized_client", &auth.OAuthError{Code: "unauthorized_client"}, email.ErrDenied, 0, false},
		{"other oauth", &auth.OAuthError{Code: "server_error"}, email.ErrUnavailable, 0, false},
		{"token unavailable", auth.ErrTokenUnavailable, email.ErrUnavailable, 0, false},
		{"token unavailable wait", &auth.UnavailableError{Err: auth.ErrTokenUnavailable, RetryAfter: 9 * time.Second}, email.ErrUnavailable, 9 * time.Second, true},
		{"canceled", context.Canceled, context.Canceled, 0, false},
		{"network", errors.New("dial tcp: refused"), email.ErrUnavailable, 0, false},
		{"too large, U8", email.ErrResponseTooLarge, email.ErrRejected, 0, false},
	} {
		got := email.RequestError(rc.err)
		if !errors.Is(got, rc.want) {
			t.Errorf("%s: err = %v", rc.name, got)
		}
		if rc.name == "canceled" && errors.Is(got, email.ErrUnavailable) {
			t.Error("canceled maps to ErrUnavailable")
		}
		if d, ok := email.RetryAfter(got); ok != rc.ok || d != rc.wait {
			t.Errorf("%s: RetryAfter = %v %v", rc.name, d, ok)
		}
		if rc.name == "too large, U8" {
			var ee *email.Error
			if !errors.As(got, &ee) || ee.Status != 0 {
				t.Errorf("%s: Status = %+v, want 0", rc.name, ee)
			}
		}
	}
	if _, ok := email.RetryAfter(errors.New("x")); ok {
		t.Error("RetryAfter of a plain error")
	}
	if !errors.Is(email.ResponseError(nil, nil), email.ErrUnavailable) {
		t.Error("nil response")
	}
}

// U5: no redirect, and a response above the limit.
func TestU5RedirectAndLimit(t *testing.T) {
	var hit atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hit.Store(true) }))
	t.Cleanup(target.Close)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	t.Cleanup(srv.Close)
	resp, err := newClient(t, srv.URL, okTokens()).MessagesGetWithResponse(context.Background(), email.ResourceId{})
	if err != nil {
		t.Fatalf("the client must return the 302 response: %v", err)
	}
	got := email.ResponseError(resp.HTTPResponse, resp.Body)
	var ee *email.Error
	if !errors.Is(got, email.ErrRejected) || !errors.As(got, &ee) || ee.Status != http.StatusFound {
		t.Errorf("302 error = %v", got)
	}
	if hit.Load() {
		t.Error("the client followed the redirect")
	}

	big := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(strings.Repeat("x", 1<<20+1)))
	}))
	t.Cleanup(big.Close)
	_, err = newClient(t, big.URL, okTokens()).MessagesGetWithResponse(context.Background(), email.ResourceId{})
	got = email.RequestError(err)
	if !errors.Is(got, email.ErrRejected) || errors.Is(got, email.ErrUnavailable) || !errors.Is(got, email.ErrResponseTooLarge) || !errors.As(got, &ee) || ee.Status != http.StatusOK {
		t.Errorf("err = %v", got)
	}
}

// U7: WithMaxResponseBytes.
func TestU7MaxResponseBytes(t *testing.T) {
	good := email.Config{URL: "http://localhost", Timeout: time.Second, AllowInsecureHTTP: true}
	for _, n := range []int64{1023, 64<<20 + 1} {
		if _, err := email.New(good, okTokens(), scopes, email.WithMaxResponseBytes(n)); err == nil || !strings.Contains(err.Error(), "WithMaxResponseBytes") {
			t.Errorf("%d: err = %v", n, err)
		}
	}
	if _, err := email.New(good, okTokens(), scopes, email.WithMaxResponseBytes(2<<20)); err != nil {
		t.Errorf("2 MiB: %v", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		pad := strings.Repeat("x", 3<<19) // 1.5 MiB
		_, _ = w.Write([]byte(`{"items":[],"pad":"` + pad + `"}`))
	}))
	t.Cleanup(srv.Close)
	resp, err := newClient(t, srv.URL, okTokens(), email.WithMaxResponseBytes(2<<20)).MessagesListWithResponse(context.Background(), &email.MessagesListParams{})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Body) < 3<<19 {
		t.Errorf("body = %d bytes", len(resp.Body))
	}
}

// U8: no provider name in the client code.
func TestU8NoProviderNames(t *testing.T) {
	re := regexp.MustCompile(`(?i)\b(ses|sns|s3|smtp|aws|amazon|x-amz)\b|ProviderNotification|ProviderKey`)
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("files %v, %v", files, err)
	}
	for _, f := range files {
		if f == "email_test.go" || f == "inbound_test.go" || f == "integration_test.go" {
			continue // The tests name the terms to scan for.
		}
		b, err := os.ReadFile(f) //nolint:gosec // The file names come from the package folder.
		if err != nil {
			t.Fatal(err)
		}
		if m := re.FindString(string(b)); m != "" {
			t.Errorf("%s has the provider term %q", f, m)
		}
	}
}

// bigStatusServer answers each request with a status and a body above the limit.
func bigStatusServer(t *testing.T, status int) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(strings.Repeat("x", 2<<20)))
	}))
	t.Cleanup(s.Close)
	return s
}

// U3, U4, U5: a response above the limit gets its kind from the status.
func TestU3U4U5TooLargeByStatus(t *testing.T) {
	cases := []struct {
		status int
		want   error
	}{
		{200, email.ErrRejected},
		{502, email.ErrUnavailable}, {503, email.ErrUnavailable}, {408, email.ErrUnavailable}, {429, email.ErrUnavailable},
		{401, email.ErrDenied}, {403, email.ErrDenied},
		{302, email.ErrRejected}, {400, email.ErrRejected}, {413, email.ErrRejected}, {422, email.ErrRejected},
	}
	for _, c := range cases {
		srv := bigStatusServer(t, c.status)
		_, err := newClient(t, srv.URL, okTokens()).MessagesGetWithResponse(context.Background(), email.ResourceId{})
		got := email.RequestError(err)
		var ee *email.Error
		if !errors.Is(got, c.want) || !errors.Is(got, email.ErrResponseTooLarge) || !errors.As(got, &ee) || ee.Status != c.status {
			t.Errorf("status %d: err = %v", c.status, got)
		}
		for _, other := range []error{email.ErrRejected, email.ErrUnavailable, email.ErrDenied} {
			if errors.Is(other, c.want) {
				continue
			}
			if errors.Is(got, other) {
				t.Errorf("status %d: err also matches %v", c.status, other)
			}
		}
	}
}

// U6: a 503 with a large Content-Length on the inbound raw operation.
func TestU6TooLargeContentLength503(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "99999999")
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(srv.Close)
	_, err := newClient(t, srv.URL, okTokens()).InboundMessagesGetRawWithResponse(context.Background(), email.ResourceId{})
	got := email.RequestError(err)
	var ee *email.Error
	if !errors.Is(got, email.ErrUnavailable) || !errors.As(got, &ee) || ee.Status != http.StatusServiceUnavailable {
		t.Errorf("err = %v", got)
	}
}
