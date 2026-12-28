// Package gateway is the inference data plane: it authenticates a request,
// enforces its key's guardrails, forwards it, and accounts for the cost.
package gateway

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/bespinian/keera-gateway/internal/auth"
	"github.com/bespinian/keera-gateway/internal/httpx"
	"github.com/bespinian/keera-gateway/internal/metrics"
	"github.com/bespinian/keera-gateway/internal/policy"
	"github.com/bespinian/keera-gateway/internal/ratelimit"
	"github.com/bespinian/keera-gateway/internal/store"
)

// Budgeter is the gateway's view of spend.
type Budgeter interface {
	Allow(scopes []policy.Scope, now time.Time) error
	Charge(scopes []policy.Scope, micros int64, now time.Time)
	// Tally counts tokens against daily and monthly rate limits.
	Tally(scopes []policy.Scope, meter policy.Meter, n int64, now time.Time)
	// StartRequest counts a running request against the scopes that count
	// requests. EndRequest undoes it, with the same now.
	StartRequest(scopes []policy.Scope, now time.Time)
	EndRequest(scopes []policy.Scope, now time.Time)
	// Spent reports what one budget window has been charged so far. It feeds
	// the budget headers, so a client sees a limit coming.
	Spent(t policy.ScopeType, id string, p policy.Period, now time.Time) int64
	// HoldCredit reports whether an organisation may use the deployment's
	// provider keys (prepaid, see https://docs.keera.ch/manage/billing/), and holds the most a
	// request may cost until ReleaseCredit. It returns what it held.
	HoldCredit(orgID string, micros int64) (int64, error)
	ReleaseCredit(orgID string, micros int64)
	// ChargeCredit takes a request's use of those keys from the credit.
	ChargeCredit(orgID string, micros int64)
	// ChargesPaid refuses every call of an organisation with a recurring
	// charge due that no saved card can pay.
	ChargesPaid(orgID string, now time.Time) error
}

// Limiter is the token buckets a request is decided against. They live in
// memory or in Redis; how those differ is the limiter's concern.
type Limiter interface {
	// Admit decides every requirement at once, charging the ones that take a
	// unit only if all hold. It returns the index of the first that failed,
	// or -1.
	Admit(reqs []ratelimit.Requirement, now time.Time) int
	// ChargeAll takes n units from every bucket after the fact, ignoring
	// Take. Token limits are paid this way, since their cost is known only at
	// the end.
	ChargeAll(reqs []ratelimit.Requirement, n float64, now time.Time)
	// Remaining runs on every request, so it must be cheap. Retry is asked
	// only for a refused request.
	Remaining(key string, perMinute int, now time.Time) int
	Retry(key string, perMinute int, now time.Time) time.Duration
}

// Sink receives one event per completed request.
type Sink interface {
	Record(store.Event)
	// Failing reports that the last write failed, so a billed event may be
	// lost. See unrecorded.
	Failing() bool
}

// Options tunes the data plane.
type Options struct {
	// MaxBodyBytes caps a request. Coding agents send large contexts, so it
	// is generous; it only stops a client exhausting memory.
	MaxBodyBytes int64
	// MaxResponseBytes caps a buffered upstream response, and one event of a
	// streamed one.
	MaxResponseBytes int64
	// UpstreamHeaderTimeout limits how long the inference plane may take to
	// start responding. Not the whole response: a stream can run for minutes.
	UpstreamHeaderTimeout time.Duration
	// UpstreamDeny is the addresses the gateway never connects to. Nil denies
	// nothing; the setting's default is DefaultUpstreamDeny. See egress.go.
	UpstreamDeny []netip.Prefix
	// LimitPrivate keeps every organisation from addresses inside the network,
	// except through the names in PrivateHosts. See egress.go.
	LimitPrivate bool
	PrivateHosts []string
	// PanelURL is the control panel as a developer's browser reaches it. When
	// set, a refusal says where to look.
	PanelURL string
	// ClaudeSubscriptions lets subscription keys through. Off, they are
	// refused, and so is every subscription model, which only they reach.
	ClaudeSubscriptions bool
}

// The defaults of the settings behind Options. internal/config reads them
// from here, so the environment and a zero Options agree.
const (
	DefaultMaxBodyBytes          = 32 << 20
	DefaultMaxResponseBytes      = 64 << 20
	DefaultUpstreamHeaderTimeout = 2 * time.Minute
)

const dialTimeout = 5 * time.Second

func (o *Options) setDefaults() {
	if o.MaxBodyBytes <= 0 {
		o.MaxBodyBytes = DefaultMaxBodyBytes
	}
	if o.MaxResponseBytes <= 0 {
		o.MaxResponseBytes = DefaultMaxResponseBytes
	}
	if o.UpstreamHeaderTimeout <= 0 {
		o.UpstreamHeaderTimeout = DefaultUpstreamHeaderTimeout
	}
}

// Server is the inference listener.
type Server struct {
	src     policy.Source
	budgets Budgeter
	limiter Limiter
	sink    Sink
	metrics *metrics.Registry
	client  *http.Client
	// publicClient is for a self-signed-up organisation that has not paid
	// yet. It refuses private addresses, even behind a public name.
	publicClient *http.Client
	// keyClient is for models on the deployment's key. A hosted provider may
	// send nothing until the answer is done, so it gets as long as readOnFor;
	// cutting it short would lose an answer the deployment pays for.
	keyClient *http.Client
	log       *slog.Logger
	opts      Options

	rr sync.Map // model key -> *atomic.Uint64, for round-robin over backends
	// load is what this process has seen of each destination, for latency
	// and least-busy route steps. See load.go.
	load     *loads
	patterns patternCache
	// noLogprobs names models whose backend does not serve logprobs, so
	// routers ask them for a name and gates read only the words. Models start
	// absent: a self-hosted plane serves logprobs, and finding out otherwise
	// costs one wasted request per process. See choice.go.
	noLogprobs sync.Map // model key -> struct{}
	// stopping ends when the process shuts down, which cannot wait out
	// readOnFor.
	stopping context.Context
	stop     context.CancelFunc
	// copying is the copies mirror steps are still sending.
	copying sync.WaitGroup
	// unknownFields is the usage fields of each provider already logged as
	// unknown. See noteUnknown.
	unknownFields sync.Map
}

// New builds the data plane.
func New(src policy.Source, budgets Budgeter, limiter Limiter, sink Sink,
	m *metrics.Registry, opts Options, log *slog.Logger,
) *Server {
	opts.setDefaults()
	open := newDialer(denyDial(opts.UpstreamDeny, "KEERA_UPSTREAM_DENY blocks it"))
	orgDial := open.DialContext
	if opts.LimitPrivate {
		orgDial = privateDial(open, opts.UpstreamDeny, opts.PrivateHosts)
	}
	// A limited organisation reaches only the public internet.
	public := newDialer(denyDial(append(slices.Clone(opts.UpstreamDeny), policy.InsideNetwork...),
		"this organisation can only reach public addresses until its limit is lifted")).DialContext
	stopping, stop := context.WithCancel(context.Background())
	keyClient := upstreamClient(readOnFor, open.DialContext)
	keyClient.Transport = &keyTransport{next: keyClient.Transport, metrics: m, log: log}
	return &Server{
		stopping:     stopping,
		stop:         stop,
		src:          src,
		budgets:      budgets,
		limiter:      limiter,
		sink:         sink,
		metrics:      m,
		log:          log,
		opts:         opts,
		load:         newLoads(),
		client:       upstreamClient(opts.UpstreamHeaderTimeout, orgDial),
		publicClient: upstreamClient(opts.UpstreamHeaderTimeout, public),
		keyClient:    keyClient,
	}
}

// Stop cuts off the answers still read after their client left, so their
// requests end and record what they used before the process exits.
func (s *Server) Stop() { s.stop() }

func newDialer(deny func(string, string, syscall.RawConn) error) *net.Dialer {
	return &net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second, Control: deny}
}

// upstreamClient is the client requests leave through, connecting with dial.
func upstreamClient(headerTimeout time.Duration,
	dial func(context.Context, string, string) (net.Conn, error),
) *http.Client {
	return &http.Client{
		// No client timeout: a stream may run for a long time. The request
		// context cancels it when the client leaves.
		Transport: &http.Transport{
			Proxy:               http.ProxyFromEnvironment,
			DialContext:         dial,
			MaxIdleConns:        512,
			MaxIdleConnsPerHost: 256,
			IdleConnTimeout:     90 * time.Second,
			ForceAttemptHTTP2:   true,
			// Compression would buffer, which defeats streaming.
			DisableCompression:    true,
			ResponseHeaderTimeout: headerTimeout,
		},
		// A redirect is not followed, or it would take the request and its
		// credential to an address nobody configured.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// modelClient is the client a request to m leaves through.
func (s *Server) modelClient(m policy.Model) *http.Client {
	if m.PlatformKey {
		return s.keyClient
	}
	return s.clientFor(m.Limited)
}

func (s *Server) clientFor(limited bool) *http.Client {
	if limited {
		return s.publicClient
	}
	return s.client
}

// Handler returns the inference routes. They carry httpx.InferencePrefix, so
// the handler mounts on the root mux as is and r.URL.Path stays the client's.
func (s *Server) Handler() http.Handler {
	return httpx.Middleware(s.log, s.mux())
}

// Routes are the patterns Handler serves, for the test that keeps the OpenAPI
// spec complete.
func (s *Server) Routes() []string { return s.mux().Patterns() }

func (s *Server) mux() *httpx.Mux {
	mux := httpx.NewMux()
	mux.Handle("POST "+httpx.InferencePrefix+"/v1/chat/completions", s.inference(chatSurface))
	mux.Handle("POST "+httpx.InferencePrefix+"/v1/completions", s.inference(completionSurface))
	mux.Handle("POST "+httpx.InferencePrefix+"/v1/embeddings", s.inference(embeddingSurface))
	// v1 for Jina- and vLLM-shaped clients, v2 for Cohere's. The body is the
	// same and goes on as the client sent it.
	mux.Handle("POST "+httpx.InferencePrefix+"/v1/rerank", s.inference(rerankSurface))
	mux.Handle("POST "+httpx.InferencePrefix+"/v2/rerank", s.inference(rerankSurface))
	mux.Handle("POST "+httpx.InferencePrefix+"/v1/audio/transcriptions", s.inference(transcriptionSurface))
	// OpenAI's Decisions API, for a decision model. See decision_openai.go.
	mux.Handle("POST "+httpx.InferencePrefix+"/v1/decisions", s.inference(decisionsSurface))
	// The Anthropic-shaped surface. Clients post to
	// /api/v1/messages?beta=true; the query string is not matched.
	mux.Handle("POST "+httpx.InferencePrefix+"/v1/messages", s.inference(messagesSurface))
	mux.HandleFunc("POST "+httpx.InferencePrefix+"/v1/messages/count_tokens", s.countTokens)
	mux.Handle("POST "+httpx.InferencePrefix+"/v1/responses", s.inference(responsesSurface))
	// See mcp.go.
	mux.HandleFunc("POST "+httpx.InferencePrefix+"/mcp/{alias}", s.mcpPost)
	mux.HandleFunc("GET "+httpx.InferencePrefix+"/mcp/{alias}", s.mcpForward)
	mux.HandleFunc("DELETE "+httpx.InferencePrefix+"/mcp/{alias}", s.mcpForward)
	mux.HandleFunc("GET "+httpx.InferencePrefix+"/v1/models", s.listModels)
	// The rest of the path, because an alias may hold a slash, as in
	// "anthropic/claude-sonnet-4-5", and not every client escapes it.
	mux.HandleFunc("GET "+httpx.InferencePrefix+"/v1/models/{alias...}", s.getModel)
	// A warm-up probe some Anthropic-shaped clients send, appending
	// /api/hello to a base URL already ending in /api. Answering it keeps a
	// pointless 404 out of the access log.
	mux.HandleFunc("HEAD "+httpx.InferencePrefix+"/api/hello", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	// Clients parse JSON errors. Go's own 404 and 405 are plain text, which
	// an editor shows as a blank failure.
	mux.HandleFunc(httpx.InferencePrefix+"/", notFound(mux))
	return mux
}

// notFound answers a request no route serves. It is nearly always a base URL
// set wrong or the wrong method, so the message says how to put it right.
func notFound(mux *httpx.Mux) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var takes []string
		for _, m := range routeMethods(mux) {
			probe := &http.Request{Method: m, URL: r.URL, Host: r.Host}
			// A GET route also answers HEAD, so only a route of the method
			// itself counts.
			if _, p := mux.Handler(probe); m != r.Method && strings.HasPrefix(p, m+" ") {
				takes = append(takes, m)
			}
		}
		if len(takes) > 0 {
			httpx.WriteNotFound(w, "not_found", r.URL.Path+" takes "+orList(takes)+", not "+r.Method+
				"; see https://docs.keera.ch/use/api/")
			return
		}
		httpx.WriteNotFound(w, "not_found", "the inference API has no route "+r.Method+" "+r.URL.Path+
			"; see https://docs.keera.ch/use/api/ for the routes")
	}
}

// routeMethods is every method a route of mux is registered for, in the order
// HTTP lists them.
func routeMethods(mux *httpx.Mux) []string {
	var out []string
	for _, p := range mux.Patterns() {
		if m, _, ok := strings.Cut(p, " "); ok && !slices.Contains(out, m) {
			out = append(out, m)
		}
	}
	order := []string{
		http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut,
		http.MethodPatch, http.MethodDelete,
	}
	slices.SortFunc(out, func(a, b string) int {
		return cmp.Compare(uint(slices.Index(order, a)), uint(slices.Index(order, b)))
	})
	return out
}

// orList joins words as "a, b or c".
func orList(words []string) string {
	if len(words) < 2 {
		return strings.Join(words, "")
	}
	return strings.Join(words[:len(words)-1], ", ") + " or " + words[len(words)-1]
}

// authenticate resolves the presented key, answering errors in the caller's
// shape. KeyHeader is read first, because then Authorization carries the
// caller's Claude sign-in. See subscription.go.
func (s *Server) authenticate(w http.ResponseWriter, r *http.Request, sh shape) (*policy.Resolved, bool) {
	presented := strings.TrimSpace(r.Header.Get(KeyHeader))
	inHeader := presented != ""
	var err error
	switch {
	case inHeader:
	case claudeSignIn(r):
		// Claude Code signed in to a Claude plan, pointed here without a
		// Keera key.
		msg := "this request carries a Claude sign-in but no Keera key; to use Claude Code " +
			"through Keera Gateway, " + connectHint
		if !s.opts.ClaudeSubscriptions {
			msg = "this request carries a Claude sign-in, and " + subscriptionsOff +
				"; to use a Keera key instead, run `keera connect claude-code`"
		}
		sh.writeError(w, http.StatusUnauthorized, "invalid_request_error", "missing_api_key", msg)
		return nil, false
	default:
		presented, err = auth.FromHeader(r.Header.Get("Authorization"))
		if err != nil {
			// Some clients send the key as X-Api-Key instead of a bearer
			// token, depending on a setting.
			if k := strings.TrimSpace(r.Header.Get("X-Api-Key")); k != "" {
				presented, err = k, nil
			}
		}
	}
	if err != nil {
		sh.writeError(w, http.StatusUnauthorized, "invalid_request_error", "missing_api_key",
			"no API key was provided; send it as 'Authorization: Bearer <key>' "+
				"or as the 'x-api-key' header")
		return nil, false
	}
	res, err := s.src.Resolve(r.Context(), presented)
	switch {
	case err == nil && res.Key.Subscription() && !s.opts.ClaudeSubscriptions:
		sh.writeError(w, http.StatusForbidden, "permission_error", "subscriptions_off",
			"this is a subscription key, and "+subscriptionsOff)
		return nil, false
	case err == nil && res.Key.Subscription() && !inHeader:
		// Without the header, Authorization holds this key, so there is no
		// Claude sign-in to forward.
		sh.writeError(w, http.StatusUnauthorized, "invalid_request_error", "subscription_key",
			"this is a subscription key, for Claude Code signed in to a Claude plan; it goes "+
				"in the "+KeyHeader+" header, and the sign-in in Authorization. To set Claude "+
				"Code up, "+connectHint)
		return nil, false
	case err == nil:
		return res, true
	// A pending key has no secret, so no presented one can be it.
	case errors.Is(err, policy.ErrUnknownKey), errors.Is(err, policy.ErrKeyPending):
		sh.writeError(w, http.StatusUnauthorized, "invalid_request_error", "invalid_api_key",
			"the API key provided is not valid")
	case errors.Is(err, policy.ErrKeyRevoked):
		// Revoked and expired look the same to the developer, so both say
		// what to do next.
		sh.writeError(w, http.StatusUnauthorized, "invalid_request_error", "revoked_api_key",
			s.advise("this API key has been revoked; ask an administrator of your "+
				"organisation to create a new one"))
	case errors.Is(err, policy.ErrKeyExpired):
		sh.writeError(w, http.StatusUnauthorized, "invalid_request_error", "expired_api_key",
			s.expiredKey())
	case errors.Is(err, context.Canceled):
		return nil, false
	default:
		s.log.Error("resolving key failed", "error", err,
			httpx.LogIDs(r.Context()))
		sh.writeError(w, http.StatusServiceUnavailable, "server_error", "control_plane_unavailable",
			"the gateway cannot check API keys right now; try again in a moment")
	}
	return nil, false
}

// inference builds the handler for one API surface.
func (s *Server) inference(surf surface) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Started before the key is resolved, so the recorded latency matches
		// what the developer measured.
		tr := newTrace()
		res, ok := s.authenticate(w, r, surf.shape)
		if !ok {
			return
		}
		tr.since(store.SpanAuth, "", tr.start, "")
		s.serve(w, r, res, surf, tr)
	}
}

// ServeChat forwards one chat completion for a key the caller did not
// present: the panel's playground, which names a key by id. It goes through
// the same limits, budgets and billing as that key's own requests.
func (s *Server) ServeChat(w http.ResponseWriter, r *http.Request, res *policy.Resolved) {
	// No auth span: the control plane authorised this caller, not this handler.
	s.serve(w, r, res, chatSurface, newTrace())
}
