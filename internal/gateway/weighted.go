package gateway

import (
	"fmt"
	"hash/fnv"
	"math/rand/v2"
	"slices"
	"strings"

	"github.com/bespinian/keera-gateway/internal/policy"
	"github.com/bespinian/keera-gateway/internal/store"
)

// A weighted step sends each destination its weight's share of requests, such
// as 5% to a canary. It reads nothing and costs nothing.
//
// Each request is hashed to a point between 0 and 1, and the weights cut that
// line into one stretch per destination, in the written order. The point
// comes from the session or the key, so a conversation stays on one model and
// keeps its prompt cache. Moving a weight moves only the callers at the edge
// it moves.
//
// The chosen destination is tried first, and the others in the written order
// behind it, so a failing canary fails over. That shows as a fallback.

// point places a request on the line the weights cut up, by what keeps a
// caller together: its session or its key. It hashes in the step, so two
// steps in a row do not cut the same callers the same way. With nothing to
// keep together, the request lands at random.
func point(rt policy.Route, by string) float64 {
	if by == "" {
		return rand.Float64()
	}
	h := fnv.New64a()
	_, _ = h.Write([]byte(rt.OrgID + "/" + rt.Router + "/" + rt.Step + "|" + by))
	// The top 53 bits fill a float64's fraction exactly.
	return float64(h.Sum64()>>11) / (1 << 53)
}

// weighted returns the destination whose stretch holds the point, among those
// given. With no weight among them it returns the first, which only happens
// when every destination with a weight cannot be served.
func weighted(rt policy.Route, among []string, at float64) string {
	// Rounding can leave the last edge just under 1, so the last stretch
	// holds what is past it.
	chosen, edge := among[0], 0.0
	for _, alias := range among {
		if share := policy.Share(rt.Weights, alias, among); share > 0 {
			chosen, edge = alias, edge+share
			if at < edge {
				break
			}
		}
	}
	return chosen
}

// byWeight places a request by the step's weights. A destination that asked to
// be left alone after a 429 goes last, and the request counts as a fallback.
func (s *Server) byWeight(rt policy.Route, by string) (routeDecision, *refusal) {
	d := routeDecision{outcome: store.RouterChose}
	kept, dropped := s.sortDestinations(rt)
	if len(kept) == 0 {
		d.outcome = store.RouterError
		return d, s.nowhere(rt, fmt.Sprintf("%s shares requests between its destinations by weight, "+
			"and none of them can answer: %s", stepSubject(rt), strings.Join(dropped, "; ")))
	}
	chosen := weighted(rt, kept, point(rt, by))
	// The chosen one first, the rest in the written order behind it.
	i := slices.Index(kept, chosen)
	copy(kept[1:i+1], kept[:i])
	kept[0] = chosen
	d.chain = kept
	s.orderByLoad(rt, d.chain)
	if d.chain[0] != chosen {
		d.outcome = store.RouterFellBack
	}
	d.alias = d.chain[0]
	return d, nil
}

// shareReading says what part of the requests a weighted step sends a
// destination, for its check.
func shareReading(rt policy.Route, alias string, among []string) string {
	share := policy.Share(rt.Weights, alias, among)
	if share == 0 {
		return "no requests of its own; tried when the others fail"
	}
	return policy.Percent(share) + " of requests"
}
