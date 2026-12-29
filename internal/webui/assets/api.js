// The control API client.
//
// Every mutating call carries the session's CSRF token. It comes from /v1/me,
// not a cookie, so a page that has not loaded its identity cannot change
// anything.

const BASE = "/control";

const url = (path) => BASE + path;

export class ApiError extends Error {
  constructor(status, message, code) {
    super(message);
    this.status = status;
    this.code = code;
  }
}

let csrf = "";
let csrfUser = "";

// setCsrf keeps the token from /v1/me, and whose session it belongs to.
export function setCsrf(token, userID) {
  csrf = token || "";
  csrfUser = userID || "";
}

// request sends one call and decodes the answer. raw returns the response,
// for a body that streams or is a file. A refusal is an ApiError either way.
//
// Signing in again in another tab, as Keera Chat does through the gateway,
// starts a new session and replaces the cookie, so this page's token is
// refused. If the new session is the same person's, the call is sent once more
// with its token.
async function request(method, path, body, opts) {
  try {
    return await send(method, path, body, opts);
  } catch (err) {
    if (!(err instanceof ApiError && err.code === "csrf")) throw err;
    if (!(await renewCsrf())) throw err;
    return send(method, path, body, opts);
  }
}

let renewing = null;

// renewCsrf takes the token of the session the cookie holds now. It refuses
// one of another person, or of the same person in another organisation: this
// page shows the old one.
function renewCsrf() {
  renewing ??= send("GET", "/v1/me")
    .then(
      (me) => {
        if (!csrfUser || me.user_id !== csrfUser) return false;
        csrf = me.csrf || "";
        return true;
      },
      () => false,
    )
    .finally(() => {
      renewing = null;
    });
  return renewing;
}

async function send(method, path, body, { raw, signal } = {}) {
  const headers = {};
  if (body !== undefined) headers["Content-Type"] = "application/json";
  if (csrf && method !== "GET") headers["X-CSRF-Token"] = csrf;

  let res;
  try {
    res = await fetch(url(path), {
      method,
      headers,
      credentials: "same-origin",
      body: body === undefined ? undefined : JSON.stringify(body),
      signal,
    });
  } catch (e) {
    if (e && e.name === "AbortError") throw e;
    throw new ApiError(0, "The control plane is unreachable.");
  }

  if (raw && res.ok) return res;
  if (res.status === 204) return null;

  const text = await res.text();
  let payload = null;
  if (text) {
    try {
      payload = JSON.parse(text);
    } catch {
      payload = null;
    }
  }
  if (!res.ok) {
    const err = payload && payload.error ? payload.error : {};
    throw new ApiError(
      res.status,
      err.message || `Request failed (${res.status}).`,
      err.code,
    );
  }
  return payload;
}

const get = (path) => request("GET", path);

function query(params) {
  const q = new URLSearchParams();
  for (const [k, v] of Object.entries(params || {})) {
    if (v !== undefined && v !== null && v !== "") q.set(k, v);
  }
  const s = q.toString();
  return s ? "?" + s : "";
}

// path encodes each value put into it, so an id or a name is one segment.
export const path = (strings, ...values) =>
  strings.reduce((s, part, i) => s + encodeURIComponent(values[i - 1]) + part);

// inOrg names one of an organisation's things, such as a model.
const inOrg = (orgID, collection, name, rest = "") =>
  path`/v1/${collection}/${name}` + rest + query({ org_id: orgID });

export const api = {
  authConfig: () => get("/auth/config"),
  me: () => get("/v1/me"),
  switchOrg: (orgID) => request("POST", "/v1/me/org", { org_id: orgID }),
  localSignIn: (key) => request("POST", "/auth/local", { key }),
  // LDAP sign-in. flow is the sign-in `keera login` started, or empty.
  passwordSignIn: (provider, flow, username, password, next) =>
    request("POST", "/auth/password", {
      provider,
      flow: flow || "",
      username,
      password,
      next: next || "",
    }),
  signOut: () => request("POST", "/auth/logout"),
  // Signing in with a provider is a page the browser goes to, not a call.
  loginURL: (params) => url("/auth/login" + query(params)),

  // After a sign-in that matched no organisation.
  signupInfo: () => get("/auth/signup"),
  completeSignup: (body) => request("POST", "/auth/signup", body),

  // Passkeys. The /auth routes work before sign-in, and take a JSON body
  // even when empty.
  passkeySignInOptions: (flow, next) =>
    request("POST", "/auth/passkey/options", {
      flow: flow || "",
      next: next || "",
    }),
  passkeySignIn: (flow, credential) =>
    request("POST", "/auth/passkey/sign-in", { flow, credential }),
  passkeySetupOptions: (token) =>
    request("POST", "/auth/passkey/setup/options", { token }),
  passkeySetup: (token, challengeID, name, credential) =>
    request("POST", "/auth/passkey/setup", {
      token,
      challenge_id: challengeID,
      name,
      credential,
    }),
  passkeys: (userID) => get("/v1/passkeys" + query({ user_id: userID })),
  ownPasskeyOptions: () => request("POST", "/v1/passkeys/options", {}),
  addPasskey: (challengeID, name, credential) =>
    request("POST", "/v1/passkeys", {
      challenge_id: challengeID,
      name,
      credential,
    }),
  deletePasskey: (id) => request("DELETE", path`/v1/passkeys/${id}`),
  passkeyLink: (userID) =>
    request("POST", path`/v1/users/${userID}/passkey-link`),

  orgs: () => get("/v1/orgs"),
  // With each one's models and recent requests. Only an operator may ask.
  orgsWithStats: () => get("/v1/orgs?stats=1"),
  createOrg: (name, emailDomain) =>
    request("POST", "/v1/orgs", { name, email_domain: emailDomain || "" }),
  updateOrg: (id, name, emailDomain) =>
    request("PATCH", path`/v1/orgs/${id}`, { name, email_domain: emailDomain }),
  liftOrgLimit: (id) =>
    request("PATCH", path`/v1/orgs/${id}`, { limited: false }),
  // giveUpCredit is for an administrator deleting their own, with credit left.
  deleteOrg: (id, { giveUpCredit } = {}) =>
    request(
      "DELETE",
      path`/v1/orgs/${id}` + query({ give_up_credit: giveUpCredit ? "1" : "" }),
    ),

  projects: (orgID) => get("/v1/projects" + query({ org_id: orgID })),
  createProject: (orgID, name, description) =>
    request("POST", "/v1/projects", { org_id: orgID, name, description }),
  updateProject: (id, change) =>
    request("PATCH", path`/v1/projects/${id}`, change),
  deleteProject: (id) => request("DELETE", path`/v1/projects/${id}`),

  users: (orgID) => get("/v1/users" + query({ org_id: orgID })),
  addUser: (orgID, email, role, signIn) =>
    request("POST", "/v1/users", {
      org_id: orgID,
      email,
      role,
      sign_in: signIn || "",
    }),
  setUserRole: (id, role) => request("PATCH", path`/v1/users/${id}`, { role }),
  disableUser: (id) => request("POST", path`/v1/users/${id}/disable`),
  enableUser: (id) => request("POST", path`/v1/users/${id}/enable`),

  setup: (orgID) => get("/v1/setup" + query({ org_id: orgID })),
  // The developer's own keys, the limits above them, and recent refusals.
  access: () => get("/v1/access"),

  keys: (orgID, { since } = {}) =>
    get("/v1/keys" + query({ org_id: orgID, since })),
  createKey: (payload) => request("POST", "/v1/keys", payload),
  renameKey: (id, name) => request("PATCH", path`/v1/keys/${id}`, { name }),
  revokeKey: (id) => request("DELETE", path`/v1/keys/${id}`),
  rotateKey: (id) => request("POST", path`/v1/keys/${id}/rotate`, {}),
  activateKey: (id) => request("POST", path`/v1/keys/${id}/activate`, {}),
  // The organisation's keys to this API, for its own applications.
  controlKeys: (orgID) => get("/v1/control-keys" + query({ org_id: orgID })),
  createControlKey: (payload) => request("POST", "/v1/control-keys", payload),
  renameControlKey: (id, name) =>
    request("PATCH", path`/v1/control-keys/${id}`, { name }),
  revokeControlKey: (id) => request("DELETE", path`/v1/control-keys/${id}`),
  rotateControlKey: (id) =>
    request("POST", path`/v1/control-keys/${id}/rotate`, {}),

  guardrails: (scope, id) => get(path`/v1/guardrails/${scope}/${id}`),
  putGuardrails: (scope, id, limits) =>
    request("PUT", path`/v1/guardrails/${scope}/${id}`, limits),

  // `stats` adds what each filter did to the traffic in the window.
  filters: (orgID, { stats, since } = {}) =>
    get(
      "/v1/filters" + query({ org_id: orgID, stats: stats ? "1" : "", since }),
    ),
  putFilter: (orgID, alias, filter) =>
    request("PUT", inOrg(orgID, "filters", alias), filter),
  deleteFilter: (orgID, alias) =>
    request("DELETE", inOrg(orgID, "filters", alias)),
  checkFilter: (orgID, alias) =>
    request("POST", inOrg(orgID, "filters", alias, "/check")),
  // Sends your own prompts through it, and shows what its model was sent,
  // what it answered, and why.
  tryFilter: (orgID, alias, prompts) =>
    request("POST", inOrg(orgID, "filters", alias, "/try"), { prompts }),
  // win is { since } or { from, to }, as chartWindow gives it.
  filterReport: (orgID, alias, win) =>
    get(path`/v1/filters/${alias}/report` + query({ org_id: orgID, ...win })),

  // `stats` adds each router's traffic in the window, and how its route
  // steps decided.
  routers: (orgID, { stats, since } = {}) =>
    get(
      "/v1/routers" + query({ org_id: orgID, stats: stats ? "1" : "", since }),
    ),
  putRouter: (orgID, alias, router) =>
    request("PUT", inOrg(orgID, "routers", alias), router),
  deleteRouter: (orgID, alias) =>
    request("DELETE", inOrg(orgID, "routers", alias)),
  // Puts sample prompts through each route step.
  checkRouter: (orgID, alias) =>
    request("POST", inOrg(orgID, "routers", alias, "/check")),
  // The same for its instruction steps, or the one named by step.
  tryRouter: (orgID, alias, prompts, step) =>
    request(
      "POST",
      path`/v1/routers/${alias}/try` + query({ org_id: orgID, step }),
      { prompts },
    ),
  routerReport: (orgID, alias, since) =>
    get(path`/v1/routers/${alias}/report` + query({ org_id: orgID, since })),

  // From the control plane, so the panel and `keera connect` agree.
  connect: () => get("/v1/connect"),
  renderConnect: (models) => request("POST", "/v1/connect/render", { models }),

  models: (orgID) => get("/v1/models" + query({ org_id: orgID })),
  providers: () => get("/v1/providers"),
  putModel: (orgID, alias, model) =>
    request("PUT", inOrg(orgID, "models", alias), model),
  deleteModel: (orgID, alias) =>
    request("DELETE", inOrg(orgID, "models", alias)),
  checkModel: (orgID, alias) =>
    request("POST", inOrg(orgID, "models", alias, "/check")),

  // toolCalls takes { org_id, since or from and to, server, tool, summary,
  // limit }.
  customProviders: (orgID) =>
    get("/v1/custom-providers" + query({ org_id: orgID })),
  putCustomProvider: (orgID, name, provider) =>
    request("PUT", inOrg(orgID, "custom-providers", name), provider),
  deleteCustomProvider: (orgID, name) =>
    request("DELETE", inOrg(orgID, "custom-providers", name)),
  readCustomProvider: (orgID, name) =>
    request("POST", inOrg(orgID, "custom-providers", name, "/read")),
  mcpServers: (orgID) => get("/v1/mcp-servers" + query({ org_id: orgID })),
  putMCPServer: (orgID, alias, server) =>
    request("PUT", inOrg(orgID, "mcp-servers", alias), server),
  deleteMCPServer: (orgID, alias) =>
    request("DELETE", inOrg(orgID, "mcp-servers", alias)),
  toolCalls: (params) => get("/v1/tool-calls" + query(params)),

  playground: (keyID, payload, signal) =>
    request("POST", "/v1/playground/chat" + query({ key_id: keyID }), payload, {
      raw: true,
      signal,
    }),

  // The dashboard, or with a scope of { project_id }, { key_id } or { alias }
  // one entity's screen: the same report over fewer rows, so they agree.
  // win is as for filterReport.
  overview: (orgID, win, scope) =>
    get("/v1/overview" + query({ org_id: orgID, ...win, ...scope })),

  // Clients, the models they reach, and the traffic between each pair.
  trafficMap: (orgID, since) =>
    get("/v1/map" + query({ org_id: orgID, since })),
  usage: (orgID, groupBy, win) =>
    get("/v1/usage" + query({ org_id: orgID, group_by: groupBy, ...win })),
  audit: (params) => get("/v1/audit" + query(params)),
  billing: (orgID, month) =>
    get("/v1/billing" + query({ org_id: orgID, month })),
  // Prepaid credit, the card and the payments.
  creditAccount: (orgID) =>
    get("/v1/billing/account" + query({ org_id: orgID })),
  updateCredit: (orgID, change) =>
    request("PATCH", "/v1/billing/account" + query({ org_id: orgID }), change),
  forgetCard: (orgID) =>
    request("DELETE", "/v1/billing/account/card" + query({ org_id: orgID })),
  // Starts a payment. The answer's url is PostFinance's payment page.
  topUp: (orgID, amountMicros, saveCard) =>
    request("POST", "/v1/billing/topups" + query({ org_id: orgID }), {
      amount_micros: amountMicros,
      save_card: saveCard,
    }),
  // Older payments than the account shows: before is a payment id.
  payments: (orgID, before, limit) =>
    get("/v1/billing/payments" + query({ org_id: orgID, before, limit })),
  // PostFinance's invoice, as a PDF.
  receipt: async (id) => {
    const res = await request(
      "GET",
      path`/v1/billing/payments/${id}/receipt`,
      undefined,
      { raw: true },
    );
    const name = /filename="?([^";]+)/.exec(
      res.headers.get("Content-Disposition") || "",
    );
    save(
      URL.createObjectURL(await res.blob()),
      name ? name[1] : "keera-receipt.pdf",
    );
  },
  grantCredit: (orgID, amountMicros, note) =>
    request("POST", "/v1/billing/grants", {
      org_id: orgID,
      amount_micros: amountMicros,
      note,
    }),
  // Recurring charges. Operators add and remove them; administrators pay.
  createCharge: (charge) => request("POST", "/v1/billing/charges", charge),
  deleteCharge: (id) => request("DELETE", path`/v1/billing/charges/${id}`),
  // Like topUp, the answer's url is the payment page.
  payCharge: (id) => request("POST", path`/v1/billing/charges/${id}/pay`),
  requests: (params) => get("/v1/requests" + query(params)),

  // Takes the narrowing of requests(), and `sort`.
  sessions: (params) => get("/v1/sessions" + query(params)),

  // Named by the id of any request in it.
  session: (orgID, id) =>
    get(path`/v1/sessions/${id}` + query({ org_id: orgID })),

  // The log as it is written, from `after` on. The caller must close the
  // EventSource: browsers allow few connections per origin. It carries no
  // CSRF token, as an EventSource sets no headers; a GET changes nothing.
  requestStream: (params) =>
    new EventSource(url("/v1/requests/stream" + query(params))),

  // A GET the browser saves. It uses the session cookie, so no key ends up
  // in a URL.
  download: (route, params) =>
    save(url(route) + query({ ...params, format: "csv" })),
};

// save makes the browser save href. name is for an href the server does not
// name, such as an object URL, which is released once saving starts.
function save(href, name) {
  const a = document.createElement("a");
  a.href = href;
  a.rel = "noopener";
  if (name) a.download = name;
  document.body.append(a);
  a.click();
  a.remove();
  if (name) setTimeout(() => URL.revokeObjectURL(href), 10_000);
}

/** chatTargets is what a client may name as its model: enabled chat models,
 *  then routers, as `keera connect` offers them. Subscription models are left
 *  out, as an ordinary key cannot reach them. */
export async function chatTargets(orgID) {
  const [models, routers] = await Promise.all([
    api.models(orgID).then((r) => r.data || []),
    api
      .routers(orgID)
      .then((r) => r.data || [])
      .catch(() => []),
  ]);
  return models
    .filter((m) => m.enabled !== false && m.kind === "chat" && !m.subscription)
    .concat(
      // A router has no context window of its own.
      routers.map((p) => ({
        alias: p.alias,
        kind: "chat",
        enabled: true,
        router: true,
        display_name: p.display_name,
        description: p.description,
      })),
    );
}
