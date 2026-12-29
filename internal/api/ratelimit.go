// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"math"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/shukiv/selfcloud/internal/apierr"
)

// limiterIdle is how long a key may go unused before its bucket is considered for removal. A
// bucket is removed only once it is also full again: an idle bucket of a per-hour limiter has not
// refilled yet, and forgetting it would give its key a fresh budget early.
const limiterIdle = 10 * time.Minute

// limiter gives each key its own token bucket. A bucket holds perMinute tokens and refills at
// perMinute a minute, so a key may make a burst of perMinute attempts and then one a minute per
// slot.
type limiter struct {
	mu        sync.Mutex
	perMinute int
	limit     rate.Limit // tokens a second
	burst     int        // the most a key may spend at once
	buckets   map[string]*bucket
	lastSweep time.Time
}

type bucket struct {
	lim  *rate.Limiter
	seen time.Time
	// warned is when a wide refusal of this key was last logged, and refusedSince the refusals since then (see logWide).
	warned       time.Time
	refusedSince int
}

// wideLogEvery is the least time between two log lines for one wide bucket key.
const wideLogEvery = time.Minute

// logWide counts one refusal of key and reports whether it should be logged now, and how many refusals that line covers:
// at most one line a minute for a key, so a flood does not become a log flood.
func (l *limiter) logWide(key string, now time.Time) (bool, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.buckets[key]
	if b == nil {
		return true, 1
	}
	b.refusedSince++
	if !b.warned.IsZero() && now.Sub(b.warned) < wideLogEvery {
		return false, 0
	}
	n := b.refusedSince
	b.warned, b.refusedSince = now, 0
	return true, n
}

func newLimiter(perMinute int) *limiter {
	return newLimiterRate(perMinute, time.Minute)
}

// newLimiterRate allows burst attempts per key and refills burst attempts every window, so
// newLimiterRate(30, time.Hour) allows 30 an hour.
func newLimiterRate(burst int, window time.Duration) *limiter {
	return &limiter{perMinute: burst, limit: rate.Limit(float64(burst) / window.Seconds()), burst: burst,
		buckets: map[string]*bucket{}}
}

// allow takes one token for key at the time now. When none is left it returns rate_limited with the
// time until the next one, and takes nothing.
func (l *limiter) allow(now time.Time, key string) error {
	_, err := l.reserve(key, now)
	return err
}

// reserve takes one token for key and returns the reservation, so a caller holding several can
// cancel them together. When no token is available now, it cancels its own reservation, takes
// nothing, and returns rate_limited with the wait.
func (l *limiter) reserve(key string, now time.Time) (*rate.Reservation, error) {
	return l.reserveN(key, now, 1)
}

// reserveN is reserve for n tokens at once. An n above the burst can never pass, so it is refused with the
// one-minute retry of any reservation that cannot be made.
func (l *limiter) reserveN(key string, now time.Time, n int) (*rate.Reservation, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.Sub(l.lastSweep) > time.Minute {
		l.sweep(now)
	}
	b := l.buckets[key]
	if b == nil {
		b = &bucket{lim: rate.NewLimiter(l.limit, l.burst)}
		l.buckets[key] = b
	}
	b.seen = now
	// A short bucket is refused without reserving: cancelling a reservation that waits leaves the limiter's last event in
	// the future, so a refund of an earlier charge of the same bucket would then restore too few tokens.
	if n <= b.lim.Burst() {
		if short := float64(n) - b.lim.TokensAt(now); short > 0 {
			return nil, apierr.New(apierr.RateLimited, "too many attempts; try again later").Retry(time.Duration(short / float64(l.limit) * float64(time.Second)))
		}
	}
	res := b.lim.ReserveN(now, n)
	if !res.OK() {
		return nil, apierr.New(apierr.RateLimited, "too many attempts; try again later").Retry(time.Minute)
	}
	if delay := res.DelayFrom(now); delay > 0 {
		res.CancelAt(now)
		return nil, apierr.New(apierr.RateLimited, "too many attempts; try again later").Retry(delay)
	}
	return res, nil
}

// waitFor is how long until key's bucket holds n tokens, 0 when it holds them now. An n above the burst can never be
// held, so it gets the one-minute retry of any reservation that cannot be made.
func (l *limiter) waitFor(key string, now time.Time, n int) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	if n > l.burst {
		return time.Minute
	}
	b := l.buckets[key]
	if b == nil {
		return 0
	}
	short := float64(n) - b.lim.TokensAt(now)
	if short <= 0 {
		return 0
	}
	return time.Duration(math.Ceil(short / float64(l.limit) * float64(time.Second)))
}

// sweep forgets the buckets that have been idle. The caller holds l.mu.
func (l *limiter) sweep(now time.Time) {
	for k, b := range l.buckets {
		if now.Sub(b.seen) > limiterIdle && b.lim.TokensAt(now) >= float64(b.lim.Burst()) {
			delete(l.buckets, k)
		}
	}
	l.lastSweep = now
}

// rateLimit charges one attempt against the named limiter for key. Names are "endpoint.ip" and
// "endpoint.email". The check runs before any database lookup or password hash, so a flood costs
// little.
func (s *Server) rateLimit(name, key string) error {
	return s.limits[name].allow(s.limitClock(), key)
}

// The wider budgets of an IPv6 client: limiter-name suffixes and how many times the narrow budget each holds.
const (
	addrWide56 = "/56"
	addrWide48 = "/48"

	// A /56 is one site's allocation. A /48 is held to 64 times, not less, because mobile carriers give each device a
	// /64 out of shared pools, so one /48 can hold many unrelated people.
	addrWide56Factor = 8
	addrWide48Factor = 64
)

// widened is a limiter with the same window whose burst and rate are factor times this one's, and no buckets.
func (l *limiter) widened(factor int) *limiter {
	return &limiter{perMinute: l.perMinute * factor, limit: l.limit * rate.Limit(factor), burst: l.burst * factor,
		buckets: map[string]*bucket{}}
}

// addressCharges is the charge of one per-address limiter for a request: the client's address key, and for an IPv6 client
// also its /56 and /48 in the limiter's wide twins.
func (s *Server) addressCharges(name string, r *http.Request) []charge {
	charges := []charge{{name, addressKey(r)}}
	if wide := wideAddressKeys(r); len(wide) == 2 {
		charges = append(charges, charge{name + addrWide56, wide[0]}, charge{name + addrWide48, wide[1]})
	}
	return charges
}

// rateLimitAddr charges one attempt against a per-address limiter and its wide twins; any refusal spends nothing.
func (s *Server) rateLimitAddr(name string, r *http.Request) error {
	return s.chargeAll(s.addressCharges(name, r)...)
}

// charge names one limiter and the key to charge in it.
type charge struct {
	name string // the limiter's name, as in Server.limits
	key  string
}

// chargeAll takes one token from each named bucket, or from none. If any bucket is empty, the tokens
// already taken are given back, so a refused request spends nothing from the others.
func (s *Server) chargeAll(charges ...charge) error {
	_, err := s.reserveAll(charges...)
	return err
}

// chargeN takes n tokens from the named bucket, or none. A refused charge spends nothing. The hold lets the caller
// refund a charge whose change did not apply.
func (s *Server) chargeN(name, key string, n int) (*chargeHold, error) {
	now := s.limitClock()
	res, err := s.limits[name].reserveN(key, now, n)
	if err != nil {
		return nil, err
	}
	return &chargeHold{at: now, res: []*rate.Reservation{res}}, nil
}

// chargeHold is the tokens a charge kept, and the time they were reserved at. rate.Reservation.CancelAt restores a token
// only when it is called no later than the time the reservation was made, so a refund cancels at at, not at the time
// of the refund.
type chargeHold struct {
	at  time.Time
	res []*rate.Reservation
	// spent is set once the hold is refunded, so a second refund of the same charge restores nothing.
	spent bool
}

// reserveAll is chargeAll that returns the tokens it kept. A caller that does not apply what it charged for calls refund.
func (s *Server) reserveAll(charges ...charge) (*chargeHold, error) {
	now := s.limitClock()
	var held []*rate.Reservation
	for _, c := range charges {
		res, err := s.limits[c.name].reserve(c.key, now)
		if err != nil {
			// A wide bucket refusing blocks every client of the prefix, so it is logged: a collateral block must be visible.
			for _, w := range []string{addrWide56, addrWide48} {
				if base, ok := strings.CutSuffix(c.name, w); ok {
					if log, n := s.limits[c.name].logWide(c.key, now); log {
						s.log.Warn("wide address rate limit refused", "limiter", base, "bucket", w, "key", c.key, "refused", n)
					}
				}
			}
			for _, h := range held {
				h.CancelAt(now)
			}
			return nil, err
		}
		held = append(held, res)
	}
	return &chargeHold{at: now, res: held}, nil
}

// refund gives back the tokens of a charge whose change did not apply, so a failed change spends nothing. It cancels at
// the time of the charge. A refund is made once: rate.CancelAt has no guard against a second call, which would restore the
// tokens again, so the hold is marked spent. A nil hold is a no-op.
func (s *Server) refund(h *chargeHold) {
	if h == nil || h.spent {
		return
	}
	for _, r := range h.res {
		r.CancelAt(h.at)
	}
	h.spent = true
}

// ipPrefixed gives each charge's key the "ip:" prefix, to keep an address apart from other keys of the same limiter.
func ipPrefixed(charges []charge) []charge {
	for i := range charges {
		charges[i].key = "ip:" + charges[i].key
	}
	return charges
}
