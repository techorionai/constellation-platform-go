package webhook_test

import (
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/techorionai/constellation-platform-go/egress"
	"github.com/techorionai/constellation-platform-go/webhook"
)

const (
	vecSecret = "whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw" //nolint:gosec // public test vector of the Standard Webhooks specification
	vecID     = "msg_p5jXN8AQM9LWM0D4loKWxJek"
	vecTS     = 1614265330
	vecBody   = `{"test": 2432232314}`
	vecSig    = "v1,g0hM9SsE+OTPJTGt/tmIKtSyZlE3uFJELVlNIOLJ1OE="
)

func mustSecret(t *testing.T, s string) webhook.Secret {
	t.Helper()
	sec, err := webhook.ParseSecret(s)
	if err != nil {
		t.Fatal(err)
	}
	return sec
}

// U1
func TestU1GenerateSecret(t *testing.T) {
	re := regexp.MustCompile(`^whsec_[A-Za-z0-9+/]{43}=$`)
	seen := map[string]bool{}
	for range 100 {
		s := webhook.GenerateSecret()
		if !re.MatchString(s) {
			t.Fatalf("bad format %q", s)
		}
		if seen[s] {
			t.Fatal("duplicate secret")
		}
		seen[s] = true
		if _, err := webhook.ParseSecret(s); err != nil {
			t.Fatal(err)
		}
	}
}

// U2
func TestU2ParseSecretInvalid(t *testing.T) {
	cases := []string{
		"MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw",
		"whsec_!!!notbase64!!!",
		"whsec_" + "QUJDREVGR0hJSktMTU5PUFFSU1RVVlc=",  // 23 bytes
		"whsec_" + strings.Repeat("QUJD", 22) + "QQ==", // 65 bytes
	}
	for _, in := range cases {
		_, err := webhook.ParseSecret(in)
		if !errors.Is(err, webhook.ErrInvalidSecret) {
			t.Errorf("%q: got %v", in, err)
			continue
		}
		if strings.Contains(err.Error(), in) {
			t.Errorf("error text has the input")
		}
	}
}

// U3
func TestU3SignVector(t *testing.T) {
	got, err := webhook.Sign(vecID, time.Unix(vecTS, 0), []byte(vecBody), mustSecret(t, vecSecret))
	if err != nil {
		t.Fatal(err)
	}
	if got != vecSig {
		t.Fatalf("got %q want %q", got, vecSig)
	}
}

// U4
func TestU4SignTwoSecrets(t *testing.T) {
	a, b := mustSecret(t, webhook.GenerateSecret()), mustSecret(t, webhook.GenerateSecret())
	got, err := webhook.Sign("id1", time.Unix(100, 0), []byte("x"), a, b)
	if err != nil {
		t.Fatal(err)
	}
	items := strings.Split(got, " ")
	if len(items) != 2 || !strings.HasPrefix(items[0], "v1,") || !strings.HasPrefix(items[1], "v1,") {
		t.Fatalf("got %q", got)
	}
	ga, _ := webhook.Sign("id1", time.Unix(100, 0), []byte("x"), a)
	if items[0] != ga {
		t.Fatal("order changed")
	}
}

func headers(id string, ts int64, sig string) http.Header {
	h := http.Header{}
	if id != "" {
		h.Set(webhook.HeaderID, id)
	}
	if ts != 0 {
		h.Set(webhook.HeaderTimestamp, strconv.FormatInt(ts, 10))
	}
	if sig != "" {
		h.Set(webhook.HeaderSignature, sig)
	}
	return h
}

// U5
func TestU5VerifyValid(t *testing.T) {
	oldS, newS := mustSecret(t, webhook.GenerateSecret()), mustSecret(t, webhook.GenerateSecret())
	now := time.Unix(vecTS, 0)
	body := []byte("body")
	sig, _ := webhook.Sign("m1", now, body, oldS)
	h := headers("m1", vecTS, sig)
	if err := webhook.Verify(h, body, now, webhook.DefaultTolerance, newS, oldS); err != nil {
		t.Fatal(err)
	}
	if err := webhook.Verify(h, body, now.Add(4*time.Minute), webhook.DefaultTolerance, oldS); err != nil {
		t.Fatal(err)
	}
	if err := webhook.Verify(h, body, now.Add(-4*time.Minute), webhook.DefaultTolerance, oldS); err != nil {
		t.Fatal(err)
	}
}

// U6
func TestU6VerifyHeaders(t *testing.T) {
	s := mustSecret(t, webhook.GenerateSecret())
	now := time.Unix(vecTS, 0)
	sig, _ := webhook.Sign("m1", now, nil, s)
	tests := []struct {
		name string
		h    http.Header
		now  time.Time
		want error
	}{
		{"6 min late", headers("m1", vecTS, sig), now.Add(6 * time.Minute), webhook.ErrTimestamp},
		{"6 min future", headers("m1", vecTS, sig), now.Add(-6 * time.Minute), webhook.ErrTimestamp},
		{"no id", headers("", vecTS, sig), now, webhook.ErrMissingHeader},
		{"no ts", headers("m1", 0, sig), now, webhook.ErrMissingHeader},
		{"no sig", headers("m1", vecTS, ""), now, webhook.ErrMissingHeader},
		{"empty sig", func() http.Header { h := headers("m1", vecTS, sig); h.Set(webhook.HeaderSignature, ""); return h }(), now, webhook.ErrMissingHeader},
		{"ts abc", func() http.Header { h := headers("m1", vecTS, sig); h.Set(webhook.HeaderTimestamp, "abc"); return h }(), now, webhook.ErrTimestamp},
		{"ts 1.5", func() http.Header { h := headers("m1", vecTS, sig); h.Set(webhook.HeaderTimestamp, "1.5"); return h }(), now, webhook.ErrTimestamp},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if err := webhook.Verify(tc.h, nil, tc.now, webhook.DefaultTolerance, s); !errors.Is(err, tc.want) {
				t.Fatalf("got %v want %v", err, tc.want)
			}
		})
	}
}

// U7
func TestU7VerifySignatureMismatch(t *testing.T) {
	s := mustSecret(t, webhook.GenerateSecret())
	now := time.Unix(vecTS, 0)
	sig, _ := webhook.Sign("m1", now, []byte("a"), s)
	if err := webhook.Verify(headers("m1", vecTS, sig), []byte("b"), now, 0, s); !errors.Is(err, webhook.ErrSignature) {
		t.Errorf("body: %v", err)
	}
	if err := webhook.Verify(headers("m2", vecTS, sig), []byte("a"), now, 0, s); !errors.Is(err, webhook.ErrSignature) {
		t.Errorf("id: %v", err)
	}
	v2 := "v2," + strings.TrimPrefix(sig, "v1,")
	if err := webhook.Verify(headers("m1", vecTS, v2), []byte("a"), now, 0, s); !errors.Is(err, webhook.ErrSignature) {
		t.Errorf("v2: %v", err)
	}
}

// U8
func TestU8Backoff(t *testing.T) {
	b := webhook.Backoff{Initial: 5 * time.Second, Max: time.Hour}
	for n := 1; n <= 20; n++ {
		base := 5 * time.Second << (n - 1)
		if base > time.Hour || base <= 0 {
			base = time.Hour
		}
		lo, hi := b.Next(n, func() float64 { return 0 }), b.Next(n, func() float64 { return 0.999 })
		if lo != base/2 {
			t.Errorf("attempt %d low %v", n, lo)
		}
		if hi < base/2 || hi > base {
			t.Errorf("attempt %d high %v", n, hi)
		}
	}
	for _, n := range []int{0, -1} {
		if got := b.Next(n, func() float64 { return 0 }); got != 2500*time.Millisecond {
			t.Errorf("attempt %d: %v", n, got)
		}
		if got := b.Next(n, func() float64 { return 0.999 }); got > 5*time.Second || got < 2500*time.Millisecond {
			t.Errorf("attempt %d: %v", n, got)
		}
	}
	for _, n := range []int{64, 1000} {
		for _, r := range []float64{0, 0.999} {
			got := b.Next(n, func() float64 { return r })
			if got < 30*time.Minute || got > time.Hour {
				t.Errorf("attempt %d: %v", n, got)
			}
		}
	}
}

// U9
func TestU9Classify(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	ra := func(v string) http.Header { h := http.Header{}; h.Set("Retry-After", v); return h }
	date := ra(now.Add(2 * time.Minute).UTC().Format(http.TimeFormat))
	timeout := &timeoutErr{}
	tests := []struct {
		name   string
		status int
		h      http.Header
		err    error
		want   webhook.Result
	}{
		{"200", 200, nil, nil, webhook.Result{Outcome: webhook.Success}},
		{"204", 204, nil, nil, webhook.Result{Outcome: webhook.Success}},
		{"301", 301, nil, nil, webhook.Result{Outcome: webhook.Retry, ErrorKind: "redirect"}},
		{"410", 410, nil, nil, webhook.Result{Outcome: webhook.Gone}},
		{"429 seconds", 429, ra("30"), nil, webhook.Result{Outcome: webhook.Retry, ErrorKind: "http_status", RetryAfter: 30 * time.Second}},
		{"429 date", 429, date, nil, webhook.Result{Outcome: webhook.Retry, ErrorKind: "http_status", RetryAfter: 2 * time.Minute}},
		{"429 none", 429, nil, nil, webhook.Result{Outcome: webhook.Retry, ErrorKind: "http_status"}},
		{"500", 500, nil, nil, webhook.Result{Outcome: webhook.Retry, ErrorKind: "http_status"}},
		{"503 none", 503, nil, nil, webhook.Result{Outcome: webhook.Retry, ErrorKind: "http_status"}},
		{"timeout", 0, nil, timeout, webhook.Result{Outcome: webhook.Retry, ErrorKind: "timeout"}},
		{"refused", 0, nil, egress.ErrAddressRefused, webhook.Result{Outcome: webhook.Retry, ErrorKind: "address_refused"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := webhook.Classify(tc.status, tc.h, tc.err, now); got != tc.want {
				t.Fatalf("got %+v want %+v", got, tc.want)
			}
		})
	}
}

type timeoutErr struct{}

func (*timeoutErr) Error() string   { return "timeout" }
func (*timeoutErr) Timeout() bool   { return true }
func (*timeoutErr) Temporary() bool { return true }

func TestSecretNeverPrinted(t *testing.T) {
	s := mustSecret(t, vecSecret)
	for _, out := range []string{s.String(), strings.TrimSpace(strings.Join([]string{}, ""))} {
		if strings.Contains(out, "MfKQ") {
			t.Fatal("secret shown")
		}
	}
}
