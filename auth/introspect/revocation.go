package introspect

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	valkeygo "github.com/valkey-io/valkey-go"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/techorionai/constellation-platform-go/streams"
)

const (
	revocationEnvPrefix = "AUTH__INTROSPECT__REVOCATION__"

	// identityApp is the app of the identity service. It writes the stream that
	// the listener reads.
	identityApp = "identity"

	// revokedEventType and revokedEventSource are the type and the source of the
	// event that the identity service writes when it revokes an API token.
	revokedEventType   = "identity.api_token.revoked"
	revokedEventSource = "/identity"

	// eventField is the field of a stream entry that holds the CloudEvent.
	eventField = "event"

	// revocationPageSize is the number of entries of one XRANGE call.
	revocationPageSize = 500

	minPollInterval = 200 * time.Millisecond
	maxPollInterval = 10 * time.Second
	// maxBackoff is the longest wait time after a failed poll.
	maxBackoff = 10 * time.Second
	// firstID is the last ID of a stream that does not exist.
	firstID = "0-0"
)

// Outcomes of the revocation listener, the values of the attribute "outcome".
const (
	revForgotten = "forgotten"
	revNotCached = "not_cached"
	revIgnored   = "ignored"
	revBadEntry  = "bad_entry"
	revPollError = "poll_error"
)

// RevocationConfig is the configuration of the [RevocationListener]. Nest it in
// the config of the service with envPrefix:"AUTH__INTROSPECT__REVOCATION__". A
// RevocationConfig that the code builds must set PollInterval, because the zero
// value is not in the range.
type RevocationConfig struct {
	// PollInterval is the time between two reads of the stream of the identity
	// service. The range is 200ms to 10s. A revoke event removes the cached
	// result in this time, plus the time of the read.
	PollInterval time.Duration `env:"POLL_INTERVAL" envDefault:"1s"`
}

// Validate checks the range of the fields. The error names the variable.
func (c RevocationConfig) Validate() error {
	if c.PollInterval < minPollInterval || c.PollInterval > maxPollInterval {
		return fmt.Errorf("auth/introspect: PollInterval (%sPOLL_INTERVAL) must be from 200ms to 10s", revocationEnvPrefix)
	}
	return nil
}

// RevocationOption changes the behavior of [NewRevocationListener].
type RevocationOption func(*RevocationListener)

// WithRevocationLogger sets the logger. The default is slog.Default().
func WithRevocationLogger(l *slog.Logger) RevocationOption {
	return func(r *RevocationListener) { r.logger = l }
}

// WithRevocationMeterProvider sets the meter provider. The default is the meter
// provider of the verifier.
func WithRevocationMeterProvider(mp metric.MeterProvider) RevocationOption {
	return func(r *RevocationListener) { r.meterProvider = mp }
}

// WithRevocationTracerProvider sets the tracer provider. The default is the
// tracer provider of the verifier.
func WithRevocationTracerProvider(tp trace.TracerProvider) RevocationOption {
	return func(r *RevocationListener) { r.tracerProvider = tp }
}

// streamEntry is one entry of the stream.
type streamEntry struct {
	ID     string
	Fields map[string]string
}

// streamReader reads the stream of the identity service.
type streamReader interface {
	// lastID returns the ID of the last entry that the stream ever had. It
	// returns "0-0" when the stream does not exist.
	lastID(ctx context.Context) (string, error)
	// after returns at most count entries after the ID.
	after(ctx context.Context, id string, count int) ([]streamEntry, error)
	// first returns the ID of the first entry, or "" if the stream is empty.
	first(ctx context.Context) (string, error)
}

// RevocationListener removes the cached result of an API token from a
// [Verifier] when the identity service writes the event
// identity.api_token.revoked. It reads the stream events.stream:identity with
// XRANGE and keeps its position in memory. It uses no consumer group, so each
// replica of a service gets each event. The identity service stays the source
// of truth. If the listener does not run, a revoked token works for CacheTTL at
// most.
type RevocationListener struct {
	v      *Verifier
	reader streamReader
	cfg    RevocationConfig

	logger         *slog.Logger
	meterProvider  metric.MeterProvider
	tracerProvider trace.TracerProvider
	tracer         trace.Tracer
	revocations    metric.Int64Counter

	// sleep waits for d or until ctx ends. A test replaces it.
	sleep func(ctx context.Context, d time.Duration) error
	clock func() time.Time

	logMu   sync.Mutex
	lastLog map[string]time.Time
}

// NewRevocationListener makes a listener for the verifier. The client needs the
// commands XRANGE and XINFO STREAM on events.stream:identity. The ACL of a
// service user has them with ReadStreams("identity") (see [github.com/techorionai/constellation-platform-go/streams/valkey.ACLSelectors]).
// It returns an error for a bad config or a nil argument.
func NewRevocationListener(v *Verifier, c valkeygo.Client, cfg RevocationConfig, opts ...RevocationOption) (*RevocationListener, error) {
	if v == nil {
		return nil, errors.New("auth/introspect: the verifier is required")
	}
	if c == nil {
		return nil, errors.New("auth/introspect: the Valkey client is required")
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return newRevocationListener(v, &valkeyReader{c: c, key: streams.StreamKey(identityApp)}, cfg, opts...), nil
}

func newRevocationListener(v *Verifier, r streamReader, cfg RevocationConfig, opts ...RevocationOption) *RevocationListener {
	l := &RevocationListener{
		v: v, reader: r, cfg: cfg,
		logger:         slog.Default(),
		meterProvider:  v.meterProvider,
		tracerProvider: v.tracerProvider,
		sleep:          sleepContext,
		clock:          v.clock,
	}
	for _, opt := range opts {
		opt(l)
	}
	l.tracer = l.tracerProvider.Tracer(scopeName)
	l.revocations, _ = l.meterProvider.Meter(scopeName).Int64Counter("constellation.introspect.revocations",
		metric.WithUnit("{event}"),
		metric.WithDescription("Number of revocation events that the listener handled, by outcome."))
	return l
}

func sleepContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Run reads the stream until ctx ends. It returns ctx.Err(). A Valkey error does
// not stop it: Run waits with exponential backoff and tries again. Start Run
// before the HTTP server, so that a token that the verifier caches is not
// older than the position of the listener.
func (l *RevocationListener) Run(ctx context.Context) error {
	wait := l.cfg.PollInterval
	fail := func(err error) error {
		l.count(ctx, revPollError)
		l.warnLimited("poll", "auth/introspect: cannot read the identity stream, the listener tries again", err)
		if serr := l.sleep(ctx, wait); serr != nil {
			return serr
		}
		wait = min(wait*2, maxBackoff)
		return nil
	}

	var last string
	for last == "" {
		id, err := l.reader.lastID(ctx)
		if err != nil {
			if cerr := fail(err); cerr != nil {
				return cerr
			}
			continue
		}
		last = id
	}
	wait = l.cfg.PollInterval

	for ctx.Err() == nil {
		entries, err := l.reader.after(ctx, last, revocationPageSize)
		if err != nil {
			if cerr := fail(err); cerr != nil {
				return cerr
			}
			continue
		}
		wait = l.cfg.PollInterval
		if len(entries) > 0 {
			l.handle(ctx, last, entries)
			last = entries[len(entries)-1].ID
		}
		if len(entries) >= revocationPageSize {
			continue
		}
		if err := l.sleep(ctx, l.cfg.PollInterval); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// handle processes the entries of one poll.
func (l *RevocationListener) handle(ctx context.Context, last string, entries []streamEntry) {
	ctx, span := l.tracer.Start(ctx, "auth.introspect.revocation.poll",
		trace.WithAttributes(attribute.Int("entries", len(entries))))
	defer span.End()
	// Valkey can trim the stream. If the first entry of the stream is newer than
	// the last ID that the listener read, the entries between them can be lost.
	// The check makes one extra call, so it runs one time each minute at most.
	if last != firstID && l.allowLog("lost") {
		if first, err := l.reader.first(ctx); err == nil && first != "" && idAfter(first, last) {
			l.logger.WarnContext(ctx, "auth/introspect: the identity stream can have lost entries, the cache TTL bounds the delay of a revoke")
		}
	}
	for _, e := range entries {
		outcome := l.handleEntry(e)
		l.count(ctx, outcome)
		if outcome == revBadEntry {
			span.SetStatus(codes.Error, revBadEntry)
			l.logger.WarnContext(ctx, "auth/introspect: a revocation entry is not valid", slog.String("entry_id", e.ID))
		}
	}
}

type revocationEvent struct {
	Type   string          `json:"type"`
	Source string          `json:"source"`
	Data   json.RawMessage `json:"data"`
}

type revokedData struct {
	TokenID *string `json:"tokenId"`
}

// handleEntry handles one entry and returns its outcome. It does not log the
// token ID, the user ID, or the reason.
func (l *RevocationListener) handleEntry(e streamEntry) string {
	raw, ok := e.Fields[eventField]
	if !ok {
		return revBadEntry
	}
	var ev revocationEvent
	if err := json.Unmarshal([]byte(raw), &ev); err != nil {
		return revBadEntry
	}
	if ev.Type != revokedEventType || ev.Source != revokedEventSource {
		return revIgnored
	}
	var d revokedData
	if err := json.Unmarshal(ev.Data, &d); err != nil || d.TokenID == nil || strings.TrimSpace(*d.TokenID) == "" {
		return revBadEntry
	}
	if l.v.Forget(*d.TokenID) {
		return revForgotten
	}
	return revNotCached
}

func (l *RevocationListener) count(ctx context.Context, outcome string) {
	l.revocations.Add(ctx, 1, metric.WithAttributes(attribute.String("outcome", outcome)))
}

// allowLog tells if a log of the kind is due. It allows one log each minute for
// each kind.
func (l *RevocationListener) allowLog(kind string) bool {
	now := l.clock()
	l.logMu.Lock()
	defer l.logMu.Unlock()
	if last, ok := l.lastLog[kind]; ok && now.Sub(last) < logInterval {
		return false
	}
	if l.lastLog == nil {
		l.lastLog = map[string]time.Time{}
	}
	l.lastLog[kind] = now
	return true
}

// warnLimited writes one warning each minute for each kind. The log has the
// error text of the Valkey client. It has no token ID.
func (l *RevocationListener) warnLimited(kind, msg string, err error) {
	if !l.allowLog(kind) {
		return
	}
	l.logger.Warn(msg, slog.Any("error", err))
}

// idAfter tells if the stream ID a is greater than the stream ID b. An ID that
// is not valid gives false.
func idAfter(a, b string) bool {
	am, as, ok1 := splitID(a)
	bm, bs, ok2 := splitID(b)
	if !ok1 || !ok2 {
		return false
	}
	return am > bm || (am == bm && as > bs)
}

func splitID(id string) (ms, seq uint64, ok bool) {
	m, q, found := strings.Cut(id, "-")
	if !found {
		return 0, 0, false
	}
	ms, err1 := strconv.ParseUint(m, 10, 64)
	seq, err2 := strconv.ParseUint(q, 10, 64)
	return ms, seq, err1 == nil && err2 == nil
}

// valkeyReader reads the stream with a Valkey client.
type valkeyReader struct {
	c   valkeygo.Client
	key string
}

func (r *valkeyReader) lastID(ctx context.Context) (string, error) {
	m, err := r.c.Do(ctx, r.c.B().XinfoStream().Key(r.key).Build()).AsMap()
	if err != nil {
		if ve, ok := valkeygo.IsValkeyErr(err); ok && strings.Contains(strings.ToLower(ve.Error()), "no such key") {
			return firstID, nil
		}
		return "", fmt.Errorf("XINFO STREAM %s: %w", r.key, err)
	}
	id, ok := m["last-generated-id"]
	if !ok {
		return "", fmt.Errorf("XINFO STREAM %s: no last-generated-id", r.key)
	}
	s, err := id.ToString()
	if err != nil {
		return "", fmt.Errorf("XINFO STREAM %s: last-generated-id: %w", r.key, err)
	}
	return s, nil
}

func (r *valkeyReader) after(ctx context.Context, id string, count int) ([]streamEntry, error) {
	rows, err := r.c.Do(ctx, r.c.B().Xrange().Key(r.key).Start("("+id).End("+").Count(int64(count)).Build()).AsXRange()
	if err != nil {
		return nil, fmt.Errorf("XRANGE %s: %w", r.key, err)
	}
	out := make([]streamEntry, len(rows))
	for i, row := range rows {
		out[i] = streamEntry{ID: row.ID, Fields: row.FieldValues}
	}
	return out, nil
}

func (r *valkeyReader) first(ctx context.Context) (string, error) {
	rows, err := r.c.Do(ctx, r.c.B().Xrange().Key(r.key).Start("-").End("+").Count(1).Build()).AsXRange()
	if err != nil {
		return "", fmt.Errorf("XRANGE %s: %w", r.key, err)
	}
	if len(rows) == 0 {
		return "", nil
	}
	return rows[0].ID, nil
}
