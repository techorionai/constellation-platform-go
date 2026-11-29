package egress

import "net/http"

// Inner returns the wrapped http.Client for tests.
func (c *Client) Inner() *http.Client { return c.hc }
