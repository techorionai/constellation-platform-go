package egress

import (
	"context"
	"net/http"
	"net/netip"
)

// Inner returns the wrapped http.Client for tests.
func (c *Client) Inner() *http.Client { return c.hc }

// LookupFunc is the type of a test lookup function.
type LookupFunc = func(ctx context.Context, network, host string) ([]netip.Addr, error)

// NewClientWithLookup makes a client that uses the lookup function.
func NewClientWithLookup(p Policy, o Options, l LookupFunc) *Client { return newClient(p, o, l) }

// IsUnspecified exposes isUnspecified for tests.
func IsUnspecified(a netip.Addr) bool { return isUnspecified(a) }
