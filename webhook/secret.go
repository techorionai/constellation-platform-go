// Package webhook signs and verifies outgoing webhooks with the Standard
// Webhooks scheme. It also has the retry backoff and the result classification.
package webhook

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"log/slog"
	"strings"
)

// SecretPrefix is the prefix of a webhook secret.
const SecretPrefix = "whsec_"

const (
	minKeyBytes = 24
	maxKeyBytes = 64
	genKeyBytes = 32
)

// ErrInvalidSecret means that a secret has a wrong format. The error text
// never has the secret.
var ErrInvalidSecret = errors.New("webhook: invalid secret")

// Secret is the key of a webhook. Its String method does not show the key.
type Secret struct {
	key *keyBytes
}

// keyBytes holds the key behind a pointer. When a Secret is an unexported
// field of another struct, fmt cannot call String on it, and it prints only
// the address of the pointer, not the key bytes.
type keyBytes struct{ b []byte }

// String returns a fixed text. It never shows the key.
func (Secret) String() string { return "webhook.Secret(redacted)" }

// GoString returns a fixed text. It never shows the key.
func (Secret) GoString() string { return "webhook.Secret(redacted)" }

// LogValue hides the key in structured logs.
func (Secret) LogValue() slog.Value { return slog.StringValue("redacted") }

func (s Secret) bytes() []byte {
	if s.key == nil {
		return nil
	}
	return s.key.b
}

// GenerateSecret returns a new secret in the text form `whsec_<base64>`.
// The key has 32 random bytes.
func GenerateSecret() string {
	b := make([]byte, genKeyBytes)
	if _, err := rand.Read(b); err != nil {
		panic("webhook: no random data: " + err.Error())
	}
	return SecretPrefix + base64.StdEncoding.EncodeToString(b)
}

// ParseSecret reads a secret in the text form `whsec_<base64>`. The key must
// have 24 to 64 bytes.
func ParseSecret(s string) (Secret, error) {
	rest, ok := strings.CutPrefix(s, SecretPrefix)
	if !ok {
		return Secret{}, ErrInvalidSecret
	}
	key, err := base64.StdEncoding.DecodeString(rest)
	if err != nil || len(key) < minKeyBytes || len(key) > maxKeyBytes {
		return Secret{}, ErrInvalidSecret
	}
	return Secret{key: &keyBytes{b: key}}, nil
}
