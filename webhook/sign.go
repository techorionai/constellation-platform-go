package webhook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Header names of a signed webhook request.
const (
	HeaderID        = "webhook-id"
	HeaderTimestamp = "webhook-timestamp"
	HeaderSignature = "webhook-signature"
)

// DefaultTolerance is the default time window of Verify.
const DefaultTolerance = 5 * time.Minute

const sigVersion = "v1"

var (
	// ErrMissingHeader means that a webhook header is missing or empty.
	ErrMissingHeader = errors.New("webhook: missing header")
	// ErrTimestamp means that the timestamp is not valid or is out of the window.
	ErrTimestamp = errors.New("webhook: invalid timestamp")
	// ErrSignature means that no signature matches.
	ErrSignature = errors.New("webhook: signature mismatch")
	// ErrInvalidID means that a message ID has a wrong format.
	ErrInvalidID = errors.New("webhook: invalid message id")
	// ErrNoSecret means that Sign got no secret.
	ErrNoSecret = errors.New("webhook: no secret")
)

var idPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

func mac(s Secret, id string, ts int64, body []byte) []byte {
	m := hmac.New(sha256.New, s.bytes())
	m.Write([]byte(id))
	m.Write([]byte{'.'})
	m.Write([]byte(strconv.FormatInt(ts, 10)))
	m.Write([]byte{'.'})
	m.Write(body)
	return m.Sum(nil)
}

// Sign returns the value of the `webhook-signature` header: one `v1,<base64>`
// item for each secret, separated by one space.
func Sign(id string, ts time.Time, body []byte, secrets ...Secret) (string, error) {
	if !idPattern.MatchString(id) {
		return "", ErrInvalidID
	}
	if len(secrets) == 0 {
		return "", ErrNoSecret
	}
	items := make([]string, 0, len(secrets))
	for _, s := range secrets {
		if len(s.bytes()) == 0 {
			return "", ErrInvalidSecret
		}
		items = append(items, sigVersion+","+base64.StdEncoding.EncodeToString(mac(s, id, ts.Unix(), body)))
	}
	return strings.Join(items, " "), nil
}

// Verify checks the headers of a webhook request. The timestamp must be in the
// window now plus or minus tolerance. A zero tolerance gives DefaultTolerance.
func Verify(h http.Header, body []byte, now time.Time, tolerance time.Duration, secrets ...Secret) error {
	id := h.Get(HeaderID)
	tsText := h.Get(HeaderTimestamp)
	sigText := h.Get(HeaderSignature)
	if id == "" || tsText == "" || strings.TrimSpace(sigText) == "" {
		return ErrMissingHeader
	}
	ts, err := strconv.ParseInt(tsText, 10, 64)
	if err != nil {
		return ErrTimestamp
	}
	if tolerance <= 0 {
		tolerance = DefaultTolerance
	}
	diff := now.Sub(time.Unix(ts, 0))
	if diff < -tolerance || diff > tolerance {
		return ErrTimestamp
	}
	var expected [][]byte
	for _, s := range secrets {
		if len(s.bytes()) == 0 {
			continue
		}
		expected = append(expected, mac(s, id, ts, body))
	}
	matched := false
	for _, item := range strings.Fields(sigText) {
		ver, val, ok := strings.Cut(item, ",")
		if !ok || ver != sigVersion {
			continue
		}
		got, err := base64.StdEncoding.DecodeString(val)
		if err != nil {
			continue
		}
		for _, e := range expected {
			if hmac.Equal(got, e) {
				matched = true
			}
		}
	}
	if !matched {
		return ErrSignature
	}
	return nil
}
