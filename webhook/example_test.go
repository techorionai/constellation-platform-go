package webhook_test

import (
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/techorionai/constellation-platform-go/webhook"
)

func Example() {
	secret, _ := webhook.ParseSecret(webhook.GenerateSecret())
	now := time.Now()
	body := []byte(`{"type":"user.created"}`)

	sig, _ := webhook.Sign("msg_1", now, body, secret)
	h := http.Header{}
	h.Set(webhook.HeaderID, "msg_1")
	h.Set(webhook.HeaderTimestamp, strconv.FormatInt(now.Unix(), 10))
	h.Set(webhook.HeaderSignature, sig)

	fmt.Println(webhook.Verify(h, body, now, webhook.DefaultTolerance, secret))
	// Output: <nil>
}
