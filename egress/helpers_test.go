package egress_test

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/techorionai/constellation-platform-go/egress"
)

func newServer(t *testing.T, h http.HandlerFunc) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return s
}

func portOf(t *testing.T, raw string) string {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	_, port, err := net.SplitHostPort(u.Host)
	if err != nil {
		t.Fatal(err)
	}
	return port
}

func bytesReader(b []byte) io.Reader { return bytes.NewReader(b) }

// request sends a request with a background context. The caller closes the body.
func request(c *egress.Client, method, target string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(context.Background(), method, target, nil)
	if err != nil {
		return nil, err
	}
	return c.Do(req)
}
