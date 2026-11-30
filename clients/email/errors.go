package email

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/techorionai/constellation-platform-go/auth"
	"github.com/techorionai/constellation-platform-go/internal/limithttp"
	"github.com/techorionai/constellation-platform-go/internal/retryafter"
)

// Errors of the email client. Use [errors.Is] with them.
var (
	// ErrInvalid is a request that the service refuses as not valid (400, 413,
	// and 422 with other codes). A retry with the same request gives the same
	// result.
	ErrInvalid = errors.New("clients/email: request is not valid")
	// ErrNotFound is a message, template, or other item that does not exist.
	ErrNotFound = errors.New("clients/email: not found")
	// ErrConflict is a request that conflicts with the state of the service, for
	// example a template key that exists.
	ErrConflict = errors.New("clients/email: conflict")
	// ErrDenied is a request that the token or the role does not allow (401 and
	// 403, also for a too-large response). A 401 can come from an old token. A
	// caller can get a new token and send the request one more time. A 403 is
	// permanent for this token.
	ErrDenied = errors.New("clients/email: denied")
	// ErrUnavailable is a failure that a retry can fix (408, 429, or 5xx, also
	// for a too-large response). [RetryAfter] can give a wait time, but a
	// too-large response has none.
	ErrUnavailable = errors.New("clients/email: service unavailable")
	// ErrRejected is another 4xx result or a 3xx result. The client does not
	// follow a redirect.
	ErrRejected = errors.New("clients/email: request rejected")
	// ErrIdempotencyKeyReused is an Idempotency-Key that the caller used with a
	// different request body.
	ErrIdempotencyKeyReused = errors.New("clients/email: idempotency key reused with a different request")
	// ErrIdempotencyInProgress is a retry while the first request with the same
	// Idempotency-Key is in progress. Wait and send the same request again.
	ErrIdempotencyInProgress = errors.New("clients/email: request with this idempotency key is in progress")
	// ErrSenderNotAllowed is a sender address that no sender rule of the app
	// allows.
	ErrSenderNotAllowed = errors.New("clients/email: sender not allowed")
	// ErrTemplateNotFound is a send that names a template that does not exist.
	ErrTemplateNotFound = errors.New("clients/email: template not found")
	// ErrTemplateVariablesInvalid is a send with variables that do not fit the
	// template.
	ErrTemplateVariablesInvalid = errors.New("clients/email: template variables not valid")
)

// Error is a failure result of the email service or of the request. It wraps
// one of the errors of this package.
type Error struct {
	// Status is the HTTP status. It is 0 for an error before a response. For a
	// too-large response, it is the status of the response, also a 2xx status.
	Status int
	// Code is the code of the problem document, or empty.
	Code string
	// RetryAfter is the wait time of the service or of the token endpoint. It
	// is valid only if HasRetryAfter is true.
	RetryAfter time.Duration
	// HasRetryAfter is true if RetryAfter is valid.
	HasRetryAfter bool

	kind  error
	cause error
}

// Error returns the text of the error.
func (e *Error) Error() string {
	s := e.kind.Error()
	if e.Status != 0 {
		s += fmt.Sprintf(": status %d", e.Status)
	}
	if e.Code != "" {
		s += " (" + e.Code + ")"
	}
	if e.cause != nil {
		s += ": " + e.cause.Error()
	}
	return s
}

// Unwrap gives the sentinel error and the cause.
func (e *Error) Unwrap() []error {
	if e.cause != nil {
		return []error{e.kind, e.cause}
	}
	return []error{e.kind}
}

// RetryAfter returns the wait time of an error from [RequestError] or
// [ResponseError]. The second result is false if the error has no valid wait
// time.
func RetryAfter(err error) (time.Duration, bool) {
	var e *Error
	if errors.As(err, &e) && e.HasRetryAfter {
		return e.RetryAfter, true
	}
	return 0, false
}

// ResponseError maps the response of a generated call to an error. It returns
// nil for a 2xx status. The body is the response body, for example the Body
// field of a generated response. It can be nil.
func ResponseError(resp *http.Response, body []byte) error {
	if resp == nil {
		return &Error{kind: ErrUnavailable, cause: errors.New("no response")}
	}
	status := resp.StatusCode
	if status >= 200 && status < 300 {
		return nil
	}
	var p struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(body, &p)
	e := &Error{Status: status, Code: p.Code}
	switch {
	case status == http.StatusBadRequest, status == http.StatusRequestEntityTooLarge:
		e.kind = ErrInvalid
	case status == http.StatusUnauthorized, status == http.StatusForbidden:
		e.kind = ErrDenied
	case status == http.StatusNotFound:
		e.kind = ErrNotFound
	case status == http.StatusConflict && p.Code == "idempotency_request_in_progress":
		e.kind = ErrIdempotencyInProgress
		if d, ok := retryafter.Parse(resp.Header.Get("Retry-After"), time.Now()); ok && d > 0 {
			e.RetryAfter, e.HasRetryAfter = d, true
		}
	case status == http.StatusConflict:
		e.kind = ErrConflict
	case status == http.StatusUnprocessableEntity:
		switch p.Code {
		case "idempotency_key_reused":
			e.kind = ErrIdempotencyKeyReused
		case "sender_not_allowed":
			e.kind = ErrSenderNotAllowed
		case "template_not_found":
			e.kind = ErrTemplateNotFound
		case "template_variables_invalid":
			e.kind = ErrTemplateVariablesInvalid
		default:
			e.kind = ErrInvalid
		}
	case status == http.StatusRequestTimeout, status == http.StatusTooManyRequests, status >= 500:
		e.kind = ErrUnavailable
		if d, ok := retryafter.FromStatus(status, resp.Header, time.Now()); ok && d > 0 {
			e.RetryAfter, e.HasRetryAfter = d, true
		}
	default:
		e.kind = ErrRejected
	}
	return e
}

// RequestError maps the error of a generated call, that is an error before a
// response, to an error of this package. It returns nil for a nil error.
func RequestError(err error) error {
	if err == nil {
		return nil
	}
	var oe *auth.OAuthError
	if errors.As(err, &oe) {
		switch oe.Code {
		case "invalid_client", "invalid_scope", "unauthorized_client":
			return &Error{kind: ErrDenied, cause: fmt.Errorf("token endpoint returned %s", oe.Code)}
		}
		return &Error{kind: ErrUnavailable, cause: fmt.Errorf("token endpoint returned %s", oe.Code)}
	}
	// A cancel by the caller is not a failure that a retry can fix.
	if errors.Is(err, context.Canceled) {
		return &Error{kind: context.Canceled, cause: err}
	}
	// A response above the limit gets its kind from the HTTP status. A 2xx,
	// 3xx, or fixed 4xx status is permanent, because a retry gets the same
	// body. A 5xx, 408, or 429 status can be a proxy error page, so a retry can
	// work. Status is the status of the response, also a 2xx status.
	if errors.Is(err, ErrResponseTooLarge) {
		st, _ := limithttp.Status(err)
		e := &Error{Status: st, kind: ErrRejected, cause: err}
		switch limithttp.Classify(err) {
		case limithttp.ClassDenied:
			e.kind = ErrDenied
		case limithttp.ClassUnavailable:
			e.kind = ErrUnavailable
		}
		return e
	}
	// This covers auth.ErrTokenUnavailable, a network error, and a time out.
	// The wait time of the token endpoint goes on.
	e := &Error{kind: ErrUnavailable, cause: err}
	if d, ok := auth.RetryAfter(err); ok && d > 0 {
		e.RetryAfter, e.HasRetryAfter = d, true
	}
	return e
}
