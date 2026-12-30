package gateway

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/bespinian/keera-gateway/internal/httpx"
	"github.com/bespinian/keera-gateway/internal/policy"
	"github.com/bespinian/keera-gateway/internal/store"
)

// refusal is a request the gateway will not forward.
type refusal struct {
	status int
	typ    string
	code   string
	msg    string
	// advise adds the "where to look" sentence for the client only; the
	// usage row keeps just the refusal.
	advise bool
	// retry is how long the client should wait, for limits that lift on their
	// own.
	retry time.Duration
}

// refuse answers a request the gateway turned away, and records it. A refusal
// gets a usage row, since developers ask about it later. The model is not
// charged; what a router or filter spent is on the row.
func (s *Server) refuse(c *call, ref refusal) {
	s.limitHeaders(c.w, c.res, c.tr.start)
	if ref.retry > 0 {
		httpx.SetRetryAfter(c.w, ref.retry)
	}
	c.surf.shape.writeError(c.w, ref.status, ref.typ, ref.code, s.told(ref))

	ev := c.ev
	ev.Status = ref.status
	// The message says which guardrail stopped the request and its setting.
	ev.Error = ref.msg
	// The trace step it stopped in is closed and named by the code.
	s.closeEarly(c, ev, ref.code, metricModel(s.src, ev.OrgID, ev.Alias))
}

// busy refuses a request every destination of which was at its cap on
// requests at once. Nothing reached a model. The wait is short, since a
// request ends every few seconds.
func busy(fw forwarded) refusal {
	msg := fmt.Sprintf("the model '%s' is working on as many requests as it is set to "+
		"take at once (%d); try again shortly", fw.model.Alias, fw.model.MaxInFlight)
	if fw.at > 0 {
		msg = "no model this request could go to could take it, and " + msg
	}
	return refusal{
		status: http.StatusServiceUnavailable,
		typ:    "server_error", code: "model_busy",
		msg: msg, retry: time.Second,
	}
}

// closeEarly records a request that ended before a model answered. The row
// carries what the router and filters already charged to the budgets.
func (s *Server) closeEarly(c *call, ev store.Event, note, metricAlias string) {
	ev.Latency = time.Since(c.tr.start)
	hooks := c.hookSpent()
	ev.CostMicros, ev.Bills = hooks.micros, hooks.bills
	ev.Scopes = c.scopes
	ev.Spans = c.tr.steps(note)
	s.record(ev)
	s.metrics.Observe(metricAlias, ev.OrgID, ev.Status, ev.Latency.Seconds(), 0)
}

// statusClientClosed is the status of a request the client gave up on before
// an answer, as nginx names it.
const statusClientClosed = 499

// hungUp records a request whose client left before it was answered.
func (s *Server) hungUp(c *call, while, note string) {
	ev := c.ev
	ev.Status = statusClientClosed
	ev.Canceled = true
	ev.Error = appendNote(appendNote(ev.Error, "the client hung up "+while), note)
	s.closeEarly(c, ev, "client_closed", ev.Alias)
}

// unknownModel is the model label for a name that is none of the
// organisation's models or routers.
const unknownModel = "unknown"

// metricModel limits the model label to the organisation's models and
// routers. Metric series are never cleaned up, so free client text as a label
// would grow the registry until memory runs out.
func metricModel(src policy.Source, orgID, alias string) string {
	if alias == "" {
		return ""
	}
	if _, found := src.Model(orgID, alias); found {
		return alias
	}
	if _, found := src.Router(orgID, alias); found {
		return alias
	}
	return unknownModel
}

// advise appends where to look. In an editor, this message is the only way a
// developer learns of the panel.
func (s *Server) advise(msg string) string {
	if s.opts.PanelURL == "" {
		return msg
	}
	return msg + ". Your keys and their limits are at " + s.opts.PanelURL + "/access"
}

// expiredKey tells the holder of an expired key where a new one comes from.
// Only an administrator may rotate an expired key: a member's rotation keeps
// the old end date, so that rotating cannot make a key last.
func (s *Server) expiredKey() string {
	where := "in the panel"
	if s.opts.PanelURL != "" {
		where = "at " + s.opts.PanelURL + "/keys"
	}
	return "this API key has expired; ask an administrator of your organisation for a " +
		"new one. An administrator can rotate it " + where + " or with 'keera key rotate'"
}

// told is what the client is told of a refusal.
func (s *Server) told(ref refusal) string {
	if ref.advise {
		return s.advise(ref.msg)
	}
	return ref.msg
}

// limitHeaders states what is left of this key's allowance, on every answer,
// so a client can see a limit coming. Only the tightest scope is reported.
func (s *Server) limitHeaders(w http.ResponseWriter, res *policy.Resolved, now time.Time) {
	s.budgetHeaders(w.Header(), res, now)
	s.rateHeaders(w.Header(), res, now)
}

func (s *Server) budgetHeaders(h http.Header, res *policy.Resolved, now time.Time) {
	sc, left, ok := tightest(res.Scopes, func(sc policy.Scope) (int64, bool) {
		if sc.BudgetMicros <= 0 {
			return 0, false
		}
		return max(sc.BudgetMicros-s.budgets.Spent(sc.Type, sc.ID, sc.Period, now), 0), true
	})
	if !ok {
		return
	}
	h.Set("X-Keera-Budget-Scope", string(sc.Type))
	h.Set("X-Keera-Budget-Limit", policy.FormatMicros(sc.BudgetMicros))
	h.Set("X-Keera-Budget-Remaining", policy.FormatMicros(left))
	h.Set("X-Keera-Budget-Reset", sc.Period.Next(now).Format(time.RFC3339))
}

// rateHeaders uses the OpenAI header names, which clients already read.
func (s *Server) rateHeaders(h http.Header, res *policy.Resolved, now time.Time) {
	sc, left, ok := tightest(res.Scopes, func(sc policy.Scope) (int, bool) {
		if sc.RPM <= 0 {
			return 0, false
		}
		return s.limiter.Remaining(bucketKey(sc, "rpm"), sc.RPM, now), true
	})
	if !ok {
		return
	}
	h.Set("X-RateLimit-Limit-Requests", strconv.Itoa(sc.RPM))
	h.Set("X-RateLimit-Remaining-Requests", strconv.Itoa(left))
	h.Set("X-Keera-RateLimit-Scope", string(sc.Type))
}

// tightest is the scope with the least left of one limit, among the scopes
// that set it. left says how much a scope has left, or false if it sets none.
func tightest[N int | int64](scopes []policy.Scope,
	left func(policy.Scope) (N, bool),
) (best policy.Scope, least N, found bool) {
	for _, sc := range scopes {
		if n, ok := left(sc); ok && (!found || n < least) {
			best, least, found = sc, n, true
		}
	}
	return best, least, found
}

// bucketKey names one scope's bucket for one kind of rate limit.
func bucketKey(sc policy.Scope, limit string) string {
	return string(sc.Type) + ":" + sc.ID + "|" + limit
}

// invalidBody is the refusal for a body the gateway cannot use.
func invalidBody(msg string) refusal {
	return refusal{
		status: http.StatusBadRequest,
		typ:    "invalid_request_error", code: "invalid_body", msg: msg,
	}
}

// unreadableBody refuses a request a router or a filter had to read and could
// not. who says what needed to read it, and why.
func unreadableBody(who string, err error) *refusal {
	r := invalidBody(who + ", and this request could not be read: " + err.Error())
	r.advise = true
	return &r
}

// noDestination refuses a request none of a router's destinations can serve.
func noDestination(msg string) *refusal {
	return &refusal{
		status: http.StatusServiceUnavailable,
		typ:    "server_error", code: "router_destination_unavailable",
		msg: msg + ". Nothing was sent to a model", advise: true,
	}
}

// notRebuilt refuses a request whose filtered text could not be put back.
func notRebuilt(err error) *refusal {
	return &refusal{
		status: http.StatusBadGateway,
		typ:    "server_error", code: "filter_failed",
		msg: "the filtered request could not be rebuilt, so nothing was sent " +
			"to the model: " + err.Error(),
		advise: true,
	}
}

// aliasRefusal refuses a 'model' field that is missing or that could name no
// model.
func aliasRefusal(alias string) *refusal {
	if alias == "" {
		return &refusal{
			status: http.StatusBadRequest,
			typ:    "invalid_request_error", code: "missing_model",
			msg: "the 'model' field is required; send one of the models from /v1/models",
		}
	}
	// An oversized name is not quoted back or stored, so a client cannot put
	// a huge string on every usage row.
	if len(alias) > maxAliasBytes {
		return &refusal{
			status: http.StatusNotFound,
			typ:    "invalid_request_error", code: "model_not_found",
			msg: fmt.Sprintf("the 'model' field is %d bytes long; no model is, so this "+
				"names none - send one of the models from /v1/models", len(alias)),
		}
	}
	// No model name has a control character, and Postgres refuses to store a
	// NUL byte.
	if !printable(alias) {
		return &refusal{
			status: http.StatusNotFound,
			typ:    "invalid_request_error", code: "model_not_found",
			msg: "the 'model' field holds a control character or invalid UTF-8; no model's " +
				"name does - send one of the models from /v1/models",
		}
	}
	return nil
}

// paymentRefusal is 402 rather than 429: a client that reads "slow down" would
// retry against a limit that does not lift by waiting.
func paymentRefusal(code string, err error) refusal {
	return refusal{
		status: http.StatusPaymentRequired,
		typ:    "insufficient_quota", code: code,
		msg:    err.Error(),
		advise: true,
	}
}

// unrecordedRetry is how long a client refused by unrecorded waits. The
// recorder tries to write again every 250 ms.
const unrecordedRetry = time.Second

// unrecorded refuses a billed call while usage cannot be written: it would be
// served for free. It returns nil while writes succeed. The refusal's own
// event goes to the queue of unbilled events, and the write that takes it
// clears the failure, so billed calls are served again by themselves.
func (s *Server) unrecorded() *refusal {
	if !s.sink.Failing() {
		return nil
	}
	return &refusal{
		status: http.StatusServiceUnavailable,
		typ:    "server_error", code: "usage_unrecorded",
		msg:   "the gateway cannot record usage right now, so it serves no billed models; try again in a moment",
		retry: unrecordedRetry,
	}
}

func unsupportedParameter(msg string) refusal {
	return refusal{
		status: http.StatusBadRequest,
		typ:    "invalid_request_error", code: "unsupported_parameter",
		msg: msg,
	}
}

func printable(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsFunc(s, unicode.IsControl)
}

// modelNotFound is the one answer for a model that is missing and for one the
// key may not use, so other projects' models cannot be discovered.
func modelNotFound(alias string) string {
	return "the model '" + alias + "' does not exist or this key may not use it"
}
