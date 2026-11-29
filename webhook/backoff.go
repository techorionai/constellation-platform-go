package webhook

import (
	"math/rand/v2"
	"time"
)

// Default values of Backoff.
const (
	DefaultInitial = 5 * time.Second
	DefaultMax     = time.Hour
)

// Backoff is the retry schedule of a webhook delivery. A zero field gives the
// default value.
type Backoff struct {
	Initial time.Duration
	Max     time.Duration
}

// Next returns the wait time before the retry after attempt number attempt.
// rnd returns a value in [0, 1). A nil rnd uses a random value. The result is from 50 % to 100 % of
// min(Initial * 2^(attempt-1), Max). An attempt of less than 1 is attempt 1.
func (b Backoff) Next(attempt int, rnd func() float64) time.Duration {
	initial, maxD := b.Initial, b.Max
	if initial <= 0 {
		initial = DefaultInitial
	}
	if maxD <= 0 {
		maxD = DefaultMax
	}
	if initial > maxD {
		initial = maxD
	}
	if attempt < 1 {
		attempt = 1
	}
	base := initial
	for i := 1; i < attempt && base < maxD; i++ {
		if base > maxD/2 {
			base = maxD
			break
		}
		base *= 2
	}
	if rnd == nil {
		rnd = rand.Float64
	}
	r := rnd()
	if !(r >= 0) { // also NaN
		r = 0
	}
	if r >= 1 {
		r = 0.999999
	}
	half := base / 2
	return half + time.Duration(r*float64(half))
}
