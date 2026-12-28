package gateway

import (
	"context"
	"io"
	"net/http"
	"slices"
	"time"

	"github.com/bespinian/keera-gateway/internal/httpx"
	"github.com/bespinian/keera-gateway/internal/policy"
	"github.com/bespinian/keera-gateway/internal/store"
)

// readOnFor is how long an answer on the deployment's key is still read after
// the client left: long enough for the model to finish.
const readOnFor = 15 * time.Minute

// chainOnKey says some model in the chain is on the deployment's key. Such an
// answer is read to the end even if the client leaves: only the end says what
// the provider charged, and an estimate would miss unstreamed output such as
// reasoning.
func (c *call) chainOnKey() bool {
	return slices.ContainsFunc(c.chain, func(m policy.Model) bool { return m.PlatformKey })
}

// outlast is a context that ends grace after parent does, rather than with
// it. The returned cancel ends it at once.
func outlast(parent context.Context, grace time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.WithoutCancel(parent))
	stop := context.AfterFunc(parent, func() { time.AfterFunc(grace, cancel) })
	return ctx, func() {
		stop()
		cancel()
	}
}

// afterHangUp writes to the client until it has gone, and then drops what
// is written, so a stream is read to its usage record all the same.
type afterHangUp struct {
	w    io.Writer
	gone bool
}

func (a *afterHangUp) Write(p []byte) (int, error) {
	if !a.gone {
		if _, err := a.w.Write(p); err != nil {
			a.gone = true
		}
	}
	return len(p), nil
}

// settleRoute records how a trying route step's attempts ended, and names
// where the request went in a header. It runs once the attempts are over.
func (s *Server) settleRoute(c *call, fw forwarded) {
	if !c.route.Chooses() {
		c.decision.settle(fw)
		c.ev.RouterOutcome, c.ev.RouterMS = c.decision.outcome, c.decision.took.Milliseconds()
		s.metrics.RouterRun(c.route.Router, c.route.Step, c.res.Key.OrgID, string(c.decision.outcome),
			c.decision.alias, c.decision.took.Seconds(), c.decision.micros)
	}
	d := c.decision
	// The step's branch may end at a model step naming another model. The
	// header names the one that answered, as X-Keera-Model does.
	if c.route.Chooses() {
		d.alias = c.alias
	}
	routeHeader(c.w, d, c.route.Router)
}

// upstreamUnreachable answers a request no destination could be reached for.
// It does not count keera_upstream_errors_total: send already did.
func (s *Server) upstreamUnreachable(c *call, fw forwarded) {
	s.log.Error("inference plane unreachable", "error", fw.err, "model", c.alias,
		httpx.LogIDs(c.r.Context()))
	s.limitHeaders(c.w, c.res, c.now)
	c.surf.shape.writeError(c.w, http.StatusBadGateway, "server_error", "upstream_unavailable",
		"the model's backend could not be reached; try again shortly")
	c.ev.Status = http.StatusBadGateway
	// The row keeps the real dial error, which the client is not shown.
	c.ev.Error = appendNote("the model's backend could not be reached: "+fw.err.Error(),
		fw.note())
	c.ev.Latency = time.Since(c.tr.start)
	s.finish(c)
}

// relayStream pipes a streamed answer to the client through pipe, which
// translates it or passes it through.
func (s *Server) relayStream(c *call, resp *http.Response, answered time.Time, payload []byte,
	pipe func(dst io.Writer, flush func(), src io.Reader) (streamStats, error),
) {
	c.w.WriteHeader(resp.StatusCode)
	var dst io.Writer = c.w
	if c.chainOnKey() {
		dst = &afterHangUp{w: c.w}
	}
	var src io.Reader = resp.Body
	var text *textCounter
	if c.model.CountsTokens() {
		text = &textCounter{limit: s.opts.MaxResponseBytes}
		src = io.TeeReader(resp.Body, text)
	}
	stream := &flushBeforeRead{src: src, dst: dst, flusher: http.NewResponseController(c.w)}
	stats, err := pipe(stream, stream.later, stream)
	stream.now()
	if text != nil {
		c.counted.Output = text.tokens()
	}
	if err == nil {
		err = stats.cut
	}
	if !stats.firstAt.IsZero() {
		c.ev.TTFT = stats.firstAt.Sub(c.tr.start)
		// Waiting for the first token (queues, cold starts) and streaming the
		// rest (answer length) are slow for different reasons, so they are two
		// steps.
		c.tr.add(store.SpanWait, c.alias, answered, stats.firstAt.Sub(answered), "")
		c.tr.since(store.SpanStream, c.alias, stats.firstAt, plural(stats.deltas, "token"))
	} else {
		c.tr.since(store.SpanWait, c.alias, answered, "no tokens")
	}
	if err != nil && c.r.Context().Err() == nil {
		s.log.Warn("stream ended early", "error", err, "model", c.alias,
			httpx.LogIDs(c.r.Context()))
		// The status stays the 200 already sent. The message is what tells a
		// cut-off stream from a finished one.
		c.ev.Error = "the stream ended before the model was done: " + err.Error()
	}
	c.wrote = !stats.firstAt.IsZero()
	if stats.usage != nil {
		c.usage = stats.usage
		setUsage(&c.ev, stats.usage)
		c.ev.Estimated = stats.partial
		// Cut off without the provider saying it stopped, the answer may have
		// gone on. See billUnreported.
		c.outputOpen = stats.partial && !stoppedWriting(stats.cut)
		return
	}
	// On the deployment's key, a missing record is billed the most the call
	// may have used. See billUnreported.
	if c.model.PlatformKey {
		return
	}
	// The stream ended before its usage record: the client left or it broke
	// off. The tokens were still generated, so they are charged on an
	// estimate, or any client could dodge its budget by cancelling.
	c.ev.InputTokens = estimateInputTokens(payload)
	c.ev.OutputTokens = stats.deltas
	c.ev.Estimated = true
}

// relayBuffered reads a whole answer, translates it into the client's shape
// and writes it. A native answer only gets the alias as its model.
func (s *Server) relayBuffered(c *call, resp *http.Response, answered time.Time, native bool) {
	body, ok := s.readAnswer(c, resp, answered)
	if !ok {
		return
	}
	// Token counts are read before translation, from what the plane sent.
	var usage *tokenUsage
	out, status := body, resp.StatusCode
	if native {
		if status < 300 {
			usage = c.surf.dialect.usage(body)
			out = renameIn(body, "", c.alias)
		}
	} else {
		if c.surf.kind == policy.KindDecision && status < 300 {
			body, status = c.decisionsAnswer(body)
		}
		if status < 300 {
			usage = c.surf.usage(body)
		}
		// The shape picks the status, because a success it cannot translate
		// has to become an error.
		out, status = c.surf.shape.encode(body, c.alias, status)
		if ct := c.surf.shape.contentType(); ct != "" {
			c.w.Header().Set("Content-Type", ct)
		}
	}
	if msg := bufferedError(body, resp.StatusCode, status); msg != "" {
		c.ev.Error = msg
	}
	c.ev.Status = status
	c.w.WriteHeader(status)
	if len(out) > 0 {
		_, _ = c.w.Write(out)
	}
	c.ev.TTFT = time.Since(c.tr.start)
	// One step: nothing is visible until the whole body arrives, so waiting
	// and receiving cannot be told apart.
	c.tr.since(store.SpanRespond, c.alias, answered, "")
	if usage != nil {
		c.usage = usage
		setUsage(&c.ev, usage)
	}
	if c.model.PlatformKey && status < 300 {
		c.wrote = writtenBytes(body) > 0
	}
	switch {
	case c.countsTokens() && resp.StatusCode < 300:
		if c.audio != nil {
			c.counted.Output = transcriptBytes(body) / bytesPerTokenTypical
		} else {
			c.counted.Output = writtenBytes(body) / bytesPerTokenTypical
		}
	case c.model.CountsTokens():
		// An error carries no answer to read, so what was passed on counts.
		c.counted.Output = len(out) / bytesPerTokenTypical
	}
}

// readAnswer reads a whole buffered answer, up to MaxResponseBytes. If it
// cannot read it all, it answers 502 and returns false: passing on part would
// give the client cut JSON under a 2xx and lose the usage record.
func (s *Server) readAnswer(c *call, resp *http.Response, answered time.Time) ([]byte, bool) {
	raw, err := readCapped(resp.Body, s.opts.MaxResponseBytes)
	if err == nil {
		return raw, true
	}
	c.surf.shape.writeError(c.w, http.StatusBadGateway, "server_error", "upstream_error",
		"the answer from the model's backend could not be read; try again shortly")
	c.ev.Status = http.StatusBadGateway
	c.ev.Error = "the answer from the model's backend could not be read: " + err.Error()
	c.ev.TTFT = time.Since(c.tr.start)
	c.tr.since(store.SpanRespond, c.alias, answered, "")
	return nil, false
}

// bufferedError is what the usage row says went wrong with a buffered answer
// that was read in full, or empty when nothing did.
func bufferedError(body []byte, upstream, status int) string {
	switch {
	case upstream >= 400:
		// The plane's own words: two 400s can mean very different things, and
		// only the message says which.
		return upstreamErrorMessage(body, upstream)
	case status >= 400:
		// The plane answered and the gateway could not translate it. The body
		// is somebody's completion, so it is not quoted.
		return "the backend answered, and the gateway could not translate " +
			"its answer into the shape this client asked for"
	}
	return ""
}

func setUsage(ev *store.Event, u *tokenUsage) {
	ev.InputTokens = u.InputTokens
	ev.CachedInputTokens = u.cached()
	ev.CacheWriteTokens = u.InputDetails.CacheWriteTokens
	ev.CacheWriteHourTokens = u.InputDetails.CacheWriteHourTokens
	ev.OutputTokens = u.OutputTokens
	ev.AudioMillis = u.AudioMillis
}
