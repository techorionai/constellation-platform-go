package webhook

import (
	"net/http"
	"time"

	"github.com/techorionai/constellation-platform-go/egress"
	"github.com/techorionai/constellation-platform-go/internal/retryafter"
)

// Outcome is the class of a delivery attempt.
type Outcome string

// Values of Outcome.
const (
	Success Outcome = "success"
	Retry   Outcome = "retry"
	Gone    Outcome = "gone"
)

// Values of Result.ErrorKind.
const (
	KindTimeout        = "timeout"
	KindConnection     = "connection"
	KindAddressRefused = "address_refused"
	KindTLS            = "tls"
	KindRedirect       = "redirect"
	KindHTTPStatus     = "http_status"
)

// Result is the class of a delivery attempt.
type Result struct {
	Outcome   Outcome
	ErrorKind string
	// RetryAfter is the wait time that the receiver asked for. Zero means
	// that the caller uses the backoff. The caller limits it to Backoff.Max.
	RetryAfter time.Duration
}

// Classify gives the class of one delivery attempt from the status, the
// response headers, and the error of the request.
func Classify(status int, header http.Header, err error, now time.Time) Result {
	if err != nil {
		return Result{Outcome: Retry, ErrorKind: egress.Kind(err)}
	}
	switch {
	case status >= 200 && status < 300:
		return Result{Outcome: Success}
	case status == http.StatusGone:
		return Result{Outcome: Gone}
	case status >= 300 && status < 400:
		return Result{Outcome: Retry, ErrorKind: KindRedirect}
	case status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable:
		d, _ := retryafter.Parse(header.Get("Retry-After"), now)
		return Result{Outcome: Retry, ErrorKind: KindHTTPStatus, RetryAfter: d}
	}
	return Result{Outcome: Retry, ErrorKind: KindHTTPStatus}
}
