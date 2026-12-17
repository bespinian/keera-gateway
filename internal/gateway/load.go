package gateway

import (
	"cmp"
	"math"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bespinian/keera-gateway/internal/policy"
)

// loads is what this process has seen of each destination, for route steps
// that order by measurement. A written order wastes equal destinations: always
// using the first of two identical vLLM deployments leaves half the GPUs idle.
// Two measured orders exist:
//
//   - In flight: requests outstanding, until the last token. Best when
//     destinations are alike, and the only signal right after a restart.
//   - Latency: a decayed average time to first token. Best when destinations
//     differ, since queue depth cannot be compared across machines.
//
// Everything is per process and in memory, since sharing it would add a round
// trip per request. These modes get less exact as the gateway scales out.
type loads struct {
	// m maps a model key, not an alias, to *destLoad, since two organisations
	// can use the same alias.
	m sync.Map
	// limitedUntil is the latest any destination asked to be left alone
	// after a 429, in Unix nanoseconds. Until then, a step that does not
	// measure has to look; after it, it can skip reading every destination.
	limitedUntil atomic.Int64
}

const (
	// loadHalfLife is short enough that a recovered destination is back within
	// a few requests, long enough that one slow request does not decide.
	loadHalfLife = 30 * time.Second
	// loadStale is when an observation is dropped, which puts the destination
	// back at the front so the step notices if it got faster.
	loadStale = 5 * time.Minute
	// loadPenalty is how long a failed destination is ranked last. Without it,
	// a dead destination stays unmeasured and idle, so both modes favour it.
	loadPenalty = 30 * time.Second
	// maxLimitedFor caps how long a rate-limited destination is ranked last.
	// A provider asking for an hour usually means a daily quota, and one quick
	// 429 every few minutes costs less than missing its return.
	maxLimitedFor = 5 * time.Minute
)

type destLoad struct {
	inflight atomic.Int64

	mu sync.Mutex
	// ewma is the decayed average time to first token, last updated at at.
	ewma     time.Duration
	at       time.Time
	failedAt time.Time
	// limitedUntil is when a destination that answered 429 said to come back.
	limitedUntil time.Time
}

func newLoads() *loads { return &loads{} }

// get returns the record for a model key, made on first use.
func (l *loads) get(key string) *destLoad {
	if v, ok := l.m.Load(key); ok {
		return v.(*destLoad)
	}
	v, _ := l.m.LoadOrStore(key, &destLoad{})
	return v.(*destLoad)
}

// begin counts a request as in flight and returns the function that ends it.
// The count covers the whole answer, since a streaming model is still busy.
// The function must be called, or the destination looks busy forever; later
// calls do nothing.
//
// With a limit above 0, begin counts nothing and reports false when the
// destination already has that many requests in flight.
func (l *loads) begin(key string, limit int) (func(), bool) {
	d := l.get(key)
	for {
		n := d.inflight.Load()
		if limit > 0 && n >= int64(limit) {
			return nil, false
		}
		if d.inflight.CompareAndSwap(n, n+1) {
			break
		}
	}
	var once sync.Once
	return func() { once.Do(func() { d.inflight.Add(-1) }) }, true
}

// observe records the time to first token, or to the whole answer without
// streaming. Only answers count, since a fast refusal would post the best
// score.
func (l *loads) observe(key string, ttft time.Duration, now time.Time) {
	if ttft <= 0 {
		return
	}
	d := l.get(key)
	d.mu.Lock()
	defer d.mu.Unlock()
	switch age := now.Sub(d.at); {
	case d.at.IsZero(), age >= loadStale, age < 0:
		// Nothing to blend with, or the clock went backwards.
		d.ewma = ttft
	default:
		// Weighted by age, not count.
		w := math.Exp2(-age.Seconds() / loadHalfLife.Seconds())
		d.ewma = time.Duration(w*float64(d.ewma) + (1-w)*float64(ttft))
	}
	d.at = now
}

// fail ranks a destination last on a measured step until loadPenalty has
// passed.
func (l *loads) fail(key string, now time.Time) {
	d := l.get(key)
	d.mu.Lock()
	defer d.mu.Unlock()
	d.failedAt = now
}

// limit ranks a destination that answered 429 last on every trying step, for
// as long as it asked, or loadPenalty if it did not say. Unlike a failure,
// this holds for a fallback step too: the provider said when it will answer
// again, so trying it first until then only adds a round trip.
func (l *loads) limit(key string, wait time.Duration, now time.Time) {
	if wait <= 0 {
		wait = loadPenalty
	}
	until := now.Add(min(wait, maxLimitedFor))
	for {
		latest := l.limitedUntil.Load()
		if until.UnixNano() <= latest || l.limitedUntil.CompareAndSwap(latest, until.UnixNano()) {
			break
		}
	}
	d := l.get(key)
	d.mu.Lock()
	defer d.mu.Unlock()
	d.limitedUntil = until
}

type reading struct {
	inflight int64
	// latency is the decayed time to first token, if known. Unknown means
	// nothing recent was seen, such as after a restart.
	latency time.Duration
	known   bool
	// failing means it failed within the last loadPenalty.
	failing bool
	// limitedFor is how much longer it asked to be left alone after a 429.
	limitedFor time.Duration
}

func (l *loads) read(key string, now time.Time) reading {
	d := l.get(key)
	r := reading{inflight: d.inflight.Load()}
	d.mu.Lock()
	defer d.mu.Unlock()
	if age := now.Sub(d.at); !d.at.IsZero() && age >= 0 && age < loadStale {
		r.latency, r.known = d.ewma, true
	}
	if !d.failedAt.IsZero() && now.Sub(d.failedAt) < loadPenalty {
		r.failing = true
	}
	if now.Before(d.limitedUntil) {
		r.limitedFor = d.limitedUntil.Sub(now)
	}
	return r
}

// order sorts a trying step's destinations in place, best first. The sort is
// stable, so the order given breaks ties. The rules, in order:
//
//  1. A destination that answered 429 goes last until it said to come back.
//     This is the only rule for a step that does not measure.
//  2. A destination that just failed goes last.
//  3. For latency, one with no recent measurement goes first. Otherwise the
//     first to post a good number would keep all the traffic.
//  4. Then least in flight, or lowest latency.
//
// key maps an alias to its model key.
func (l *loads) order(mode policy.RouteMode, aliases []string, key func(alias string) string) {
	if len(aliases) < 2 {
		return
	}
	now := time.Now()
	if !mode.Measures() && now.UnixNano() >= l.limitedUntil.Load() {
		return
	}
	r := make(map[string]reading, len(aliases))
	for _, a := range aliases {
		r[a] = l.read(key(a), now)
	}
	slices.SortStableFunc(aliases, func(x, y string) int {
		a, b := r[x], r[y]
		if al, bl := a.limitedFor > 0, b.limitedFor > 0; al != bl {
			return lastIf(al)
		}
		if !mode.Measures() {
			return 0
		}
		if a.failing != b.failing {
			return lastIf(a.failing)
		}
		if mode == policy.RouteModeLeastBusy {
			return cmp.Compare(a.inflight, b.inflight)
		}
		if a.known != b.known {
			return lastIf(a.known)
		}
		return cmp.Compare(a.latency, b.latency)
	})
}

// lastIf orders two destinations that differ in one flag: the one with it set
// goes after the other.
func lastIf(set bool) int {
	if set {
		return 1
	}
	return -1
}

// orderByLoad sorts a route step's destinations. See loads.order.
func (s *Server) orderByLoad(rt policy.Route, aliases []string) {
	s.load.order(rt.Mode, aliases, func(alias string) string {
		return policy.ModelKey(rt.OrgID, alias)
	})
}

// describe says what a trying step currently makes of a destination, for
// the step's check. It is prose, since it is one replica's recent view.
func (l *loads) describe(mode policy.RouteMode, key string) string {
	r := l.read(key, time.Now())
	limited := ""
	if r.limitedFor > 0 {
		limited = "rate limited; ranked last for another " +
			r.limitedFor.Round(time.Second).String()
	}
	if !mode.Measures() {
		return limited
	}
	var out string
	switch {
	case mode == policy.RouteModeLeastBusy:
		out = strconv.FormatInt(r.inflight, 10) + " in flight"
	case r.known:
		out = r.latency.Round(time.Millisecond).String() + " to first token, lately"
	default:
		out = "nothing measured recently"
	}
	if r.failing {
		out += "; failed within the last " + loadPenalty.String() + ", so it is ranked last"
	}
	return AppendReading(out, limited)
}
