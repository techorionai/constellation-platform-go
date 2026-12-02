package email_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/techorionai/constellation-platform-go/clients/email"
)

func sentMessage() string {
	return `{"id":"11111111-1111-4111-8111-111111111111","app":"demo","status":"sent","from":"a@example.com","to":["b@example.com"],"subject":"s","sendAt":"2026-01-01T00:00:00Z","createdAt":"2026-01-01T00:00:00Z","updatedAt":"2026-01-01T00:00:00Z","sentAt":"2026-01-01T00:00:01Z","messageIdHeader":"<a@email.amazonses.com>"}`
}

func queuedMessage() string {
	return `{"id":"11111111-1111-4111-8111-111111111111","app":"demo","status":"queued","from":"a@example.com","to":["b@example.com"],"subject":"s","sendAt":"2026-01-01T00:00:00Z","createdAt":"2026-01-01T00:00:00Z","updatedAt":"2026-01-01T00:00:00Z"}`
}

// U4: a sent message has MessageIdHeader and SentAt.
func TestU4MessageIdHeaderOnGet(t *testing.T) {
	srv := jsonServer(t, sentMessage())
	resp, err := newClient(t, srv.URL, okTokens()).MessagesGetWithResponse(context.Background(), email.ResourceId{})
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

// U5: a queued message from the 202 response has no MessageIdHeader.
func TestU5MessageIdHeaderNilOn202(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(queuedMessage()))
	}))
	t.Cleanup(srv.Close)
	var body email.SendMessageRequest
	if err := body.FromContentSendRequest(email.ContentSendRequest{
		From: "a@example.com", To: []email.EmailAddress{"b@example.com"},
		Content: email.MessageContent{Subject: "s", Text: "t"},
	}); err != nil {
		t.Fatal(err)
	}
	key := "k1"
	resp, err := newClient(t, srv.URL, okTokens()).MessagesSendWithResponse(context.Background(), &email.MessagesSendParams{IdempotencyKey: &key}, body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.JSON202 == nil {
		t.Fatalf("status %d, body %.200s", resp.StatusCode(), resp.Body)
	}
	if resp.JSON202.MessageIdHeader != nil {
		t.Fatalf("MessageIdHeader = %v", *resp.JSON202.MessageIdHeader)
	}
}
