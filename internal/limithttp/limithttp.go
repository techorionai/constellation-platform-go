// Package limithttp limits the size of the response body of an HTTP client.
package limithttp

import (
	"errors"
	"io"
	"net/http"
)

// TooLargeError is the error of a response body above the limit. It wraps the
// error Err of the transport and keeps the HTTP status of the response. A
// caller can use the status to decide if a retry can help.
type TooLargeError struct {
	Err    error
	Status int
}

// Error returns the text of Err.
func (e *TooLargeError) Error() string { return e.Err.Error() }

// Unwrap returns Err.
func (e *TooLargeError) Unwrap() error { return e.Err }

// Status returns the HTTP status of the response that was too large. The
// second result is false if err does not hold a [TooLargeError].
func Status(err error) (int, bool) {
	var te *TooLargeError
	if errors.As(err, &te) {
		return te.Status, true
	}
	return 0, false
}

// Class is the kind of a too-large response, by HTTP status.
type Class int

const (
	// ClassRejected is permanent. A retry gets the same body.
	ClassRejected Class = iota
	// ClassDenied is a 401 or 403 status.
	ClassDenied
	// ClassUnavailable is a 408, 429, or 5xx status. A retry can work, for
	// example after a proxy error page.
	ClassUnavailable
)

// Classify gives the class of a too-large response by its status. Call it only
// for an error that matches the ErrResponseTooLarge of the client. It returns
// [ClassRejected] for nil, for an error with no status, and for each other
// error.
func Classify(err error) Class {
	st, ok := Status(err)
	if !ok {
		return ClassRejected
	}
	switch {
	case st == http.StatusUnauthorized, st == http.StatusForbidden:
		return ClassDenied
	case st == http.StatusRequestTimeout, st == http.StatusTooManyRequests, st >= 500:
		return ClassUnavailable
	}
	return ClassRejected
}

// Transport is an [http.RoundTripper] that limits the size of each response
// body. A body of more than Max bytes gives the error Err.
type Transport struct {
	Base http.RoundTripper
	Max  int64
	Err  error
}

// RoundTrip sends the request and wraps the response body.
func (t Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.Base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	if resp.ContentLength > t.Max {
		_ = resp.Body.Close()
		return nil, &TooLargeError{Err: t.Err, Status: resp.StatusCode}
	}
	resp.Body = &body{rc: resp.Body, left: t.Max, err: &TooLargeError{Err: t.Err, Status: resp.StatusCode}}
	return resp, nil
}

type body struct {
	rc   io.ReadCloser
	left int64
	err  error
}

func (b *body) Read(p []byte) (int, error) {
	if b.left < 0 {
		return 0, b.err
	}
	if int64(len(p)) > b.left+1 {
		p = p[:b.left+1]
	}
	n, err := b.rc.Read(p)
	b.left -= int64(n)
	if b.left < 0 {
		return 0, b.err
	}
	return n, err
}

func (b *body) Close() error { return b.rc.Close() }
