package email

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"github.com/techorionai/constellation-platform-go/auth"
	"github.com/techorionai/constellation-platform-go/internal/limithttp"
)

// Audience is the token audience of the email service.
const Audience = "email"

// Config is the configuration of the email client. Nest it in the config of
// the service with envPrefix:"EMAIL__".
type Config struct {
	// URL is the base URL of the email service, for example the internal URL
	// in Compose.
	URL string `env:"URL,required"`
	// Timeout is the time limit of one request. It includes the token request.
	Timeout time.Duration `env:"TIMEOUT" envDefault:"10s"`
	// AllowInsecureHTTP allows the scheme http for URL. Use it only for local
	// compose and tests. A service must not set it in production.
	AllowInsecureHTTP bool `env:"ALLOW_INSECURE_HTTP" envDefault:"false"`
}

// Limits of the response body. The default is 1 MiB. A template reader can set a
// larger value with [WithMaxResponseBytes].
const (
	defaultMaxResponseBytes = 1 << 20
	minMaxResponseBytes     = 1 << 10
	maxMaxResponseBytes     = 64 << 20
)

// ErrResponseTooLarge is the error of a response body above the limit.
var ErrResponseTooLarge = errors.New("clients/email: response body is too large")

// Option changes the behavior of [New].
type Option func(*options)

type options struct {
	base           http.RoundTripper
	tracerProvider trace.TracerProvider
	propagators    propagation.TextMapPropagator
	maxResponse    int64
}

// WithTransport sets the base round tripper. The default is
// [http.DefaultTransport]. The client wraps it with the bearer token and with
// otelhttp.
func WithTransport(rt http.RoundTripper) Option { return func(o *options) { o.base = rt } }

// WithTracerProvider sets the tracer provider of the client. The default is the
// global one.
func WithTracerProvider(tp trace.TracerProvider) Option {
	return func(o *options) { o.tracerProvider = tp }
}

// WithPropagators sets the propagator that adds the trace headers. The default
// is the global one.
func WithPropagators(p propagation.TextMapPropagator) Option {
	return func(o *options) { o.propagators = p }
}

// WithMaxResponseBytes sets the largest response body that the client reads. The
// default is 1 MiB. The range is 1 KiB to 64 MiB. A template has a text and an
// html of 1 MiB each. JSON escape characters can make the body of a template
// larger than 2 MiB, up to 12 MiB. So a template reader sets a larger value or
// a small pageSize.
func WithMaxResponseBytes(n int64) Option { return func(o *options) { o.maxResponse = n } }

// New makes a client of the email service. The client adds a bearer token for
// the audience [Audience] and the given scopes to each request. The caller gives
// the scopes, and at least one is necessary.
//
// The client does not follow redirects, because a redirect target must not get
// the token.
func New(cfg Config, ts auth.TokenSource, scopes []string, opts ...Option) (*ClientWithResponses, error) {
	if cfg.URL == "" {
		return nil, errors.New("clients/email: URL is required (EMAIL__URL)")
	}
	u, err := url.Parse(cfg.URL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, errors.New("clients/email: URL (EMAIL__URL) is not a valid http or https URL")
	}
	if u.Scheme == "http" && !cfg.AllowInsecureHTTP {
		return nil, errors.New("clients/email: URL (EMAIL__URL) must use https (set EMAIL__ALLOW_INSECURE_HTTP only for local use)")
	}
	if ts == nil {
		return nil, errors.New("clients/email: token source is required")
	}
	scopes = slices.DeleteFunc(slices.Clone(scopes), func(s string) bool { return s == "" })
	if len(scopes) == 0 {
		return nil, errors.New("clients/email: at least one scope is required")
	}
	if cfg.Timeout <= 0 {
		return nil, errors.New("clients/email: Timeout (EMAIL__TIMEOUT) must be more than 0")
	}
	o := options{maxResponse: defaultMaxResponseBytes}
	for _, opt := range opts {
		opt(&o)
	}
	if o.maxResponse < minMaxResponseBytes || o.maxResponse > maxMaxResponseBytes {
		return nil, fmt.Errorf("clients/email: WithMaxResponseBytes must be from %d to %d, got %d", minMaxResponseBytes, maxMaxResponseBytes, o.maxResponse)
	}
	otelOpts := []otelhttp.Option{}
	if o.tracerProvider != nil {
		otelOpts = append(otelOpts, otelhttp.WithTracerProvider(o.tracerProvider))
	}
	if o.propagators != nil {
		otelOpts = append(otelOpts, otelhttp.WithPropagators(o.propagators))
	}
	rt := limithttp.Transport{Base: otelhttp.NewTransport(auth.BearerTransport(o.base, ts, Audience, scopes...), otelOpts...), Max: o.maxResponse, Err: ErrResponseTooLarge}
	httpClient := &http.Client{
		Transport: rt,
		Timeout:   cfg.Timeout,
		// The token must not go to a redirect target.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	c, err := NewClientWithResponses(cfg.URL, WithHTTPClient(httpClient))
	if err != nil {
		return nil, fmt.Errorf("clients/email: %w", err)
	}
	return c, nil
}
