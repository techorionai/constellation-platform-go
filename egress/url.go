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
	host := strings.TrimRight(strings.ToLower(u.Hostname()), ".")
	// A host is an ASCII DNS name or a canonical IP literal. A host with other
	// characters, for example the IDNA dot U+3002, gets changed to ASCII at
	// connect time, so refuse it here.
	for i := 0; i < len(host); i++ {
		if host[i] >= 0x80 {
			return nil, ErrInvalidURL
		}
	}
	if host == "" {
		return nil, ErrInvalidURL
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if err := p.Check(addr); err != nil {
			return nil, err
		}
		return u, nil
	}
	if numericHost(host) {
		// A form such as 2130706433, 0x7f000001, or 127.1. Some resolvers read it
		// as an IPv4 address, so refuse it.
		return nil, ErrInvalidURL
	}
	if isLocalName(host) {
		if p.Check(loopback4) != nil && p.Check(loopback6) != nil {
			return nil, ErrAddressRefused
		}
	}
	return u, nil
}

var (
	loopback4 = netip.MustParseAddr("127.0.0.1")
	loopback6 = netip.MustParseAddr("::1")
)

func isLocalName(host string) bool {
	return host == "localhost" || strings.HasSuffix(host, ".localhost") ||
		host == "ip6-localhost" || host == "ip6-loopback"
}

// numericHost reports whether the last label of the host is a number, as the
// WHATWG URL rules for an IPv4 host say. A host with a numeric last label is
// an IPv4 form, not a name.
func numericHost(host string) bool {
	last := host
	if i := strings.LastIndexByte(host, '.'); i >= 0 {
		last = host[i+1:]
	}
	if last == "" {
		return false
	}
	if rest, ok := strings.CutPrefix(last, "0x"); ok {
		for _, c := range rest {
			if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
				return false
			}
		}
		return true
	}
	for _, c := range last {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}
