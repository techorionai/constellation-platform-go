package egress

import (
	"errors"
	"net/netip"
	"net/url"
	"strings"
)

// ErrInvalidURL means that a URL is not valid for egress.
var ErrInvalidURL = errors.New("egress: invalid url")

const maxURLLength = 2048

// CheckURL checks a URL early, for example when a user creates a webhook. The
// check at connect time is the real protection. CheckURL gives
// ErrInvalidURL for a bad URL and ErrAddressRefused for an IP literal or a
// local host name that the policy refuses.
func CheckURL(raw string, p Policy, allowHTTP bool) (*url.URL, error) {
	if len(raw) > maxURLLength || strings.Contains(raw, "#") {
		return nil, ErrInvalidURL
	}
	u, err := url.Parse(raw)
	if err != nil || !u.IsAbs() {
		return nil, ErrInvalidURL
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
	case "http":
		if !allowHTTP {
			return nil, ErrInvalidURL
		}
	default:
		return nil, ErrInvalidURL
	}
	if u.User != nil || u.Fragment != "" {
		return nil, ErrInvalidURL
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "" {
		return nil, ErrInvalidURL
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if err := p.Check(addr); err != nil {
			return nil, err
		}
		return u, nil
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		if !inAny(p.Allowed, netip.MustParseAddr("127.0.0.1")) {
			return nil, ErrAddressRefused
		}
	}
	return u, nil
}
