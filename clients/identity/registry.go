package identity

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/techorionai/constellation-platform-go/auth"
	"github.com/techorionai/constellation-platform-go/internal/limithttp"
	"github.com/techorionai/constellation-platform-go/internal/retryafter"
	"github.com/techorionai/constellation-platform-go/manifest"
)

var _ manifest.Registry = (*ManifestRegistry)(nil)

// ManifestRegistry is the adapter of [manifest.Registry]. It publishes a
// manifest with the identity API.
type ManifestRegistry struct {
	client *ClientWithResponses
}

// NewManifestRegistry makes a registry from a client. The client needs the
// scope identity:manifest:publish.
func NewManifestRegistry(c *ClientWithResponses) *ManifestRegistry {
	return &ManifestRegistry{client: c}
}

// Publish sends the manifest. It maps the result to the errors of the
// [manifest] package:
//
//	200                                    nil
//	422                                    *manifest.InvalidError
//	401, 403                               manifest.ErrDenied
//	408, 429, 5xx, network error,
//	token unavailable                      manifest.ErrUnavailable
//	429, 503 with Retry-After,
//	token unavailable with a wait time     *manifest.UnavailableError (see manifest.RetryAfter)
//	other 4xx                              manifest.ErrRejected
//	response above the size limit,
//	2xx or other 4xx status                manifest.ErrRejected (also matches ErrResponseTooLarge). Do not retry.
//	response above the size limit,
//	408, 429, or 5xx status                manifest.ErrUnavailable (also matches ErrResponseTooLarge)
//	response above the size limit,
//	401 or 403 status                      manifest.ErrDenied (also matches ErrResponseTooLarge)
//	invalid_client, invalid_scope,
//	unauthorized_client from the token
//	endpoint                               manifest.ErrDenied
//	other                                  manifest.ErrUnavailable
func (r *ManifestRegistry) Publish(ctx context.Context, m manifest.PermissionManifest) error {
	body := PermissionManifest{
		App:          m.App,
		Permissions:  make([]PermissionDefinition, 0, len(m.Permissions)),
		DefaultRoles: make([]RoleDefinition, 0, len(m.DefaultRoles)),
	}
	for _, p := range m.Permissions {
		body.Permissions = append(body.Permissions, PermissionDefinition{Key: p.Key, Description: p.Description})
	}
	for _, d := range m.DefaultRoles {
		body.DefaultRoles = append(body.DefaultRoles, RoleDefinition{
			Key: d.Key, Name: d.Name, Description: d.Description,
			Permissions: append([]string{}, d.Permissions...),
		})
	}
	resp, err := r.client.PermissionManifestsPublishWithResponse(ctx, m.App, body)
	if err != nil {
		return mapRequestError(err)
	}
	status := resp.StatusCode()
	if ra, ok := retryAfter(resp.HTTPResponse); ok {
		return &manifest.UnavailableError{Cause: fmt.Errorf("status %d", status), RetryAfter: ra}
	}
	switch status {
	case http.StatusOK:
		return nil
	case http.StatusUnprocessableEntity:
		return invalidError(resp.ApplicationproblemJSON422)
	case http.StatusUnauthorized, http.StatusForbidden:
		return fmt.Errorf("%w: status %d", manifest.ErrDenied, status)
	case http.StatusRequestTimeout, http.StatusTooManyRequests:
		return fmt.Errorf("%w: status %d", manifest.ErrUnavailable, status)
	default:
		if status >= 400 && status < 500 {
			return fmt.Errorf("%w: status %d", manifest.ErrRejected, status)
		}
		return fmt.Errorf("%w: status %d", manifest.ErrUnavailable, status)
	}
}

// retryAfter returns the wait time of a 429, or of a 503 with a valid Retry-After.
func retryAfter(resp *http.Response) (time.Duration, bool) {
	if resp == nil {
		return 0, false
	}
	d, ok := retryafter.FromStatus(resp.StatusCode, resp.Header, time.Now())
	return d, ok && d > 0
}

func invalidError(p *UnprocessableContent) error {
	e := &manifest.InvalidError{}
	if p != nil {
		e.Code = p.Code
		if p.Errors != nil {
			for _, fe := range *p.Errors {
				e.Problems = append(e.Problems, manifest.Problem{Code: fe.Code, Field: fe.Field, Message: fe.Message})
			}
		}
	}
	return e
}

func mapRequestError(err error) error {
	// A response above the limit with a 2xx or a fixed 4xx status is permanent for
	// the configuration. A retry gets the same body. Another status falls to the
	// retryable error below.
	if errors.Is(err, ErrResponseTooLarge) {
		if st, ok := limithttp.Status(err); ok && (st == http.StatusUnauthorized || st == http.StatusForbidden) {
			return fmt.Errorf("%w: %w", manifest.ErrDenied, err)
		}
		if tooLargeRejected(err) {
			return fmt.Errorf("%w: %w", manifest.ErrRejected, err)
		}
	}
	var oe *auth.OAuthError
	if errors.As(err, &oe) {
		switch oe.Code {
		case "invalid_client", "invalid_scope", "unauthorized_client":
			return fmt.Errorf("%w: token endpoint returned %s", manifest.ErrDenied, oe.Code)
		}
		return fmt.Errorf("%w: token endpoint returned %s", manifest.ErrUnavailable, oe.Code)
	}
	// This covers auth.ErrTokenUnavailable, auth.ErrBadTokenResponse, a network
	// error, and a time out. The wait time of the token endpoint goes on.
	ra, _ := auth.RetryAfter(err)
	return &manifest.UnavailableError{Cause: err, RetryAfter: ra}
}

// tooLargeRejected tells if a response above the size limit is permanent. Only
// a status that a retry cannot change is permanent. A 5xx, 408, or 429 response
// can have a large body, for example a proxy error page, and a retry can work.
func tooLargeRejected(err error) bool {
	st, ok := limithttp.Status(err)
	if !ok {
		return true
	}
	return st < 500 && st != http.StatusRequestTimeout && st != http.StatusTooManyRequests && st != http.StatusUnauthorized && st != http.StatusForbidden
}
