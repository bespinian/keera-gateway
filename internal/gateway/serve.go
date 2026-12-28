package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"time"

	"github.com/bespinian/keera-gateway/internal/connect"
	"github.com/bespinian/keera-gateway/internal/httpx"
	"github.com/bespinian/keera-gateway/internal/policy"
	"github.com/bespinian/keera-gateway/internal/ratelimit"
	"github.com/bespinian/keera-gateway/internal/store"
)

// maxAliasBytes caps the 'model' field. It is free text that ends up in a
// usage row and a refusal message.
const maxAliasBytes = 128

// call is one inference request on its way through serve.
type call struct {
	w    http.ResponseWriter
	r    *http.Request
	res  *policy.Resolved
	surf surface
	tr   *trace
	// ev is the usage row. It exists from the start, since a refused request
	// is still recorded.
	ev store.Event

	// work is when the gateway's own work began, for the overhead metric.
	work time.Time
	// now is when the limits were checked. Budgets are charged against it.
	now time.Time

	// alias and model are the model that answers. A routed request changes
	// them twice: to the route step's choice, then to the destination that
	// answered.
	alias string
	model policy.Model
	// route is the route step that chose the model, when routed.
	route policy.Route
	// router is the router the client named, if any.
	router policy.Router
	// scopes is every scope the request is charged to: the key's levels, then
	// each limit of a router it passed.
	scopes []policy.Scope
	// throttled is the scopes whose budget is spent and that let the request
	// through on their throttle. Its tokens are charged to the throttles too.
	throttled []policy.Scope
	// prompts are the system prompts of the router steps passed, in order.
	prompts []string

	// outputOpen says a stream was cut before its output count arrived, and
	// the provider may have written more than was streamed.
	outputOpen bool
	// usage is the answer's usage record, and wrote says the model passed
	// something on. See checkUsage.
	usage *tokenUsage
	wrote bool

	decision routeDecision
	// decisions reads a decision model's answer back into OpenAI's shape.
	decisions decisionsPlan
	// earlier is what the route steps before the last one in a router
	// spent. The last one's is decision.
	earlier hookSpend
	filters filterRun
	// chain is the models to try, in order: the one the client or a route
	// step chose, or a trying step's list.
	chain []policy.Model

	// native is the body in the client's own API, for destinations that get
	// it untranslated (see native.go); nil when none do. The OpenAI-shaped
	// body is nil until something needs the translation.
	native *body
	// audio is a transcription's audio, sent on as it came. It is set for
	// every transcription and only for one, so after decode a nil check is
	// how a step tells a transcription.
	audio *audioPart

	stream        bool
	injectedUsage bool

	received int
	// held is the organisation credit held until the request ends. See
	// creditHold.
	held int64
	// counted is the gateway's own count of the answer's tokens, for a model
	// billed on it and for a transcription. See countsTokens.
	counted policy.Tokens

	// mirrors are the copies mirror steps chose to send. See mirror.go.
	mirrors []mirrorTo
}

// sent is the body that goes out: the OpenAI-shaped one, or the client's own
// when nothing is translated.
func (c *call) sent(b *body) *body {
	if b != nil {
		return b
	}
	return c.native
}

// hookSpent is what the request's routers and filters spent on their own
// models.
func (c *call) hookSpent() spend {
	return spend{
		micros: c.filters.micros + c.decision.micros + c.earlier.micros,
		bills:  slices.Concat(c.filters.bills, c.decision.bills, c.earlier.bills),
	}
}

// countsTokens says the gateway counts the call's tokens itself. A
// transcription is always counted: its answer may report only the audio's
// length, and the gateway fee and token limits still need its tokens.
func (c *call) countsTokens() bool {
	return c.model.CountsTokens() || c.audio != nil
}

// limitedTokens is what the call counts against token limits: what the
// backend reported, or for a transcription that reported none, the gateway's
// count, so a key limited on tokens cannot transcribe without limit.
func (c *call) limitedTokens() int {
	if n := c.ev.InputTokens + c.ev.OutputTokens; n > 0 || c.audio == nil {
		return n
	}
	return c.counted.Input + c.counted.Output
}

func (c *call) viaRouter() bool { return c.router.Alias != "" }

// promptAdded is why a body with no place for the system prompt is refused:
// forwarding it would skip the prompt.
const promptAdded = "a guardrail or a router step adds a system prompt to this request"

// systemPrompt goes before the client's messages: the key's levels' prompts,
// outermost first, then the router steps'. The more specific comes last.
func (c *call) systemPrompt() string {
	out := c.res.SystemPrompt
	for _, p := range c.prompts {
		out = policy.JoinPrompts(out, p)
	}
	return out
}

// hookSpend is what a router's earlier route steps spent deciding.
type hookSpend struct {
	spend
	took time.Duration
}

// serve is everything after authentication: enforce, forward, account. Each
// step returns false when the request is over: refused, or the client left.
func (s *Server) serve(w http.ResponseWriter, r *http.Request, res *policy.Resolved,
	surf surface, tr *trace,
) {
	// Clipped, so a router's limits are appended to a copy, not to the cached
	// key's list.
	c := &call{w: w, r: r, res: res, surf: surf, tr: tr, scopes: slices.Clip(res.Scopes), ev: store.Event{
		TS: tr.start, OrgID: res.Key.OrgID, ProjectID: res.Key.ProjectID, UserID: res.Key.UserID,
		KeyID: res.Key.ID,
		// Read before the headers are replaced for the backend.
		Client:          connect.Identify(r.Header.Get(connect.ClientHeader), r.UserAgent()),
		RequestID:       httpx.RequestID(r.Context()),
		ClientRequestID: httpx.ClientRequestID(r.Context()),
	}}

	raw, ok := s.receive(c)
	if !ok {
		return
	}
	c.received = len(raw)
	// Released after the request is charged, however it ends.
	defer func() { s.budgets.ReleaseCredit(c.res.Key.OrgID, c.held) }()
	// Ends what admit and router limit steps counted. c.scopes is read when
	// this runs, not now.
	defer func() { s.budgets.EndRequest(c.scopes, c.now) }()
	// Overhead starts here, so a slow client upload does not count.
	c.work = time.Now()
	tr.seal("")

	// All checks are one trace step: together they take under a millisecond.
	tr.open(store.SpanAdmit, "")
	b, ok := s.decode(c, raw)
	if !ok || !s.target(c, b) || !s.admit(c, b) {
		return
	}
	tr.seal("")

	// The router runs before the key's filters, so its route steps read the
	// unredacted request. That is why their models should be local.
	if c.viaRouter() {
		if b, ok = s.useRouter(c, b); !ok {
			return
		}
	}
	c.chain = s.destinations(c.res.Key.OrgID, c.model, c.decision)
	if b, ok = s.useNative(c, b); !ok {
		return
	}
	if !s.fits(c, b) || !s.useFilters(c, b) || !s.prepare(c, b) {
		return
	}
	s.answer(c, b)
}

func (s *Server) receive(c *call) ([]byte, bool) {
	// Opened rather than timed, so a body refused halfway (over the size cap)
	// still shows as this step.
	c.tr.open(store.SpanReceive, "")
	return readBody(c.w, c.r, s.opts.MaxBodyBytes, func(status int, code, msg string) {
		s.refuse(c, refusal{status: status, typ: "invalid_request_error", code: code, msg: msg})
	})
}

// decode parses the body. A body in a provider's own API is kept as is in
// c.native and translated to the OpenAI shape only when needed (see
// translate). Until then b is nil.
func (s *Server) decode(c *call, raw []byte) (*body, bool) {
	d := c.surf.dialect
	var (
		b   *body
		err error
	)
	if c.surf.kind == policy.KindTranscription {
		b, c.audio, err = parseForm(c.r.Header.Get("Content-Type"), raw)
	} else {
		b, err = parseBody(raw)
	}
	if err != nil {
		s.refuse(c, invalidBody(err.Error()))
		return nil, false
	}
	// A backend that reads "true" or 1 as true would stream an answer the
	// gateway treats as whole, without usage, so it would go unbilled.
	if _, present := b.value("stream"); present {
		if c.surf.kind == policy.KindDecision {
			s.refuse(c, invalidBody("a decision is not streamed; leave out the 'stream' field"))
			return nil, false
		}
		if _, ok := b.boolean("stream"); !ok {
			s.refuse(c, invalidBody("the 'stream' field must be true or false"))
			return nil, false
		}
	}
	// Set before any refusal, so a session cut short by a budget shows it.
	if d == nil {
		// GitLab's agents send Anthropic's "any" on chat completions too.
		// vLLM, llama.cpp and OpenAI refuse it, so it gets OpenAI's word.
		if choice, ok := b.str("tool_choice"); ok && choice == "any" {
			b.setString("tool_choice", "required")
		}
		c.ev.SessionKey = sessionKey(c.r, c.res.Key.ID, c.surf.kind, b.firstUserMessage)
		return b, true
	}
	c.native = b
	c.ev.SessionKey = sessionKey(c.r, c.res.Key.ID, c.surf.kind,
		func() (json.RawMessage, bool) { return d.opening(b) })
	return nil, true
}

// translate makes the OpenAI-shaped body from the client's own, the first
// time something needs it. An OpenAI-shaped body is returned as is.
func (s *Server) translate(c *call, b *body) (*body, bool) {
	if b != nil {
		return b, true
	}
	b, err := openAIBody(c)
	if err != nil {
		s.refuse(c, invalidBody(err.Error()))
		return nil, false
	}
	return b, true
}

// openAIBody turns the client's body into the OpenAI shape, and sets the
// call's own copy of the surface to answer in the decoded shape.
func openAIBody(c *call) (*body, error) {
	b, sh, err := c.surf.shape.decodeBody(c.native.encode())
	if err == nil {
		c.surf.shape = sh
	}
	return b, err
}

// target works out what the 'model' field names: one of this organisation's
// models or routers.
func (s *Server) target(c *call, b *body) bool {
	// Before translation the model is read from the client's own body, which
	// uses the same field.
	alias, _ := c.sent(b).str("model")
	if ref := aliasRefusal(alias); ref != nil {
		s.refuse(c, *ref)
		return false
	}
	c.ev.Alias = alias
	c.alias = alias

	n, ref := s.lookupModel(c.res, alias, c.surf.kind)
	// A subscription key may have named the model by another name.
	if n.model.Alias != "" {
		c.alias, c.ev.Alias = n.model.Alias, n.model.Alias
	}
	if ref != nil {
		s.refuse(c, *ref)
		return false
	}
	// A router's destinations are checked when a step chooses one.
	if c.router = n.router; n.viaRouter() {
		return true
	}
	model := n.model
	if len(model.Backends) == 0 {
		s.refuse(c, refusal{
			status: http.StatusServiceUnavailable,
			typ:    "server_error", code: "no_backend",
			msg: "the model '" + alias + "' has no backend yet; ask an administrator of your " +
				"organisation to set one",
		})
		return false
	}
	if model.Subscription {
		if ref := subscriptionRefusal(c); ref != nil {
			s.refuse(c, *ref)
			return false
		}
	}
	c.model = model
	return true
}

// lookupModel finds the model or router alias names, or refuses it if the key
// may not call it. Its model is set only when it may be called.
func (s *Server) lookupModel(res *policy.Resolved, alias string, kind policy.Kind) (named, *refusal) {
	n, ok := s.callable(res, alias, kind)
	if !ok {
		msg, advise := modelNotFound(alias), true
		if path := s.servedAt(res, alias); path != "" {
			msg, advise = "the model '"+alias+"' is not served at this endpoint: send it to "+path, false
		}
		return named{}, &refusal{
			status: http.StatusNotFound,
			typ:    "invalid_request_error", code: "model_not_found",
			msg:    msg,
			advise: advise,
		}
	}
	if !n.viaRouter() && n.model.Locked {
		return n, &refusal{
			status: http.StatusForbidden,
			typ:    "permission_error", code: "org_limited",
			msg: "the model '" + alias + "' " + lockedReason(n.model) + "; " +
				policy.LockedMessage(n.model.OrgName),
		}
	}
	return n, nil
}

// useRoute lets a route step choose the model. It runs after the budget
// check because deciding costs money.
func (s *Server) useRoute(c *call, b *body) bool {
	rt := c.route
	routeAt := time.Now()
	// What a weighted step keeps on one destination.
	by := c.ev.SessionKey
	if rt.Stick == policy.StickKey {
		by = c.res.Key.ID
	}
	d, ref := s.route(c.r.Context(), rt, b, c.surf.kind, c.r.Header, by)
	c.decision = d
	if d.micros > 0 {
		s.budgets.Charge(c.scopes, d.micros, c.now)
	}
	// Recorded on every outcome, including refusals, which is where a step
	// that can no longer decide shows up.
	c.ev.RouterOutcome = d.outcome
	c.ev.RouterMS = d.took.Milliseconds()
	// A fallback step reads nothing and its failed attempts are drawn on
	// their own, so it is drawn only when it has something to show.
	if rt.Chooses() || ref != nil || d.why != "" {
		c.tr.since(store.SpanRoute, rt.Router+"/"+rt.Step, routeAt, routeNote(d, ref))
	}
	// A choosing step is counted here, a trying step after forwarding. A
	// refusal is always counted, or a step that stopped placing traffic
	// would not show.
	count := func(outcome store.RouterOutcome) {
		s.metrics.RouterRun(rt.Router, rt.Step, c.res.Key.OrgID, string(outcome),
			d.alias, d.took.Seconds(), d.micros)
	}
	if d.why != "" {
		// A note, not an error: the fallback may still serve the request.
		// Appended, since an exceeded branch may have left a note already.
		c.ev.Note = appendNote(c.ev.Note, "the router '"+rt.Router+"' could not choose: "+d.why)
	}
	if ref != nil {
		count(d.outcome)
		s.refuse(c, *ref)
		return false
	}
	if c.r.Context().Err() != nil {
		if rt.Chooses() {
			count(d.outcome)
		}
		s.hungUp(c, "while the router was deciding", "")
		return false
	}

	// From here on the request is about the chosen model. Only
	// ev.RouterOutcome records that it was chosen.
	c.alias = d.alias
	model, ok := s.serveable(c.res.Key.OrgID, c.alias)
	if !ok || model.Kind != c.surf.kind {
		// Only offered destinations can be chosen, so this is an unchecked
		// fallback, or a model deleted a moment ago.
		c.ev.RouterOutcome = store.RouterError
		count(store.RouterError)
		s.refuse(c, *noDestination(fmt.Sprintf("the router '%s' placed this request on '%s', "+
			"which cannot serve it: the model is missing, disabled, of another kind, or has "+
			"no backend", rt.Router, c.alias)))
		return false
	}
	if rt.Chooses() {
		count(d.outcome)
	}
	c.model = model
	c.ev.Alias = c.alias
	return true
}

// useNative decides which destinations are sent the client's own API rather
// than the translation, and keeps the body for them only if some are. It
// returns the translation if any destination needs it.
func (s *Server) useNative(c *call, b *body) (*body, bool) {
	if c.native == nil {
		return b, true
	}
	d := c.surf.dialect
	// A body only the provider can read goes nowhere else, so other
	// destinations are dropped.
	translates := func(m policy.Model) bool { return !c.sendsNative(m) }
	if why := d.needsNative(c.native); why != "" {
		kept := slices.DeleteFunc(slices.Clone(c.chain), translates)
		if len(kept) == 0 {
			s.refuse(c, unsupportedParameter(why+". The model '"+c.alias+"' is not one of them"))
			return nil, false
		}
		c.chain = kept
		c.dropMirrors(translates, why)
	}
	// A mirror keeps the body it needs, but never decides the request's fate.
	if c.anyTarget(translates) {
		var ok bool
		if b, ok = s.translate(c, b); !ok {
			return nil, false
		}
	} else {
		// A route step's translation goes to no destination. Dropped, so
		// what follows sizes, bills and filters the body that is sent.
		b = nil
	}
	if !c.anyTarget(c.sendsNative) {
		c.native = nil
		return b, true
	}
	if slices.ContainsFunc(c.chain, func(m policy.Model) bool {
		return m.PlatformKey && c.sendsNative(m)
	}) {
		if why := d.onKey(c.native); why != "" {
			s.refuse(c, unsupportedParameter(why))
			return nil, false
		}
	}
	return b, true
}

// sendsNative reports whether m is sent the client's own API.
func (c *call) sendsNative(m policy.Model) bool {
	d := c.surf.dialect
	return c.native != nil && d != nil && m.Provider == d.provider()
}

// useFilters runs the key's filters over the request. They run before the
// gateway adds anything, so they never rewrite the administrator's system
// prompt. Their spend is charged even when they fail, so a broken filter is
// never free.
func (s *Server) useFilters(c *call, b *body) bool {
	// A filter a router step already ran is skipped, like one named at two
	// levels: it would judge the same text twice and be paid twice.
	aliases := slices.DeleteFunc(slices.Clone(c.res.Filters), func(alias string) bool {
		return slices.ContainsFunc(c.filters.runs, func(r store.FilterRun) bool { return r.Filter == alias })
	})
	if !s.runFilters(c, b, aliases, guardrailFilters) {
		return false
	}
	// Lists the enforcing filters, so a developer can see what changed or
	// judged their prompt.
	listHeader(c.w, "X-Keera-Filters", c.filters.applied)
	return true
}

// runFilters runs filters over the body as it would be sent now, the
// client's own if still untranslated. It charges their spend, answers the
// client on a refusal or hang-up, and says whether the request goes on.
func (s *Server) runFilters(c *call, b *body, aliases []string, by string) bool {
	target, extract := b, func(b *body) (*treeDoc, error) { return extractText(b, c.surf.kind) }
	if c.native != nil {
		target, extract = c.native, func(b *body) (*treeDoc, error) { return strict(c.surf.dialect.read(b)) }
	}
	run, ref := s.applyFilters(c.r.Context(), c.res.Key.OrgID, aliases, by, target, extract, c.tr)
	c.filters.add(run)
	if run.micros > 0 {
		s.budgets.Charge(c.scopes, run.micros, c.now)
	}
	// Kept on every outcome: a filter refusal is what the log is read for most.
	c.ev.FilterRuns = c.filters.runs
	if ref != nil {
		s.refuse(c, *ref)
		return false
	}
	if c.r.Context().Err() != nil {
		s.hungUp(c, "while a filter was running", "")
		return false
	}
	// The filters rewrote the client's own body, so the translation is made
	// again from what they left, or the model would get the original.
	if run.rewrote && c.native != nil && b != nil {
		fresh, err := openAIBody(c)
		if err != nil {
			s.refuse(c, *notRebuilt(err))
			return false
		}
		*b = *fresh
	}
	return true
}

// prepare adds what the gateway adds on its own account: the standing system
// prompt and the streamed usage record.
func (s *Server) prepare(c *call, b *body) bool {
	c.tr.open(store.SpanPrepare, "")

	// The system prompt goes before the client's own system message. Only
	// chat has a place for one. A chat body without a messages array is
	// refused, since forwarding it would skip the prompt.
	if prompt := c.systemPrompt(); prompt != "" && c.surf.kind == policy.KindChat {
		if b != nil && !b.prependSystem(prompt) {
			s.refuse(c, invalidBody("the 'messages' field must be an array; "+promptAdded))
			return false
		}
		if c.native != nil {
			add := c.surf.dialect.addSystem
			if c.model.Subscription {
				add = appendSystem
			}
			if err := add(c.native, prompt); err != nil {
				s.refuse(c, invalidBody(err.Error()))
				return false
			}
		}
	}
	if c.surf.kind == policy.KindDecision && !s.prepareDecision(c, b) {
		return false
	}
	if c.chainOnKey() {
		if c.audio != nil {
			if why := unreportedFormat(b); why != "" {
				s.refuse(c, invalidBody(why))
				return false
			}
		}
		tools, fields := c.stripForKey(b)
		// The headers tell the developer why.
		listHeader(c.w, "X-Keera-Removed-Tools", tools)
		listHeader(c.w, "X-Keera-Removed-Fields", fields)
	}
	// Both untranslated APIs use the same 'stream' field as OpenAI.
	c.stream, _ = c.sent(b).boolean("stream")
	if c.stream && b != nil {
		c.injectedUsage = b.ensureUsageInStream()
	}
	c.ev.Stream = c.stream

	// Router and filter generations are left out, so a guardrail does not
	// look like the gateway getting slower.
	s.metrics.Overhead(c.alias, c.res.Key.OrgID,
		(time.Since(c.work) - c.filters.wall - c.decision.took - c.earlier.took).Seconds())
	c.tr.seal("")
	return true
}

// stripForKey removes from b and c.native what is not sent on the
// deployment's key, and names it.
//
// Hosted tools go: the provider charges for them apart from tokens, which is
// not billed. Premium fields go too. Every organisation shares the
// deployment's OpenAI account, so chat completions are not stored there; the
// Responses dialect turns store off itself, since leaving it out means on.
func (c *call) stripForKey(b *body) (tools, fields []string) {
	// On chat completions a hosted search is a field rather than a tool.
	if b != nil && b.remove("web_search_options") {
		tools = append(tools, "web_search_options")
	}
	if c.native != nil {
		tools = append(tools, c.surf.dialect.stripHostedTools(c.native)...)
	}
	for _, sent := range []*body{b, c.native} {
		if sent != nil {
			fields = append(fields, stripPremium(sent)...)
		}
	}
	if b != nil {
		if on, _ := b.boolean("store"); on {
			b.remove("store")
			fields = append(fields, "store")
		}
	}
	return tools, slices.Compact(slices.Sorted(slices.Values(fields)))
}

// prepareDecision translates a decision request for every destination
// before any is sent, so one it cannot be is refused, not failed upstream.
func (s *Server) prepareDecision(c *call, b *body) bool {
	for _, m := range c.chain {
		_, plan, err := decisionsOutbound(m, b)
		if err != nil {
			s.refuse(c, invalidBody(err.Error()))
			return false
		}
		if plan != nil {
			c.decisions = plan
		}
	}
	return true
}

// answer forwards the request, serves what comes back, and accounts for it.
func (s *Server) answer(c *call, b *body) {
	ctx := c.r.Context()
	// A copy has no client to outlast, and sendMirrors already bounds it.
	if c.chainOnKey() && !c.isMirror() {
		var cancel context.CancelFunc
		ctx, cancel = outlast(ctx, readOnFor)
		defer cancel()
		// Cut off at shutdown, it is billed the most it may have used.
		defer context.AfterFunc(s.stopping, cancel)()
	}
	s.sendMirrors(c, b)
	// finish, or the refusal that ends the request, bills what this sends.
	fw := s.forward(toBill(ctx), c.chain, c.outbound(b), c.tr)
	// The destination is busy until the last token is served, so it is
	// released when this returns.
	defer fw.done()
	answered := time.Now()
	if fw.resp != nil {
		defer func() { _ = fw.resp.Body.Close() }()
	}
	// Settled before the hang-up check, so the row still shows how the route
	// step's attempts ended.
	if c.route.Router != "" {
		s.settleRoute(c, fw)
	}
	if c.r.Context().Err() != nil && !c.chainOnKey() {
		s.hungUp(c, "before the model answered", fw.note())
		return
	}
	// From here on the request is about the destination that answered.
	c.model, c.alias = fw.model, fw.model.Alias
	c.ev.Alias = c.alias
	if errors.Is(fw.err, errBusy) {
		c.ev.Note = appendNote(c.ev.Note, fw.note())
		s.refuse(c, busy(fw))
		return
	}
	if fw.err != nil {
		// A request that reached the provider may have been charged for,
		// even if no answer came back in time.
		if !undelivered(fw.err) {
			s.billUnreported(c, b)
		}
		s.upstreamUnreachable(c, fw)
		return
	}
	resp := fw.resp

	c.ev.Status = resp.StatusCode
	// Only a success is relayed as a stream. A failure is read whole as an
	// error, so a backend cannot pass a whole answer on under an error status.
	streaming := c.stream && resp.StatusCode < 300 &&
		httpx.MediaType(resp.Header.Get("Content-Type")) == "text/event-stream"
	copyResponseHeaders(c.w, resp, c.alias, streaming)
	if ct := resp.Header.Get("Content-Type"); c.audio != nil && resp.StatusCode < 300 &&
		slices.Contains(transcriptMediaTypes, httpx.MediaType(ct)) {
		c.w.Header().Set("Content-Type", ct)
	}
	s.limitHeaders(c.w, c.res, c.now)
	if c.model.Subscription {
		passPlanHeaders(c.w, resp.Header)
		c.ev.Plan = planUsage(resp.Header, time.Now())
	}
	native := c.sendsNative(c.model)
	switch {
	case streaming && native:
		ns := c.surf.dialect.stream(c.alias)
		s.relayStream(c, resp, answered, fw.payload,
			func(dst io.Writer, flush func(), src io.Reader) (streamStats, error) {
				return pipeNative(dst, flush, src, ns, s.opts.MaxResponseBytes)
			})
	case streaming:
		s.relayStream(c, resp, answered, fw.payload,
			func(dst io.Writer, flush func(), src io.Reader) (streamStats, error) {
				return c.surf.shape.pipe(dst, flush, src, c.alias, c.injectedUsage,
					s.opts.MaxResponseBytes)
			})
	default:
		s.relayBuffered(c, resp, answered, native)
	}

	if resp.StatusCode < 400 {
		s.billUnreported(c, b)
	}
	// A backend the gateway counts for is not trusted to say it failed: the
	// prompt was passed on either way.
	if c.countsTokens() && (c.ev.Status < 300 || c.model.CountsTokens()) {
		prompt := fw.payload
		if c.audio != nil {
			// The payload is mostly audio; only the text fields are tokens.
			prompt = c.sent(b).encode()
		}
		c.counted.Input = estimateInputTokens(prompt)
	} else {
		c.counted = policy.Tokens{}
	}
	c.ev.Canceled = c.r.Context().Err() != nil
	c.ev.Latency = time.Since(c.tr.start)
	// When a later destination answered, an earlier failure is a note, not
	// an error.
	if c.ev.Status >= 400 {
		c.ev.Error = appendNote(c.ev.Error, fw.note())
	} else {
		c.ev.Note = appendNote(c.ev.Note, fw.note())
	}
	s.finish(c)
	// Feeds latency route steps. Only real answers count, since a fast refusal
	// would score best. Timed from when this destination got the request, so
	// failed destinations, the upload and filters do not count. Stamped now,
	// so a long stream does not expire it at once.
	if c.ev.Status < 400 && !c.ev.Canceled && c.ev.TTFT > 0 {
		s.load.observe(c.model.Key(), c.tr.start.Add(c.ev.TTFT).Sub(fw.sent), time.Now())
	}
}

// outbound encodes the request for one destination: in the client's own API
// for the provider whose API it is, translated for every other.
func (c *call) outbound(b *body) func(policy.Model) outbound {
	clientID := httpx.ClientRequestID(c.r.Context())
	return func(m policy.Model) outbound {
		if c.sendsNative(m) {
			c.native.setString("model", m.BackendModel)
			auth := c.surf.dialect.auth(c.r.Header)
			if m.Subscription {
				auth = subscriptionAuth(c.r.Header)
			}
			return outbound{
				path: c.surf.dialect.path(), payload: c.native.encode(),
				auth: auth, clientID: clientID,
			}
		}
		if c.surf.kind == policy.KindDecision {
			// prepareDecision has translated it for every destination.
			out, _, _ := decisionsOutbound(m, b)
			out.clientID = clientID
			return out
		}
		b.setString("model", m.BackendModel)
		if c.audio != nil {
			payload, contentType := formPayload(b, c.audio)
			return outbound{
				path: c.surf.path, payload: payload, clientID: clientID,
				contentType: contentType,
			}
		}
		return outbound{path: c.surf.path, payload: b.encode(), clientID: clientID}
	}
}

// finish charges the request and records it. Filter and router spend is
// added to the row's cost, so a guardrail cannot spend budget unseen; the
// token columns stay the answering model's. That spend was charged to the
// budgets when it happened.
func (s *Server) finish(c *call) {
	ev := c.ev
	ev.Spans = c.tr.steps("")
	hooks, cost := c.hookSpent(), answerCost(c.model, ev.Tokens(), c.counted)
	ev.CostMicros, ev.Bills = cost.micros, append(hooks.bills, cost.bills...)
	// A subscription paid for this. The API price is kept for comparison and
	// charged to no budget.
	if c.model.Subscription {
		ev.ListCostMicros, ev.CostMicros = ev.CostMicros, 0
	}
	s.budgets.Charge(c.scopes, ev.CostMicros, c.now)
	ev.CostMicros += hooks.micros
	ev.Scopes = c.scopes

	// A copy is paid for, but the client did not send it, so it uses none of
	// the client's rate limits.
	if tokens := float64(c.limitedTokens()); tokens > 0 && !c.isMirror() {
		reqs := make([]ratelimit.Requirement, 0, len(c.scopes))
		for _, sc := range c.scopes {
			reqs = append(reqs, tpmBucket(sc))
		}
		for _, sc := range c.throttled {
			reqs = append(reqs, throttleTPMBucket(sc))
		}
		// Charged as of now, not the start: a stream can run for minutes, and
		// an old timestamp would refill the bucket too much.
		s.limiter.ChargeAll(reqs, tokens, time.Now())
		// Daily and monthly limits count them too, in the window the request
		// started in.
		s.budgets.Tally(c.scopes, policy.MeterTokens, int64(tokens), c.now)
	}
	s.record(ev)
	s.metrics.Observe(ev.Alias, ev.OrgID, ev.Status, ev.Latency.Seconds(),
		ev.InputTokens+ev.OutputTokens)
}
