package gateway

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/bespinian/keera-gateway/internal/policy"
	"github.com/bespinian/keera-gateway/internal/store"
)

// mirrorHarness is a router that copies share percent of requests to
// keera-large and answers with keera-small. down names failing backends.
func mirrorHarness(t *testing.T, share int, down map[string]int) *harness {
	t.Helper()
	h := chainHarness(t, chainRoute(), down)
	h.src.routers = map[string]policy.Router{"org_1/shadow": {
		OrgID: "org_1", Alias: "shadow", Start: &policy.Step{
			ID: "try-large", Kind: policy.StepMirror, Ref: "keera-large", Share: share,
			Next: modelStep("answer", "keera-small"),
		},
	}}
	return h
}

const shadowPrompt = `{"model":"shadow","messages":[{"role":"user","content":"hello"}]}`

// rows waits for the copies, then returns the request's row and the copy's,
// if there is one.
func rows(t *testing.T, h *harness) (req, cp *store.Event) {
	t.Helper()
	h.srv.WaitMirrors()
	for _, ev := range h.sink.all() {
		if ev.RouterOutcome == store.RouterMirrored {
			cp = &ev
		} else {
			req = &ev
		}
	}
	if req == nil {
		t.Fatal("the request itself got no row")
	}
	return req, cp
}

func TestAMirrorStepCopiesTheRequestAndAnswersWithTheOther(t *testing.T) {
	h := mirrorHarness(t, 100, nil)

	resp := h.post(t, "/v1/chat/completions", shadowPrompt)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Keera-Model") != "keera-small" {
		t.Fatalf("status = %d, model = %q; want the answering model's 200", resp.StatusCode,
			resp.Header.Get("X-Keera-Model"))
	}
	req, cp := rows(t, h)
	sent := strings.Join(drain(h), "\n")
	if !strings.Contains(sent, "small-served") || !strings.Contains(sent, "large-served") {
		t.Errorf("sent upstream: %s; want the request and its copy", sent)
	}
	if cp == nil {
		t.Fatal("the copy got no row, so the mirrored model's results show nowhere")
	}
	if cp.Alias != "keera-large" || cp.Router != "shadow" || cp.Status != http.StatusOK ||
		!strings.Contains(cp.Note, "mirror step 'try-large'") {
		t.Errorf("copy row = %+v", *cp)
	}
	if cp.RequestID == "" || cp.RequestID != req.RequestID {
		t.Errorf("copy request id = %q, want the request's %q, so one finds the other",
			cp.RequestID, req.RequestID)
	}
	if req.Alias != "keera-small" || req.CostMicros != 15 || cp.CostMicros != 135 {
		t.Errorf("request %s cost %d, copy cost %d; want each priced at its own model",
			req.Alias, req.CostMicros, cp.CostMicros)
	}
	// Both are paid for, so both are charged to the budgets.
	if got := h.budgets.total(); got != 150 {
		t.Errorf("%d micros were charged, want 150", got)
	}
}

func TestAFailingMirrorIsNoneOfTheClientsBusiness(t *testing.T) {
	h := mirrorHarness(t, 100, map[string]int{"large-served": 500})

	if resp := h.post(t, "/v1/chat/completions", shadowPrompt); resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 - the copy failing changes nothing for the client",
			resp.StatusCode)
	}
	req, cp := rows(t, h)
	if cp == nil || cp.Status != http.StatusInternalServerError {
		t.Fatalf("copy row = %+v, want its 500, which is what a mirror is there to show", cp)
	}
	if req.Status != http.StatusOK || req.Error != "" {
		t.Errorf("request row = %d %q", req.Status, req.Error)
	}
}

func TestAMirrorCopiesItsShareOfSessionsWhole(t *testing.T) {
	h := mirrorHarness(t, 30, nil)

	copied := 0
	const n = 200
	for i := range n {
		h.postSaying(t, shadowPrompt, "X-Session-Id", fmt.Sprint("task-", i))
		h.srv.WaitMirrors()
		if strings.Contains(strings.Join(drain(h), ""), "large-served") {
			copied++
		}
	}
	if copied < 40 || copied > 80 {
		t.Errorf("%d of %d sessions were copied, want about 30%%", copied, n)
	}

	// One session is copied every time or never.
	var seen []bool
	for range 5 {
		h.postSaying(t, shadowPrompt, "X-Session-Id", "one-task")
		h.srv.WaitMirrors()
		seen = append(seen, strings.Contains(strings.Join(drain(h), ""), "large-served"))
	}
	for _, s := range seen[1:] {
		if s != seen[0] {
			t.Fatalf("one session was copied sometimes: %v", seen)
		}
	}
}

func TestAMirrorToAModelThatCannotTakeItIsNoted(t *testing.T) {
	h := mirrorHarness(t, 100, nil)
	m := h.src.models["keera-large"]
	m.Enabled = false
	h.src.models["keera-large"] = m

	if resp := h.post(t, "/v1/chat/completions", shadowPrompt); resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	req, cp := rows(t, h)
	if cp != nil {
		t.Errorf("a disabled model was sent a copy: %+v", *cp)
	}
	if !strings.Contains(req.Note, "did not copy this request to 'keera-large'") ||
		!strings.Contains(req.Note, "disabled") {
		t.Errorf("note = %q, want why no copy was sent", req.Note)
	}
}
