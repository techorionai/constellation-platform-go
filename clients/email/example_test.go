package email_test

import (
	"context"
	"errors"
	"log"

	"github.com/techorionai/constellation-platform-go/auth"
	"github.com/techorionai/constellation-platform-go/clients/email"
	"github.com/techorionai/constellation-platform-go/config"
)

// ExampleNew shows a template send and a content send with an Idempotency-Key.
// It has no Output comment, because it needs the email service.
func ExampleNew() {
	var cfg struct {
		Email email.Config `envPrefix:"EMAIL__"`
	}
	if err := config.Load("DEMO_", &cfg); err != nil {
		log.Fatal(err)
	}
	// In a service, src is the token source of auth/clientcred.
	var src auth.TokenSource
	c, err := email.New(cfg.Email, src, []string{"email:message:send"})
	if err != nil {
		log.Fatal(err)
	}
	ctx := context.Background()

	// A template send.
	var body email.SendMessageRequest
	if err := body.FromTemplateSendRequest(email.TemplateSendRequest{
		From:     "no-reply@example.com",
		To:       []email.EmailAddress{"user@example.com"},
		Template: email.TemplateReference{Key: "welcome", Variables: map[string]email.TemplateVariableValue{"name": "Ada"}},
	}); err != nil {
		log.Fatal(err)
	}
	key := "welcome-user-42"
	resp, err := c.MessagesSendWithResponse(ctx, &email.MessagesSendParams{IdempotencyKey: &key}, body)
	if err != nil {
		err = email.RequestError(err)
	} else {
		err = email.ResponseError(resp.HTTPResponse, resp.Body)
	}
	switch {
	case err == nil:
		log.Print("queued: ", resp.JSON202.Id)
	case errors.Is(err, email.ErrIdempotencyInProgress), errors.Is(err, email.ErrUnavailable):
		// Send the same request with the same key again after the wait time.
		wait, _ := email.RetryAfter(err)
		log.Print("retry after ", wait)
	default:
		log.Print(err)
	}

	// A content send.
	var content email.SendMessageRequest
	if err := content.FromContentSendRequest(email.ContentSendRequest{
		From:    "no-reply@example.com",
		To:      []email.EmailAddress{"user@example.com"},
		Content: email.MessageContent{Subject: "Hello", Text: "Hello."},
	}); err != nil {
		log.Fatal(err)
	}
	key = "hello-user-42"
	if _, err := c.MessagesSendWithResponse(ctx, &email.MessagesSendParams{IdempotencyKey: &key}, content); err != nil {
		log.Print(email.RequestError(err))
	}
}
