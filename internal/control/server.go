// Package control is Keera Gateway's control plane: the tenancy, guardrails and
// reporting API that the web panel and the CLI use, its sign-in flow, and the
// panel itself.
//
// The inference API and the control API never share a route: editors reach the
// one, and the other decides what they may do.
package control

import (
	"cmp"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/bespinian/keera-gateway/internal/auth"
	"github.com/bespinian/keera-gateway/internal/authn"
	"github.com/bespinian/keera-gateway/internal/catalog"
	"github.com/bespinian/keera-gateway/internal/gateway"
	"github.com/bespinian/keera-gateway/internal/httpx"
	"github.com/bespinian/keera-gateway/internal/metrics"
	"github.com/bespinian/keera-gateway/internal/openapi"
	"github.com/bespinian/keera-gateway/internal/policy"
	"github.com/bespinian/keera-gateway/internal/ratelimit"
	"github.com/bespinian/keera-gateway/internal/registry"
	"github.com/bespinian/keera-gateway/internal/secret"
	"github.com/bespinian/keera-gateway/internal/store"
	"github.com/bespinian/keera-gateway/internal/usage"
	"github.com/bespinian/keera-gateway/internal/webui"
)

type Options struct {
	// OperatorKey is the credential for automation, and the way in before there
	// are users. Empty means there is none.
	OperatorKey string
	// MetricsToken reads /metrics and nothing else, so a scrape configuration
	// does not need the operator key. Empty leaves /metrics to operators.
	MetricsToken string
	// Secrets seals the credentials of hosted models, MCP servers and endpoint
	// filters.
	Secrets *secret.Box
	// Providers are the identity providers, in the order the sign-in screen
	// shows them. With none and no passkeys, only the operator key can sign in.
	Providers authn.Providers
	// Passkeys is this gateway as WebAuthn sees it. Nil means passkeys are
	// off.
	Passkeys *authn.RelyingParty
	// TrustedProxies are the proxies whose X-Forwarded-For says where a
	// request came from. See clientIP.
	TrustedProxies []netip.Prefix
	// ServeUI serves the control panel from this listener's root.
	ServeUI       bool
	SecureCookies bool
	// PublicURL is this gateway as a browser sees it, and the origin in the
	// client configurations the panel hands out. Empty falls back to the
	// request's Host header.
	PublicURL string
	// ChatURL is Keera Chat's origin. A sign-in may hand over to its
	// callback as well as to a loopback port. Empty allows only loopback.
	ChatURL string
	// AgentsURL is Keera Agents' origin, handed sign-ins as Keera Chat is.
	AgentsURL string
	// AgentsServiceKey opens the routes under /control/v1/service to Keera
	// Agents' server. Empty turns them off. See agents.go.
	AgentsServiceKey string
	// Gateway is the data plane the playground and the checks send through.
	Gateway *gateway.Server
	// SessionGap is how long an agent conversation may go quiet before the
	// next request starts a new task. Zero is store.DefaultSessionGap.
	SessionGap time.Duration
	// Template is what every new organisation starts with, from
	// KEERA_MODELS_FILE.
	Template store.OrgTemplate
	// Platform is the deployment's own provider keys. A model they cover
	// takes no key of its own, and is billed.
	Platform catalog.Platform
	// GatewayFee is the price per million tokens, in micros, on every other
	// model. Zero leaves them free.
	GatewayFee int64
	// Payments takes payments for those keys and the fee in advance. Nil
	// means organisations do not pay in advance.
	Payments *Payments
	// ClaudeSubscriptions allows subscription models and keys. Off, neither
	// can be created, and the gateway refuses the ones already there.
	ClaudeSubscriptions bool
}

// handler is a route that has already been authenticated.
type handler func(http.ResponseWriter, *http.Request, *authn.Principal)

type Server struct {
	st       *store.Store
	reg      *registry.Registry
	metrics  *metrics.Registry
	recorder *usage.Recorder
	opts     Options
	log      *slog.Logger

	operatorKey  secretHash
	metricsToken secretHash
	// serviceKey is Keera Agents' service key.
	serviceKey secretHash

	// signIn throttles some unauthenticated routes per client address, and
	// password sign-ins per account. It is in memory, so each replica counts on
	// its own.
	signIn *ratelimit.Limiter

	// feed tells every open request stream that the usage log has grown.
	// Run drives it.
	feed *requestFeed

	// routes are the authenticated routes Handler registered, so a test can
	// make sure each one keeps a tenant out of another's data.
	routes []string
}

func New(st *store.Store, reg *registry.Registry, m *metrics.Registry, rec *usage.Recorder,
	opts Options, log *slog.Logger,
) *Server {
	opts.SessionGap = cmp.Or(opts.SessionGap, store.DefaultSessionGap)
	s := &Server{
		st: st, reg: reg, metrics: m, recorder: rec,
		operatorKey:  newSecretHash(opts.OperatorKey),
		metricsToken: newSecretHash(opts.MetricsToken),
		serviceKey:   newSecretHash(opts.AgentsServiceKey),
		signIn:       ratelimit.New(),
		feed:         newRequestFeed(),
		log:          log,
	}
	// Only the hashes are kept.
	opts.OperatorKey, opts.MetricsToken, opts.AgentsServiceKey = "", "", ""
	s.opts = opts
	return s
}

// Sweep bounds the memory the sign-in throttle holds: one bucket per address
// and per account that has tried to sign in.
func (s *Server) Sweep(now time.Time) { s.signIn.Sweep(BucketIdle, now) }

// Handler returns the root handler: the control routes, the probes and, if
// enabled, the panel. The inference plane is mounted in front of it, under
// httpx.InferencePrefix.
//
// /healthz, /readyz and /metrics stay at the root, where orchestrators and
// scrapers look.
func (s *Server) Handler() http.Handler {
	// Only the control plane is compressed. The inference plane streams
	// tokens, which must not wait in a buffer.
	return httpx.Middleware(s.log, httpx.Compress(s.mux()))
}

// Routes are the patterns Handler serves, for the test that keeps the OpenAPI
// spec complete.
func (s *Server) Routes() []string { return s.mux().Patterns() }

func (s *Server) mux() *httpx.Mux {
	mux := httpx.NewMux()
	// route registers an authenticated route. pattern is "METHOD /path", under
	// httpx.ControlPrefix.
	s.routes = nil
	route := func(pattern string, h handler) {
		s.routes = append(s.routes, pattern)
		method, path, _ := strings.Cut(pattern, " ")
		mux.Handle(method+" "+httpx.ControlPrefix+path, s.authenticated(h))
	}

	// Unauthenticated: liveness and readiness are for the orchestrator.
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"status": "ok"})
	})
	mux.HandleFunc("GET /readyz", s.ready)
	mux.HandleFunc("GET /metrics", s.metricsRoute)
	// What every route takes and answers, for generating a client.
	mux.Handle("GET "+openapi.YAMLPath, openapi.YAML())
	mux.Handle("GET "+openapi.JSONPath, openapi.JSON())

	// The sign-in flow. Nobody is signed in yet, so these routes are throttled
	// per address. /auth/config only reads, so it is not.
	mux.HandleFunc("GET "+httpx.ControlPrefix+"/auth/config", s.authConfig)
	// public registers a sign-in route like route does, throttled instead of
	// authenticated.
	public := func(pattern, name string, rpm int, h http.HandlerFunc) {
		method, path, _ := strings.Cut(pattern, " ")
		mux.Handle(method+" "+httpx.ControlPrefix+path, s.throttle(name, rpm, signInThrottled, h))
	}
	public("GET /auth/login", "login", flowRPM, s.login)
	public("GET /auth/callback", "callback", flowRPM, s.callback)
	public("POST /auth/local", "local", signInRPM, s.localLogin)
	// The last step of `keera login`: a one-time code redeemed for a token.
	public("POST /auth/cli/token", "cli_token", signInRPM, s.cliToken)
	// A username and password, for an LDAP directory.
	public("POST /auth/password", "password", signInRPM, s.passwordSignIn)
	// Passkeys: signing in, and adding the first one from a set-up link.
	public("POST /auth/passkey/options", "passkey_options", flowRPM,
		s.withPasskeysSignedOut(s.passkeySignInOptions))
	public("POST /auth/passkey/sign-in", "passkey_sign_in", signInRPM,
		s.withPasskeysSignedOut(s.passkeySignIn))
	public("POST /auth/passkey/setup/options", "passkey_setup_options", signInRPM,
		s.withPasskeysSignedOut(s.passkeySetupOptions))
	public("POST /auth/passkey/setup", "passkey_setup", signInRPM,
		s.withPasskeysSignedOut(s.passkeySetup))
	// The sign-up screen, after a sign-in that matched no organisation.
	public("GET /auth/signup", "signup_info", signInRPM, s.signupInfo)
	public("POST /auth/signup", "signup", signInRPM, s.completeSignup)
	// PostFinance Checkout saying a transaction changed. It proves nothing, so
	// it is only a reason to read the transaction back; see payments.go.
	mux.Handle("POST "+httpx.ControlPrefix+"/billing/postfinance",
		s.throttle("postfinance", webhookRPM, "too many webhook calls from this address",
			s.postFinanceWebhook))
	route("POST /auth/logout", s.logout)

	route("GET /v1/me", s.me)
	// Moves the caller's sign-in to another organisation they are in.
	route("POST /v1/me/org", s.switchOrg)
	// The one read shaped for the developer: their own keys, limits and
	// refusals.
	route("GET /v1/access", s.access)

	route("POST /v1/orgs", s.createOrg)
	route("GET /v1/orgs", s.listOrgs)
	route("PATCH /v1/orgs/{id}", s.updateOrg)
	route("DELETE /v1/orgs/{id}", s.deleteOrg)

	route("POST /v1/projects", s.createProject)
	route("GET /v1/projects", s.listProjects)
	route("PATCH /v1/projects/{id}", s.updateProject)
	route("DELETE /v1/projects/{id}", s.deleteProject)

	route("POST /v1/users", s.addUser)
	route("GET /v1/users", s.listUsers)
	route("PATCH /v1/users/{id}", s.updateUser)
	route("POST /v1/users/{id}/disable", s.disableUser)
	route("POST /v1/users/{id}/enable", s.enableUser)
	route("POST /v1/users/{id}/passkey-link", s.withPasskeys(s.issuePasskeyLinkRoute))

	route("GET /v1/passkeys", s.withPasskeys(s.listPasskeys))
	route("POST /v1/passkeys/options", s.withPasskeys(s.ownPasskeyOptions))
	route("POST /v1/passkeys", s.withPasskeys(s.addOwnPasskey))
	route("DELETE /v1/passkeys/{id}", s.withPasskeys(s.deletePasskey))

	route("POST /v1/keys", s.createKey)
	route("GET /v1/keys", s.listKeys)
	route("PATCH /v1/keys/{id}", s.renameKey)
	route("DELETE /v1/keys/{id}", s.revokeKey)
	route("POST /v1/keys/{id}/rotate", s.rotateKey)
	route("POST /v1/keys/{id}/activate", s.activateKey)

	// An organisation's keys to this API, for its own applications.
	route("POST /v1/control-keys", s.createControlKey)
	route("GET /v1/control-keys", s.listControlKeys)
	route("PATCH /v1/control-keys/{id}", s.renameControlKey)
	route("DELETE /v1/control-keys/{id}", s.revokeControlKey)
	route("POST /v1/control-keys/{id}/rotate", s.rotateControlKey)

	route("GET /v1/guardrails/{scope}/{id}", s.getGuardrails)
	route("GET /v1/guardrails/{scope}/{id}/effective", s.effectiveGuardrails)
	route("PUT /v1/guardrails/{scope}/{id}", s.putGuardrails)

	route("GET /v1/filters", s.listFilters)
	route("PUT /v1/filters/{alias}", s.putFilter)
	route("DELETE /v1/filters/{alias}", s.deleteFilter)
	route("POST /v1/filters/{alias}/check", s.checkFilter)
	route("POST /v1/filters/{alias}/try", s.tryFilter)
	route("GET /v1/filters/{alias}/report", s.filterReport)

	route("GET /v1/routers", s.listRouters)
	route("PUT /v1/routers/{alias}", s.putRouter)
	route("DELETE /v1/routers/{alias}", s.deleteRouter)
	route("POST /v1/routers/{alias}/check", s.checkRouter)
	route("POST /v1/routers/{alias}/try", s.tryRouter)
	route("GET /v1/routers/{alias}/report", s.routerReport)

	route("GET /v1/models", s.listModels)
	route("GET /v1/providers", s.listProviders)
	route("PUT /v1/models/{alias}", s.putModel)
	route("DELETE /v1/models/{alias}", s.deleteModel)
	route("POST /v1/models/{alias}/check", s.checkModel)

	// Backends added beside the built-in providers, which may keep a model for
	// each one they list.
	route("GET /v1/custom-providers", s.listCustomProviders)
	route("PUT /v1/custom-providers/{name}", s.putCustomProvider)
	route("DELETE /v1/custom-providers/{name}", s.deleteCustomProvider)
	route("POST /v1/custom-providers/{name}/read", s.readCustomProviderNow)

	route("GET /v1/mcp-servers", s.listMCPServers)
	route("PUT /v1/mcp-servers/{alias}", s.putMCPServer)
	route("DELETE /v1/mcp-servers/{alias}", s.deleteMCPServer)
	route("GET /v1/tool-calls", s.toolCalls)

	route("POST /v1/playground/chat", s.playgroundChat)

	// What a developer puts into their editor. Read by the panel and by
	// `keera connect`.
	route("GET /v1/connect", s.listConnect)
	route("POST /v1/connect/render", s.renderConnect)

	route("GET /v1/diagnostics", s.diagnostics)
	route("GET /v1/setup", s.setup)
	route("GET /v1/overview", s.overview)
	route("GET /v1/map", s.trafficMap)
	route("GET /v1/usage", s.usage)
	route("GET /v1/billing", s.billing)
	// Credit paid in advance for the deployment's provider keys.
	route("GET /v1/billing/account", s.creditAccount)
	route("PATCH /v1/billing/account", s.updateCreditAccount)
	route("DELETE /v1/billing/account/card", s.forgetCard)
	route("POST /v1/billing/topups", s.createTopUp)
	route("GET /v1/billing/payments", s.listPayments)
	route("GET /v1/billing/payments/{id}/receipt", s.paymentReceipt)
	route("POST /v1/billing/grants", s.grantCredit)
	route("GET /v1/billing/charges", s.listCharges)
	route("POST /v1/billing/charges", s.createCharge)
	route("DELETE /v1/billing/charges/{id}", s.deleteCharge)
	route("POST /v1/billing/charges/{id}/pay", s.payCharge)
	route("GET /v1/audit", s.audit)
	route("GET /v1/requests", s.requests)
	// The request log grouped into tasks. A session is named by the id of any
	// request in it.
	route("GET /v1/sessions", s.sessions)
	route("GET /v1/sessions/{id}", s.session)
	// The request log as it is written. It takes the same query as
	// /v1/requests, so what arrives live matches what a reload shows.
	route("GET /v1/requests/stream", s.requestStream)

	// Keera Agents' server, with its service key and nothing else. See
	// agents.go.
	service := func(pattern string, h handler) {
		s.routes = append(s.routes, pattern)
		method, path, _ := strings.Cut(pattern, " ")
		mux.Handle(method+" "+httpx.ControlPrefix+path, s.serviceAuthenticated(h))
	}
	service("POST /v1/service/keys", s.serviceCreateKey)
	service("DELETE /v1/service/keys/{id}", s.serviceRevokeKey)
	service("GET /v1/service/users", s.serviceUser)
	service("GET /v1/service/catalog", s.serviceCatalog)
	// Keera Agents' machines, billed here. See agents_billing.go.
	service("GET /v1/service/billing", s.serviceBilling)
	service("POST /v1/service/billing/lines", s.serviceBillingLines)

	// Everything under the control prefix is the API. Without this, a typo in
	// a path would fall through to the panel and answer HTML with a 200.
	mux.HandleFunc(httpx.ControlPrefix+"/", func(w http.ResponseWriter, r *http.Request) {
		missing(w, "the control API has no route "+r.Method+" "+r.URL.Path)
	})
	if s.opts.ServeUI {
		mux.Handle("/", webui.Handler())
	}
	return mux
}

func (s *Server) authenticated(next handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, err := s.principal(r)
		if err != nil {
			unauthorized(w, "unauthenticated",
				"sign in, or send a control key or the operator key as "+
					"'Authorization: Bearer <key>'; an API key only works on the inference API")
			return
		}
		s.withPrincipal(w, r, p, next)
	})
}

// withPrincipal applies the checks that depend on how the caller signed in,
// then runs the route.
func (s *Server) withPrincipal(w http.ResponseWriter, r *http.Request,
	p *authn.Principal, next handler,
) {
	// Another site can make a browser send its cookie, but not a header. Only
	// sessions ride on a cookie, so only they need the CSRF token.
	if p.Via == authn.MethodSession && !safeMethod(r.Method) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-CSRF-Token")), []byte(p.CSRF)) != 1 {
			httpx.WriteError(w, http.StatusForbidden, "permission_error", "csrf",
				"this request is missing its CSRF token; reload the page and try again")
			return
		}
	}
	// One check here rather than one per handler: a view-only key reads what
	// an administrator reads, so every handler would otherwise let it write.
	if p.ReadOnly() && !safeMethod(r.Method) {
		httpx.WriteError(w, http.StatusForbidden, "permission_error", "read_only",
			"this control key is view only, so it can only send GET requests; "+
				"an administrator can create one with the admin or member role")
		return
	}
	next(w, r, p)
}

// warnUnlessDone logs a failure of background work, unless ctx ended: then
// the failure is only the shutdown, or the reader leaving.
func (s *Server) warnUnlessDone(ctx context.Context, msg string, args ...any) {
	if ctx.Err() == nil {
		s.log.Warn(msg, args...)
	}
}

func safeMethod(m string) bool {
	return m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions
}

// The rates the sign-in routes are held to, per client address. Far above
// what a person signing in needs, far below what a script can do.
const (
	signInRPM = 10
	flowRPM   = 30
	// webhookRPM is far above what one payment provider sends.
	webhookRPM = 600
)

// BucketIdle is how long a rate-limit bucket outlives its last use. The
// gateway's limiter sweeps with it too.
const BucketIdle = 10 * time.Minute

const signInThrottled = "too many sign-in attempts from this address; wait a moment and try again"

// throttle limits one unauthenticated route per client address, answering msg
// once over. Without it, anyone could guess the operator key on
// POST /auth/local, or fill the login flow table on GET /auth/login. It is a
// brake, not a security boundary: many people can share an address and one
// person can use many, so the rates are generous.
func (s *Server) throttle(name string, perMinute int, msg string,
	next http.HandlerFunc,
) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := name + "|" + clientIP(r, s.opts.TrustedProxies)
		now := time.Now()
		if !s.signIn.Allow(key, perMinute, now) {
			tooMany(w, s.signIn.Retry(key, perMinute, now), msg)
			return
		}
		next(w, r)
	})
}

// principal identifies the caller. The operator key wins over a session, so a
// browser session cannot narrow what an automated call does.
//
// A bearer token is only looked up as a CLI token or a control key when it
// has that prefix, so a stray API key costs a string comparison and not a
// query.
func (s *Server) principal(r *http.Request) (*authn.Principal, error) {
	if presented, err := auth.FromHeader(r.Header.Get("Authorization")); err == nil {
		if s.operatorKey.matches(presented) {
			return &authn.Principal{Via: authn.MethodOperatorKey, Role: authn.RoleOperator}, nil
		}
		if strings.HasPrefix(presented, authn.CLITokenPrefix) {
			return s.cliPrincipal(r, presented)
		}
		if strings.HasPrefix(presented, authn.ControlKeyPrefix) {
			return s.controlKeyPrincipal(r, presented)
		}
		return nil, authn.ErrUnauthenticated
	}
	return s.sessionPrincipal(r)
}

// secretHash is a configured secret, kept only as its hash. Comparing hashes
// takes the same time whatever the length of what is presented.
type secretHash struct {
	sum [32]byte
	set bool
}

func newSecretHash(secret string) secretHash {
	return secretHash{sum: sha256.Sum256([]byte(secret)), set: secret != ""}
}

// hex is the secret's hash, to keep and compare without the secret.
func (h secretHash) hex() string { return hex.EncodeToString(h.sum[:]) }

// matches is false while no secret is set: otherwise an empty one would accept
// sha256(""), which anyone can send.
func (h secretHash) matches(presented string) bool {
	got := sha256.Sum256([]byte(presented))
	return h.set && subtle.ConstantTimeCompare(got[:], h.sum[:]) == 1
}

func missing(w http.ResponseWriter, msg string) {
	httpx.WriteError(w, http.StatusNotFound, "invalid_request_error", "not_found", msg)
}

func forbid(w http.ResponseWriter, msg string) {
	httpx.WriteError(w, http.StatusForbidden, "permission_error", "forbidden", msg)
}

// refusalText drops the "authn: not permitted: " prefix of a wrapped
// authn.ErrForbidden, which is for logs and errors.Is, not for the person.
func refusalText(err error) string {
	return strings.TrimPrefix(err.Error(), authn.ErrForbidden.Error()+": ")
}

// operatorOnly refuses anyone but an operator. what finishes "only an
// operator can".
func operatorOnly(w http.ResponseWriter, p *authn.Principal, what string) bool {
	if !p.Unrestricted() {
		forbid(w, "only an operator can "+what)
		return false
	}
	return true
}

// forbidden is a refusal the person can act on, as opposed to a failure of
// the gateway. refuse answers it with 403, and any other error with 400.
type forbidden string

func (f forbidden) Error() string { return string(f) }

// refuse answers a request that a check without side effects turned down.
func refuse(w http.ResponseWriter, err error) {
	if _, ok := errors.AsType[forbidden](err); ok {
		forbid(w, err.Error())
		return
	}
	badRequest(w, err.Error())
}

func unauthorized(w http.ResponseWriter, code, msg string) {
	httpx.WriteError(w, http.StatusUnauthorized, "invalid_request_error", code, msg)
}

func tooMany(w http.ResponseWriter, retry time.Duration, msg string) {
	if retry > 0 {
		httpx.SetRetryAfter(w, retry)
	}
	httpx.WriteError(w, http.StatusTooManyRequests, "rate_limit_error", "rate_limit_exceeded", msg)
}

func badRequest(w http.ResponseWriter, msg string) {
	badRequestCode(w, "", msg)
}

// badRequestCode is badRequest with a code a client can act on.
func badRequestCode(w http.ResponseWriter, code, msg string) {
	httpx.WriteError(w, http.StatusBadRequest, "invalid_request_error", code, msg)
}

func conflict(w http.ResponseWriter, code, msg string) {
	httpx.WriteError(w, http.StatusConflict, "invalid_request_error", code, msg)
}

// switchedOff refuses a route for a feature this deployment has turned off.
// Its code ends in _disabled.
func switchedOff(w http.ResponseWriter, code, msg string) {
	httpx.WriteError(w, http.StatusNotImplemented, "invalid_request_error", code, msg)
}

// subscriptionsAllowed refuses a subscription model or key while the
// deployment does not take Claude subscriptions, and reports whether to go on.
func (s *Server) subscriptionsAllowed(w http.ResponseWriter, subscription bool) bool {
	if subscription && !s.opts.ClaudeSubscriptions {
		switchedOff(w, "subscriptions_disabled", "this deployment does not take Claude "+
			"subscriptions; its operator turns them on with KEERA_CLAUDE_SUBSCRIPTIONS")
		return false
	}
	return true
}

// allowInOrg puts a new model or router on its organisation's allow-list, if
// there is one, so every client leaves it usable rather than refused.
func (s *Server) allowInOrg(r *http.Request, p *authn.Principal, orgID, alias string) error {
	allowed, err := s.st.AllowInOrg(r.Context(), orgID, alias)
	if allowed {
		s.auditf(r, p, orgID, "guardrail.allow_model", string(policy.ScopeOrg), orgID, alias)
	}
	return err
}

// readJSON answers why it could not decode the body, and returns false.
func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := httpx.ReadJSON(r, v); err != nil {
		refuseBody(w, err)
		return false
	}
	return true
}

// refuseBody answers a body httpx.ReadJSON could not decode, in the decoder's
// own words, such as a misspelt field. A body over the limit is 413, as on the
// gateway.
func refuseBody(w http.ResponseWriter, err error) {
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		httpx.WriteError(w, http.StatusRequestEntityTooLarge, "invalid_request_error",
			"request_too_large", fmt.Sprintf("the request body is larger than %d MiB", httpx.MaxJSONBody>>20))
		return
	}
	badRequest(w, err.Error())
}

// writeOrg is the organisation the store holds a write by p to: any for an
// unrestricted caller, and otherwise their own. It is a second check behind
// the handler's, which a handler that forgets its own cannot get past.
func writeOrg(p *authn.Principal) string {
	if p.Unrestricted() {
		return store.AnyOrg
	}
	return p.OrgID
}

// scopeOrg resolves the organisation a request applies to. A caller who names
// an organisation that is not theirs is refused, not silently redirected.
func (s *Server) scopeOrg(w http.ResponseWriter, p *authn.Principal, requested string) (string, bool) {
	orgID, err := p.ScopeOrg(requested)
	if err != nil {
		forbid(w, refusalText(err))
		return "", false
	}
	return orgID, true
}

// orgRequired is what an operator looking at every organisation at once is
// told by a route that needs one.
const orgRequired = "choose an organisation: pass org_id, or run 'keera org switch' first"

// requireOrg is scopeOrg for a route that needs exactly one organisation.
func (s *Server) requireOrg(w http.ResponseWriter, p *authn.Principal, requested string) (string, bool) {
	orgID, ok := s.scopeOrg(w, p, requested)
	if !ok {
		return "", false
	}
	if orgID == "" {
		needOrg(w, orgRequired)
		return "", false
	}
	return orgID, true
}

func needOrg(w http.ResponseWriter, msg string) {
	badRequestCode(w, "org_required", msg)
}

// queryScope is scopeOrg for the organisation named in ?org_id.
func (s *Server) queryScope(w http.ResponseWriter, r *http.Request, p *authn.Principal) (string, bool) {
	return s.scopeOrg(w, p, r.URL.Query().Get("org_id"))
}

// queryOrg is requireOrg for the organisation named in ?org_id.
func (s *Server) queryOrg(w http.ResponseWriter, r *http.Request, p *authn.Principal) (string, bool) {
	return s.requireOrg(w, p, r.URL.Query().Get("org_id"))
}

// adminOrg is queryOrg for a request that changes something of the
// organisation's. An administrator who names none changes their own.
func (s *Server) adminOrg(w http.ResponseWriter, r *http.Request, p *authn.Principal) (string, bool) {
	return s.orgToAdmin(w, p, r.URL.Query().Get("org_id"))
}

// orgToAdmin is adminOrg for an organisation named in the body.
func (s *Server) orgToAdmin(w http.ResponseWriter, p *authn.Principal, requested string) (string, bool) {
	orgID, ok := s.requireOrg(w, p, requested)
	return orgID, ok && s.requireOrgAdmin(w, p, orgID)
}

func (s *Server) requireOrgAdmin(w http.ResponseWriter, p *authn.Principal, orgID string) bool {
	if !p.CanAdminOrg(orgID) {
		forbid(w, "only an administrator of this organisation can do that")
		return false
	}
	return true
}

// requireAdmin refuses a caller who administers no organisation. It comes
// before a read, so a member cannot probe what exists; which organisation is
// checked after.
func (s *Server) requireAdmin(w http.ResponseWriter, p *authn.Principal) bool {
	return s.requireOrgAdmin(w, p, p.OrgID)
}

// requireOwnerRead checks the caller may read the tenant owning a thing named
// by its id. Another tenant's thing answers 404, not 403, so ids cannot be
// probed.
func (s *Server) requireOwnerRead(w http.ResponseWriter, p *authn.Principal, owner string) bool {
	if !p.CanReadOrg(owner) {
		s.fail(w, store.ErrNotFound)
		return false
	}
	return true
}

// requireOwnerAdmin is requireOrgAdmin for a thing named by its id, with the
// same 404 as requireOwnerRead.
func (s *Server) requireOwnerAdmin(w http.ResponseWriter, p *authn.Principal, owner string) bool {
	return s.requireOwnerRead(w, p, owner) && s.requireOrgAdmin(w, p, owner)
}

func queryWindow(w http.ResponseWriter, q url.Values) (from, to time.Time, ok bool) {
	from, to, err := timeRange(q.Get("from"), q.Get("to"), q.Get("since"))
	if err != nil {
		badRequest(w, err.Error())
		return from, to, false
	}
	return from, to, true
}

// ready is unauthenticated, so it gives a verdict and not a reason: a driver
// error names the database host and user. The reason goes to the log.
func (s *Server) ready(w http.ResponseWriter, r *http.Request) {
	if err := s.st.Ping(r.Context()); err != nil {
		s.log.Error("readiness check failed", "error", err,
			"request_id", httpx.RequestID(r.Context()))
		httpx.WriteJSON(w, http.StatusServiceUnavailable, map[string]any{
			"status": "degraded", "database": "unavailable",
		})
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"status":        "ok",
		"usage_written": s.recorder.Written(),
		"usage_dropped": s.recorder.Dropped(),
	})
}

// metricsRoute serves the Prometheus exposition. It is operator-only because
// metrics are labelled by organisation. The scrape token can read it too.
func (s *Server) metricsRoute(w http.ResponseWriter, r *http.Request) {
	if presented, err := auth.FromHeader(r.Header.Get("Authorization")); err == nil &&
		s.metricsToken.matches(presented) {
		s.writeMetrics(w)
		return
	}
	// A wrong scrape token gets the ordinary refusal, so the answer does not
	// say which kind of credential was sent.
	s.authenticated(s.serveMetrics).ServeHTTP(w, r)
}

func (s *Server) serveMetrics(w http.ResponseWriter, _ *http.Request, p *authn.Principal) {
	if !p.Unrestricted() {
		forbid(w, "metrics span every organisation; only an operator can read them")
		return
	}
	s.writeMetrics(w)
}

func (s *Server) writeMetrics(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	s.metrics.Write(w)
}

// changed tells every gateway replica to drop what it cached of one
// organisation. The local registry is cleared directly, so a single process
// does not wait for its own notification.
func (s *Server) changed(r *http.Request, orgID string) {
	s.announce(r.Context(), registry.OrgChange(orgID))
}

// keyChanged is changed for a change to one key only.
func (s *Server) keyChanged(r *http.Request, keyID string) {
	s.announce(r.Context(), registry.KeyChange(keyID))
}

// announce is changed for a caller without a request.
func (s *Server) announce(ctx context.Context, c registry.Change) {
	s.reg.Forget(c)
	if err := s.st.Notify(ctx, string(c)); err != nil {
		s.log.Warn("announcing a policy change failed", "error", err)
	}
}

func (s *Server) auditf(r *http.Request, p *authn.Principal, orgID, action,
	targetType, targetID string, detail any,
) {
	if err := s.st.Audit(r.Context(), p.Actor(), orgID, action, targetType, targetID, detail); err != nil {
		s.log.Warn("writing audit entry failed", "error", err, "action", action)
	}
}

// reply answers 200 with v, or with the error that kept v from being read.
func (s *Server) reply(w http.ResponseWriter, v any, err error) {
	if err != nil {
		s.fail(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, v)
}

func (s *Server) fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		missing(w, "not found")
	case store.IsMissingOrg(err):
		// Only an operator can name an organisation that is not theirs, so
		// only they get here, and a typo is not an internal error.
		missing(w, "no such organisation")
	case errors.Is(err, authn.ErrForbidden):
		forbid(w, refusalText(err))
	default:
		// The detail goes only to the log: a driver error can name tables and
		// hosts. The caller gets the request id, which finds the log line.
		rid := w.Header().Get("X-Request-Id")
		s.log.Error("control request failed", "error", err, "request_id", rid)
		msg := "internal error"
		if rid != "" {
			msg += "; quote request " + rid + " to whoever operates this gateway"
		}
		httpx.WriteError(w, http.StatusInternalServerError, "server_error", "", msg)
	}
}
