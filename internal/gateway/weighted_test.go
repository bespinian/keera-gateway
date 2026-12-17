package gateway

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/bespinian/keera-gateway/internal/policy"
	"github.com/bespinian/keera-gateway/internal/store"
)

// weightedRoute sends keera-small and keera-large the given weights.
func weightedRoute(small, large int) policy.Route {
	return policy.Route{
		OrgID: "org_1", Router: "canary", Step: "weighted", Mode: policy.RouteModeWeighted,
		Destinations: []string{"keera-small", "keera-large"},
		Weights:      map[string]int{"keera-small": small, "keera-large": large},
	}
}

const canaryPrompt = `{"model":"canary","messages":[{"role":"user","content":"hello"}]}`

// sentTo reads which backend model the next forwarded request named.
func sentTo(t *testing.T, h *harness) string {
	t.Helper()
	got := string(<-h.upstreamBodies)
	for _, served := range []string{"small-served", "large-served", "spare-served"} {
		if strings.Contains(got, served) {
			return served
		}
	}
	t.Fatalf("the request named no known backend model: %s", got)
	return ""
}

func TestWeightedCutsTheLineInTheWrittenOrder(t *testing.T) {
	rt := policy.Route{Weights: map[string]int{"a": 90, "b": 10, "c": 0}}
	among := []string{"a", "b", "c"}
	for _, tc := range []struct {
		at   float64
		want string
	}{
		{0, "a"}, {0.89, "a"}, {0.9, "b"}, {0.999999, "b"},
	} {
		if got := weighted(rt, among, tc.at); got != tc.want {
			t.Errorf("weighted(%v) = %q, want %q", tc.at, got, tc.want)
		}
	}
	// With the weighted ones gone, the rest still gets the request.
	if got := weighted(rt, []string{"c"}, 0.5); got != "c" {
		t.Errorf("weighted(only a weight of 0) = %q, want c", got)
	}
}

// Raising a canary's weight moves only callers at the edge, so nobody already
// on it flips back.
func TestRaisingAWeightMovesOnlyTheCallersAtTheEdge(t *testing.T) {
	five, ten := weightedRoute(95, 5), weightedRoute(90, 10)
	among := []string{"keera-small", "keera-large"}
	for i := range 2000 {
		by := fmt.Sprint("session-", i)
		if weighted(five, among, point(five, by)) == "keera-large" &&
			weighted(ten, among, point(ten, by)) != "keera-large" {
			t.Fatalf("session %d was on the canary at 5%% and left it at 10%%", i)
		}
	}
}

func TestAWeightedStepSendsEachDestinationItsShare(t *testing.T) {
	h := chainHarness(t, weightedRoute(75, 25), nil)

	n, large := 400, 0
	for i := range n {
		h.postSaying(t, canaryPrompt, "X-Session-Id", fmt.Sprint("task-", i))
		if sentTo(t, h) == "large-served" {
			large++
		}
	}
	// 25% of 400 is 100; the hash is not perfectly even.
	if large < 70 || large > 130 {
		t.Errorf("%d of %d sessions went to the 25%% destination", large, n)
	}
	if ev := h.sink.last(t); ev.RouterOutcome != store.RouterChose {
		t.Errorf("outcome = %q, want %q", ev.RouterOutcome, store.RouterChose)
	}
}

func TestAWeightedStepKeepsASessionOnOneDestination(t *testing.T) {
	h := chainHarness(t, weightedRoute(50, 50), nil)

	first := ""
	for range 10 {
		h.postSaying(t, canaryPrompt, "X-Session-Id", "one-task")
		got := sentTo(t, h)
		if first == "" {
			first = got
		}
		if got != first {
			t.Fatalf("one session went to %s and then %s; a conversation that changes "+
				"model halfway loses its prompt cache and its consistency", first, got)
		}
	}
}

func TestAWeightedStepStuckByKeyIgnoresTheSession(t *testing.T) {
	rt := weightedRoute(50, 50)
	rt.Stick = policy.StickKey
	h := chainHarness(t, rt, nil)

	first := ""
	for i := range 10 {
		h.postSaying(t, canaryPrompt, "X-Session-Id", fmt.Sprint("task-", i))
		got := sentTo(t, h)
		if first == "" {
			first = got
		}
		if got != first {
			t.Fatalf("one key went to %s and then %s; a key-stuck canary reaches a "+
				"fixed group of callers", first, got)
		}
	}
}

func TestAWeightOfZeroTakesOnlyWhatFailsOver(t *testing.T) {
	h := chainHarness(t, weightedRoute(100, 0), map[string]int{"small-served": 503})

	resp := h.post(t, "/v1/chat/completions", canaryPrompt)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 - the second destination answered", resp.StatusCode)
	}
	if first, second := sentTo(t, h), sentTo(t, h); first != "small-served" ||
		second != "large-served" {
		t.Errorf("tried %s then %s, want the weighted one, then the other", first, second)
	}
	ev := h.sink.last(t)
	if ev.RouterOutcome != store.RouterFellBack {
		t.Errorf("outcome = %q, want %q - a canary that fails has to show", ev.RouterOutcome,
			store.RouterFellBack)
	}
}

func TestAWeightedStepSkipsADestinationThatAskedToWait(t *testing.T) {
	h := chainHarness(t, weightedRoute(100, 0), nil)
	h.srv.load.limit("org_1/keera-small", time.Minute, time.Now())

	if resp := h.post(t, "/v1/chat/completions", canaryPrompt); resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if got := sentTo(t, h); got != "large-served" {
		t.Errorf("the request went to %s, which asked to be left alone for a minute", got)
	}
	if ev := h.sink.last(t); ev.RouterOutcome != store.RouterFellBack {
		t.Errorf("outcome = %q, want %q - it did not go where the weights put it",
			ev.RouterOutcome, store.RouterFellBack)
	}
}

func TestACheckSaysWhatShareEachDestinationTakes(t *testing.T) {
	h := chainHarnessWith(t, weightedRoute(95, 5), func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"1","choices":[{"message":{"content":"hi"}}],`+
			`"usage":{"prompt_tokens":10,"completion_tokens":5}}`)
	})

	p := h.srv.CheckRoute(t.Context(), weightedRoute(95, 5))
	if len(p.Chain) != 2 {
		t.Fatalf("chain = %+v, want both destinations", p.Chain)
	}
	if p.Chain[0].Reading != "95% of requests" || p.Chain[1].Reading != "5% of requests" {
		t.Errorf("readings = %q, %q", p.Chain[0].Reading, p.Chain[1].Reading)
	}
}
