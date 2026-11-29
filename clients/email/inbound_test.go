package email_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/techorionai/constellation-platform-go/clients/email"
)

const inboundID = "22222222-2222-4222-8222-222222222222"

func inboundJSON(from, virus, extra string) string {
	return `{"id":"` + inboundID + `","receivedAt":"2026-01-01T00:00:00Z","recipients":["b@example.com"],"sizeBytes":10,` +
		`"from":` + from + `,"autoSubmitted":false,"textTruncated":false,"htmlTruncated":false,"attachments":[` +
		`{"index":0,"contentType":"application/x-test","filename":"a.bin","inline":false,"sizeBytes":3}],` +
		`"verdicts":{"spf":"pass","dkim":"pass","dmarc":"pass","spam":"pass","virus":"` + virus + `"}` + extra + `}`
}

func jsonServer(t *testing.T, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func getInbound(t *testing.T, body string, opts ...email.Option) *email.InboundMessage {
	t.Helper()
	resp, err := newClient(t, jsonServer(t, body).URL, okTokens(), opts...).InboundMessagesGetWithResponse(context.Background(), email.ResourceId{})
	if err != nil {
		t.Fatal(err)
	}
	if resp.JSON200 == nil {
		t.Fatalf("status %d, body %.200s", resp.StatusCode(), resp.Body)
	}
	return resp.JSON200
}

// U2b: the 4 inbound operations are present and the provider operation is not.
func TestU2bInboundOperations(t *testing.T) {
	_ = (*email.ClientWithResponses).InboundMessagesListWithResponse
	_ = (*email.ClientWithResponses).InboundMessagesGetWithResponse
	_ = (*email.ClientWithResponses).InboundMessagesGetRawWithResponse
	_ = (*email.ClientWithResponses).InboundMessagesGetAttachmentWithResponse
	gen, err := os.ReadFile("email.gen.go")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(gen), "ProviderNotificationsReceive") {
		t.Error("the client has ProviderNotificationsReceive")
	}
}

// U6b: from is a list.
func TestU6bFromIsList(t *testing.T) {
	_ = []email.InboundAddress(email.InboundMessage{}.From)
	for _, tc := range []struct {
		name, from string
		n          int
	}{
		{"empty", `[]`, 0},
		{"one", `[{"address":"a@example.com","name":"A"}]`, 1},
		{"two", `[{"address":"a@example.com"},{"address":"c@example.com","name":"C"}]`, 2},
	} {
		m := getInbound(t, inboundJSON(tc.from, "pass", ""))
		if len(m.From) != tc.n {
			t.Errorf("%s: %d items", tc.name, len(m.From))
		}
		switch tc.name {
		case "one":
			if m.From[0].Name == nil || *m.From[0].Name != "A" {
				t.Error("Name of the first item must be A")
			}
		case "two":
			if m.From[0].Name != nil {
				t.Error("Name of the first item must be nil")
			}
			if m.From[1].Name == nil || *m.From[1].Name != "C" {
				t.Error("Name of the second item must be C")
			}
		}
	}
}

// U7b: list parameters and attachment path.
func TestU7bListAndAttachment(t *testing.T) {
	var paths, queries []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		queries = append(queries, r.URL.RawQuery)
		if strings.Contains(r.URL.Path, "/attachments/") {
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write([]byte{0, 1, 2, 3})
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[{"id":"` + inboundID + `","receivedAt":"2026-01-01T00:00:00Z","sizeBytes":1,"recipientCount":1,"attachmentCount":0,"autoSubmitted":false,"isReply":false,"verdicts":{"spf":"pass","dkim":"pass","dmarc":"pass","spam":"pass","virus":"none"}}],"nextPageToken":"n1"}`))
	}))
	t.Cleanup(srv.Close)
	c := newClient(t, srv.URL, okTokens())
	from := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	size, tok := int32(5), "abc"
	resp, err := c.InboundMessagesListWithResponse(context.Background(), &email.InboundMessagesListParams{ReceivedFrom: &from, ReceivedTo: &to, PageSize: &size, PageToken: &tok})
	if err != nil {
		t.Fatal(err)
	}
	if resp.JSON200 == nil || len(resp.JSON200.Items) != 1 || resp.JSON200.NextPageToken == nil || *resp.JSON200.NextPageToken != "n1" {
		t.Fatalf("list = %s", resp.Body)
	}
	for _, want := range []string{"receivedFrom=2026-01-01T00%3A00%3A00Z", "receivedTo=2026-01-02T00%3A00%3A00Z", "pageSize=5", "pageToken=abc"} {
		if !strings.Contains(queries[0], want) {
			t.Errorf("query %q has no %q", queries[0], want)
		}
	}
	for _, idx := range []int32{0, 199} {
		r, err := c.InboundMessagesGetAttachmentWithResponse(context.Background(), email.ResourceId{}, idx)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(r.Body, []byte{0, 1, 2, 3}) {
			t.Errorf("index %d: body %v", idx, r.Body)
		}
	}
	if len(paths) != 3 || !strings.HasSuffix(paths[1], "/attachments/0") || !strings.HasSuffix(paths[2], "/attachments/199") {
		t.Errorf("paths = %v", paths)
	}
}

// U8b: the 404 codes of the inbound operations.
func TestU8bInbound404(t *testing.T) {
	for _, code := range []string{"inbound_message_not_found", "attachment_not_found"} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"type":"about:blank","title":"t","status":404,"code":"` + code + `"}`))
		}))
		t.Cleanup(srv.Close)
		c := newClient(t, srv.URL, okTokens())
		ctx := context.Background()
		get, e1 := c.InboundMessagesGetWithResponse(ctx, email.ResourceId{})
		raw, e2 := c.InboundMessagesGetRawWithResponse(ctx, email.ResourceId{})
		att, e3 := c.InboundMessagesGetAttachmentWithResponse(ctx, email.ResourceId{}, 1)
		for _, err := range []error{e1, e2, e3} {
			if err != nil {
				t.Fatal(err)
			}
		}
		for name, got := range map[string]error{
			"get": email.ResponseError(get.HTTPResponse, get.Body),
			"raw": email.ResponseError(raw.HTTPResponse, raw.Body),
			"att": email.ResponseError(att.HTTPResponse, att.Body),
		} {
			var ee *email.Error
			if !errors.Is(got, email.ErrNotFound) || !errors.As(got, &ee) || ee.Code != code {
				t.Errorf("%s %s: err = %v", name, code, got)
			}
		}
	}
}

// U10b: provider terms in the docs of the email client.
func TestU10bDocsNoProviderNames(t *testing.T) {
	b, err := os.ReadFile("../../docs/usage.md")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	start := strings.Index(s, "\n## clients/email")
	end := -1
	if start >= 0 {
		if i := strings.Index(s[start+1:], "\n## "); i >= 0 {
			end = start + 1 + i
		} else {
			end = len(s)
		}
	}
	if start < 0 || end < start {
		t.Fatalf("section not found: %d %d", start, end)
	}
	re := regexp.MustCompile(`(?i)\b(ses|sns|s3|smtp|aws|amazon|x-amz)\b|ProviderNotification|ProviderKey`)
	if m := re.FindString(s[start:end]); m != "" {
		t.Errorf("the email client docs have the provider term %q", m)
	}
	// R2: the docs give the relay header rule.
	for _, want := range []string{"X-Content-Type-Options: nosniff", "Content-Disposition: attachment"} {
		if !strings.Contains(s[start:end], want) {
			t.Errorf("the email client docs miss %q", want)
		}
	}
}

// U11b: big text, declared content type, and the 5 verdict values.
func TestU11bValuesDecode(t *testing.T) {
	big := strings.Repeat("a", 2097152)
	m := getInbound(t, inboundJSON(`[]`, "pass", `,"text":"`+big+`","html":"`+big+`"`), email.WithMaxResponseBytes(64<<20))
	if m.Text == nil || len(*m.Text) != 2097152 || m.Html == nil || len(*m.Html) != 2097152 {
		t.Error("text or html has the wrong size")
	}
	if m.Attachments[0].ContentType != "application/x-test" {
		t.Errorf("contentType = %q", m.Attachments[0].ContentType)
	}
	for _, v := range []email.InboundVerdict{email.Pass, email.Fail, email.Gray, email.None, email.Unavailable} {
		got := getInbound(t, inboundJSON(`[]`, string(v), ""))
		if got.Verdicts.Virus != v || !v.Valid() {
			t.Errorf("verdict %q decoded as %q", v, got.Verdicts.Virus)
		}
	}
}

// U12b: content types of the non-JSON responses.
func TestU12bRawAndAttachment(t *testing.T) {
	payload := []byte("From: a@example.com\r\n\r\nbody\x00\xff")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/raw") {
			w.Header().Set("Content-Type", "message/rfc822")
		} else {
			w.Header().Set("Content-Type", "application/octet-stream")
		}
		_, _ = w.Write(payload)
	}))
	t.Cleanup(srv.Close)
	c := newClient(t, srv.URL, okTokens())
	raw, err := c.InboundMessagesGetRawWithResponse(context.Background(), email.ResourceId{})
	if err != nil {
		t.Fatal(err)
	}
	if raw.HTTPResponse.Header.Get("Content-Type") != "message/rfc822" || !bytes.Equal(raw.Body, payload) {
		t.Errorf("raw: %q", raw.HTTPResponse.Header.Get("Content-Type"))
	}
	att, err := c.InboundMessagesGetAttachmentWithResponse(context.Background(), email.ResourceId{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if att.HTTPResponse.Header.Get("Content-Type") != "application/octet-stream" || !bytes.Equal(att.Body, payload) {
		t.Errorf("attachment: %q", att.HTTPResponse.Header.Get("Content-Type"))
	}
}
