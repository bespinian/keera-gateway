package gateway

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/bespinian/keera-gateway/internal/policy"
	"github.com/bespinian/keera-gateway/internal/store"
)

// A mirror step copies a share of requests to a model in the background, to
// try that model on real traffic before it answers anyone. The client gets
// only the answering model's answer, and waits for nothing more.
//
// The copy is the request as the answering model is sent it: after every
// filter and system prompt, whatever the step's place in the router. So a
// mirror never sends what the answering model would not get. A step only
// decides which requests are copied.
//
// A copy gets a usage row of its own, marked as a mirror, so the mirrored
// model's latency, failures and cost show on its own screen. It is charged to
// the budgets the request is, but not to its rate limits: the client did not
// send it.

// mirrorTimeout bounds a copy. Nobody waits for it, but its row says how
// long it took.
const mirrorTimeout = 10 * time.Minute

// mirrorTo is a copy still to be sent, to a model that can take it.
type mirrorTo struct {
	model policy.Model
	step  string
}

// copyAt decides whether a mirror step copies this request. A session is
// copied whole or not at all, like a weighted step keeps it on one destination,
// so the mirrored model's prompt cache works as it would for real. A model
// that cannot take the copy is left out, and the row says so.
func (s *Server) copyAt(c *call, step *policy.Step) {
	if point(c.router.Route(step), c.ev.SessionKey)*100 >= float64(step.Share) {
		return
	}
	m, found := s.src.Model(c.res.Key.OrgID, step.Ref)
	why := chatProblem(m, found)
	if why == "" && m.Kind != c.surf.kind {
		why = "is a " + string(m.Kind) + " model"
	}
	if why != "" {
		c.skipMirror(step.ID, step.Ref, "the model "+why)
		return
	}
	c.mirrors = append(c.mirrors, mirrorTo{model: m, step: step.ID})
}

// anyTarget reports whether f holds for a model the request is sent or
// copied to.
func (c *call) anyTarget(f func(policy.Model) bool) bool {
	return slices.ContainsFunc(c.chain, f) ||
		slices.ContainsFunc(c.mirrors, func(mt mirrorTo) bool { return f(mt.model) })
}

// isMirror reports whether this call is a copy, whose answer nobody reads.
func (c *call) isMirror() bool { return c.ev.RouterOutcome == store.RouterMirrored }

// dropMirrors leaves out the copies to models that would need what
// cannot be sent them.
func (c *call) dropMirrors(drop func(policy.Model) bool, why string) {
	c.mirrors = slices.DeleteFunc(c.mirrors, func(mt mirrorTo) bool {
		if drop(mt.model) {
			c.skipMirror(mt.step, mt.model.Alias, why)
			return true
		}
		return false
	})
}

// skipMirror notes on the request's row that a copy was not sent.
func (c *call) skipMirror(step, alias, why string) {
	c.ev.Note = appendNote(c.ev.Note, fmt.Sprintf("the router '%s' did not copy this "+
		"request to '%s' at its mirror step '%s': %s", c.router.Alias, alias, step, why))
}

// sendMirrors sends each copy on its own goroutine, before the request
// itself, so a copy is not held up by a long stream. b and c.native are the
// bodies as prepared; each copy is sent its own clone.
func (s *Server) sendMirrors(c *call, b *body) {
	for _, mt := range c.mirrors {
		mc, mb, why := c.mirrorCall(mt, b)
		if why != "" {
			c.skipMirror(mt.step, mt.model.Alias, why)
			continue
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(c.r.Context()), mirrorTimeout)
		// Cut off at shutdown, like an answer read after its client left.
		stop := context.AfterFunc(s.stopping, cancel)
		// A shallow copy: the copy only reads the context and the headers.
		mc.r = c.r.WithContext(ctx)
		s.copying.Go(func() {
			defer cancel()
			defer stop()
			s.answer(mc, mb)
		})
	}
}

// mirrorCall makes the call a copy is sent as: the request's own, sent to one
// model, answering nobody, and charged nothing the request already was. It
// names what it keeps, so what the router, filters and answer spent stays on
// the request's own row. It returns why the copy cannot be sent, if it
// cannot.
func (c *call) mirrorCall(mt mirrorTo, b *body) (*call, *body, string) {
	m := mt.model
	tr := newTrace()
	mc := &call{
		w: &discard{header: http.Header{}}, res: c.res, surf: c.surf, tr: tr,
		ev: store.Event{
			TS: tr.start, OrgID: c.ev.OrgID, ProjectID: c.ev.ProjectID, UserID: c.ev.UserID,
			KeyID: c.ev.KeyID, Alias: m.Alias, Client: c.ev.Client,
			RequestID: c.ev.RequestID, ClientRequestID: c.ev.ClientRequestID,
			SessionKey: c.ev.SessionKey, Stream: c.ev.Stream,
			Router: c.ev.Router, RouterOutcome: store.RouterMirrored,
			Note: fmt.Sprintf("a copy the router '%s' sent at its mirror step '%s'; the "+
				"client never saw this answer", c.router.Alias, mt.step),
		},
		work: c.work, now: c.now,
		alias: m.Alias, model: m, chain: []policy.Model{m},
		router: c.router, scopes: c.scopes, prompts: c.prompts, decisions: c.decisions,
		native: c.native.clone(), audio: c.audio,
		stream: c.stream, injectedUsage: c.injectedUsage, received: c.received,
	}
	mb := b.clone()
	if m.PlatformKey && !c.chainOnKey() {
		// The request was not prepared for the deployment's key, so the copy
		// is, and is not sent if it cannot be.
		if mc.native != nil && mc.sendsNative(m) {
			if why := mc.surf.dialect.onKey(mc.native); why != "" {
				return nil, nil, why
			}
		}
		mc.stripForKey(mb)
	}
	return mc, mb, ""
}

// discard is the response writer of a copy: what it is written goes nowhere.
type discard struct {
	header http.Header
}

func (d *discard) Header() http.Header         { return d.header }
func (d *discard) Write(p []byte) (int, error) { return len(p), nil }
func (d *discard) WriteHeader(int)             {}
func (d *discard) Flush()                      {}

// WaitMirrors waits for the copies still being sent, which Stop cuts off, so
// their rows are recorded before the recorder stops.
func (s *Server) WaitMirrors() { s.copying.Wait() }
