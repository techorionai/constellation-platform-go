package limithttp_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/techorionai/constellation-platform-go/internal/limithttp"
)

var errBig = errors.New("too big")

type rt func(*http.Request) (*http.Response, error)

func (f rt) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func do(t *testing.T, n int, length int64) error {
	t.Helper()
	tr := limithttp.Transport{Max: 10, Err: errBig, Base: rt(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, ContentLength: length, Body: io.NopCloser(strings.NewReader(strings.Repeat("x", n)))}, nil
	})}
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://example.test/", nil)
	resp, err := tr.RoundTrip(req)
	if err != nil {
		return err
	}
	_, err = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	return err
}

func TestLimit(t *testing.T) {
	if err := do(t, 10, 10); err != nil {
		t.Errorf("at the limit: %v", err)
	}
	if err := do(t, 11, -1); !errors.Is(err, errBig) {
		t.Errorf("unknown length, over the limit: %v", err)
	}
	if err := do(t, 11, 11); !errors.Is(err, errBig) {
		t.Errorf("known length, over the limit: %v", err)
	}
}

// U1: Classify maps a too-large response by status.
func TestU1Classify(t *testing.T) {
	cases := []struct {
		status int
		want   limithttp.Class
	}{
		{101, limithttp.ClassRejected}, {200, limithttp.ClassRejected}, {204, limithttp.ClassRejected},
		{301, limithttp.ClassRejected}, {302, limithttp.ClassRejected}, {400, limithttp.ClassRejected},
		{401, limithttp.ClassDenied}, {403, limithttp.ClassDenied}, {404, limithttp.ClassRejected},
		{408, limithttp.ClassUnavailable}, {413, limithttp.ClassRejected}, {422, limithttp.ClassRejected},
		{429, limithttp.ClassUnavailable}, {500, limithttp.ClassUnavailable}, {502, limithttp.ClassUnavailable},
		{503, limithttp.ClassUnavailable}, {504, limithttp.ClassUnavailable},
	}
	for _, c := range cases {
		err := fmt.Errorf("wrap: %w", &limithttp.TooLargeError{Err: errBig, Status: c.status})
		if got := limithttp.Classify(err); got != c.want {
			t.Errorf("status %d: class %d, want %d", c.status, got, c.want)
		}
	}
	if got := limithttp.Classify(errBig); got != limithttp.ClassRejected {
		t.Errorf("no status: class %d", got)
	}
}

// U2: Classify gives ClassRejected for nil and for another error.
func TestU2ClassifyOther(t *testing.T) {
	if limithttp.Classify(nil) != limithttp.ClassRejected || limithttp.Classify(io.EOF) != limithttp.ClassRejected {
		t.Error("nil and other errors must give ClassRejected")
	}
}
