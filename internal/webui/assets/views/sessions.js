// Sessions: the request log grouped into tasks. One instruction to an agent
// is dozens of calls, and people budget by task.
//
// It ranks by any number, not only time: the row worth opening is the costly
// or looping task, not the latest.
//
// A session is grouped, not stored: requests share a hash of the conversation
// and are split wherever the agent was idle longer than the gap. No prompt is
// kept.

import { api, ApiError, path } from "../api.js";
import {
  h,
  table,
  stat,
  pill,
  empty,
  num,
  compact,
  money,
  amount,
  moneyStat,
  ms,
  duration,
  tokens,
  currentRange,
  rangePicker,
  emptyState,
  sectionHead,
  liveControl,
  dash,
  loadMore,
  banner,
  csvButton,
  listHead,
  rangeOf,
  followRequests,
  throttled,
  card,
  RANGES,
  agentsLink,
  agentsPill,
  when,
  link,
  timeKey,
} from "../ui.js";
import { placeTip } from "../chart.js";
import { outcomeMeaning, outcomeOf, oneLine } from "../status.js";
import { requestTable, showRequest } from "./requestlog.js";
import {
  currentOutcome,
  narrowRow,
  outcomeSeg,
  ranking,
  rankedNote,
  readNarrowing,
  namesFrom,
  addNames,
} from "./logfilters.js";
import { toolCallTable } from "./tools.js";
import { facts, userFact } from "./detail.js";

const PAGE = 100;

// The most the control plane sends in one page.
const MAX_ROWS = 5000;

const REFRESH_MS = 3000;

const LIVE_KEY = "keera.sessions.live";

// Separate from the request log's ranking, which offers others.
const SORT_KEY = "keera.sessions.sort";

const NO_COUNTS = { total: 0, ok: 0, failed: 0, refused: 0, interrupted: 0 };

export async function sessionsView(ctx) {
  const named = namedSession();
  if (named) return namedSessionView(ctx, named);

  const since = currentRange();
  const narrowed = readNarrowing(ctx);
  const rank = ranking(ctx, SORT_KEY);
  ctx.setSubtitle(rangeOf(since)?.long || "");

  const params = {
    org_id: ctx.orgID,
    since,
    limit: PAGE,
    sort: rank.by,
    ...narrowed,
    // This list draws no totals, and they cost a pass over the window on
    // every live refresh.
    totals: "0",
  };
  // The filter choices count the whole window, which takes seconds on a busy
  // organisation, so the list is drawn without waiting for them. Their call
  // lists one session too, newest first, which is the cheapest list.
  const counted = api.sessions({ ...params, sort: "", limit: 1, facets: "1" });
  // Without counts the filters still work, so a failure is not reported.
  counted.catch(() => {});
  const res = await api.sessions(params);
  const rows = res.data || [];
  const names = namesFrom(res);
  const facets = counted.then((more) => {
    addNames(names, more);
    return more.filters || {};
  });
  const anyNarrowed = Object.values(narrowed).some(Boolean);

  const watch = liveControl({
    key: LIVE_KEY,
    label: "Watch for new sessions",
    titles: {
      live: "Live: sessions update as requests arrive. Click to stop.",
      connecting: "Reconnecting to the request log. Click to stop watching.",
      paused: "Paused. Click to see sessions update live.",
      stopped:
        "The stream stopped and could not reconnect. Click to try again, " +
        "or reload the page.",
    },
  });

  const wrap = h("div", {});

  wrap.append(
    listHead(null, [
      watch.el,
      rangePicker(ctx, { since }),
      sessionsCSV(params),
    ]),
    narrowRow(ctx, narrowed, facets, names),
  );

  if (!rows.length) {
    wrap.append(
      anyNarrowed
        ? emptyState(
            "No sessions match these filters",
            "Clear some filters or pick a longer period.",
            { marginTop: "16px" },
          )
        : emptyState(
            "No sessions in this period",
            "A session is a conversation with a coding agent. Requests " +
              "without one, such as embeddings, are only in the request log. " +
              "Try a longer period.",
            { marginTop: "16px" },
          ),
    );
    wrap.append(hint(res.gap_seconds));
    // No table yet, so the first session redraws the screen. A request
    // outside any session, such as an embedding, does not.
    follow(ctx, watch, since, narrowed, async () => {
      const next = await api.sessions(params);
      if ((next.data || []).length) ctx.reload();
    });
    return wrap;
  }

  const list = sessionTable(ctx, rows, names, {}, rank);
  const tail = h("div", {}, more(params, rows, names, rank, list));
  wrap.append(h("div", { style: { marginTop: "16px" } }, list), tail);
  wrap.append(hint(res.gap_seconds));

  follow(ctx, watch, since, narrowed, async () => {
    // As many sessions as are shown, so loaded pages stay.
    const limit =
      rank.by === "" ? Math.min(Math.max(rows.length, PAGE), MAX_ROWS) : PAGE;
    const next = await api.sessions({ ...params, limit });
    addNames(names, next);
    rows.splice(0, rows.length, ...(next.data || []));
    list.redraw();
    tail.replaceChildren(
      ...[more(params, rows, names, rank, list)].filter(Boolean),
    );
  });
  return wrap;
}

// namedSession reads a link to the session a client named, such as a task's
// link in Keera Agents: /sessions?key_id=…&session=<task id>.
function namedSession() {
  const q = new URLSearchParams(location.search);
  const session = q.get("session");
  const key = q.get("key_id");
  return session && key ? { session, key_id: key } : null;
}

// namedSessionView opens the session a link names. A task that paused longer
// than the gap is several sessions, so those are listed.
async function namedSessionView(ctx, named) {
  const rank = ranking(ctx, SORT_KEY);
  // The longest period the panel offers, as the link may be old.
  const longest = RANGES[RANGES.length - 1];
  const res = await api.sessions({
    org_id: ctx.orgID,
    since: longest.since,
    limit: PAGE,
    sort: rank.by,
    ...named,
    totals: "0",
  });
  const rows = res.data || [];
  if (rows.length === 1) {
    history.replaceState({}, "", path`/sessions/${rows[0].id}`);
    ctx.reload();
    return h("div");
  }

  const all = h(
    "button",
    {
      class: "btn btn-sm",
      onClick: () => {
        history.replaceState({}, "", "/sessions");
        ctx.reload();
      },
    },
    "All sessions",
  );
  if (!rows.length) {
    return emptyState(
      "No requests from this task",
      [
        `None in the ${longest.long.toLowerCase()}. It made none yet, ` +
          "or its requests used another key.",
        h("div", { style: { marginTop: "12px" } }, all),
      ],
      { marginTop: "16px" },
    );
  }
  return h(
    "div",
    {},
    listHead(
      `This task ran as ${num(rows.length)} sessions: it paused for longer ` +
        `than ${duration((res.gap_seconds || 0) * 1000)} between requests.`,
      all,
    ),
    h(
      "div",
      { style: { marginTop: "16px" } },
      sessionTable(ctx, rows, namesFrom(res), { key: true }, rank),
    ),
  );
}

// follow runs update whenever a request could change this screen. Sessions
// are not stored, so the request stream says when to refetch. Throttled to
// one query per REFRESH_MS.
function follow(ctx, watch, since, narrowed, update) {
  // No status filter: a new request can move a session into or out of one.
  const listen = { org_id: ctx.orgID, since, ...narrowed, status: "" };
  const refresh = throttled(update, REFRESH_MS);
  ctx.onTeardown(refresh.stop);
  // The stream starts at the log's end. Requests missed while closed are
  // picked up by the refresh on reopening.
  followRequests(ctx, watch, () => api.requestStream(listen), {
    onRequests: (payload) => {
      if ((payload.data || []).length) refresh();
    },
    onResume: refresh,
  });
}

/** sessionLog is the session list on an entity's screen. It takes the
 *  outcome and ranking but no filters, as the screen is already narrowed. */
export async function sessionLog(ctx, { scope = {}, win = {} }) {
  const outcome = currentOutcome();
  const rank = ranking(ctx, SORT_KEY);
  const params = {
    org_id: ctx.orgID,
    ...win,
    limit: PAGE,
    sort: rank.by,
    outcome,
    ...scope,
  };

  let res;
  try {
    res = await api.sessions(params);
  } catch (err) {
    // A log that will not load must not take the charts above it with it.
    return h(
      "div",
      { style: { marginTop: "24px" } },
      banner("bad", err.message || "The sessions could not be read."),
    );
  }

  const rows = res.data || [];
  const counts = (res.totals && res.totals.outcomes) || NO_COUNTS;
  const names = namesFrom(res);

  const wrap = h(
    "div",
    { style: { marginTop: "24px" } },
    sectionHead(
      "Sessions",
      h(
        "div",
        { class: "row" },
        outcomeSeg(ctx, outcome, counts).el,
        sessionsCSV(params),
      ),
    ),
  );

  if (!rows.length) {
    wrap.append(
      outcome
        ? emptyState(
            "No sessions match this filter",
            "Pick a different outcome above, or a longer period.",
            { marginTop: "12px" },
          )
        : emptyState(
            "No sessions in this period",
            "Requests without a conversation, such as embeddings, are not " +
              "grouped into sessions. Try a longer period.",
            { marginTop: "12px" },
          ),
    );
    return wrap;
  }

  const list = sessionTable(ctx, rows, names, {}, rank);
  wrap.append(
    h("div", { style: { marginTop: "12px" } }, list),
    ...[more(params, rows, names, rank, list)].filter(Boolean),
  );
  return wrap;
}

// more follows a full page: the pager in time order, a note under a ranking,
// since the cursor cannot page a ranking.
function more(params, rows, names, rank, list) {
  if (rows.length < PAGE) return null;
  if (rank.by !== "") return rankedNote(PAGE, "sessions");
  return pager(params, rows, names, list);
}

function sessionsCSV(params) {
  return csvButton("Download the matching sessions as CSV, one row each", () =>
    api.download("/v1/sessions", params),
  );
}

// pager appends the next page. The cursor is the oldest session shown, as
// next_before.
function pager(params, rows, names, list) {
  return loadMore(
    PAGE,
    async () => {
      const before = rows[rows.length - 1].id;
      const next = await api.sessions({ ...params, before });
      const page = next.data || [];
      addNames(names, next);
      rows.push(...page);
      list.redraw();
      return page.length;
    },
    "That is the whole period.",
  );
}

function sessionTable(ctx, rows, names, hide, rank) {
  const columns = [
    {
      label: "Started",
      shrink: true,
      rank: "",
      sortKey: (a) => timeKey(a.started_at),
      sortDir: "desc",
      cell: (a) => when(a.started_at),
    },
    {
      // In the list, so nobody opens thirty sessions to find the one that
      // died. A session's status is that of its last request.
      label: "Status",
      sortKey: (a) => a.last_status,
      cell: (a) => statusCell(a),
    },
    {
      label: "Model",
      shrink: true,
      sortKey: (a) => (a.models || []).join(", ") || null,
      cell: (a) =>
        (a.models || []).length ? h("span", {}, a.models.join(", ")) : dash(),
    },
    !hide.key && {
      label: "Key",
      shrink: true,
      sortKey: (a) => names.keys[a.key_id] || a.key_id || null,
      cell: (a) =>
        a.key_id
          ? h(
              "span",
              { class: "muted nowrap" },
              names.keys[a.key_id] || a.key_id,
            )
          : h("span", { class: "faint" }, "No key"),
    },
    {
      label: "Project",
      shrink: true,
      sortKey: (a) => names.projects[a.project_id] || a.project_id || null,
      cell: (a) =>
        a.project_id
          ? h(
              "span",
              { class: "muted nowrap" },
              names.projects[a.project_id] || a.project_id,
            )
          : h("span", { class: "faint" }, "No project"),
    },
    {
      label: "Requests",
      num: true,
      shrink: true,
      rank: "requests",
      sortKey: (a) => a.requests,
      sortDir: "desc",
      cell: (a) => h("span", { class: "nowrap muted" }, num(a.requests)),
    },
    {
      label: "Tokens",
      num: true,
      shrink: true,
      rank: "tokens",
      sortKey: (a) => a.input_tokens + a.output_tokens,
      sortDir: "desc",
      cell: (a) =>
        h(
          "span",
          { class: "nowrap muted" },
          tokens(a.input_tokens, a.output_tokens),
        ),
    },
    {
      label: "Cost (CHF)",
      num: true,
      shrink: true,
      rank: "cost",
      sortKey: (a) => a.cost_micros || null,
      sortDir: "desc",
      cell: (a) =>
        a.cost_micros
          ? h("span", { class: "nowrap" }, amount(a.cost_micros))
          : dash(),
    },
    {
      label: "Duration",
      num: true,
      shrink: true,
      rank: "duration",
      sortKey: (a) => new Date(a.ended_at) - new Date(a.started_at),
      sortDir: "desc",
      cell: (a) =>
        h(
          "span",
          { class: "nowrap muted" },
          duration(new Date(a.ended_at) - new Date(a.started_at)),
        ),
    },
  ];

  return table(columns.filter(Boolean), rows, {
    rank,
    emptyTitle: "Nothing here",
    ctx,
    open: (a) => path`/sessions/${a.id}`,
  });
}

// statusCell says how the last call went. A task whose final call was
// refused did not finish.
function statusCell(a) {
  const last = { status: a.last_status, error: a.last_error };
  const [label, tone, why] = outcomeMeaning(last);
  const trouble = [
    a.failed ? `${num(a.failed)} failed` : null,
    a.refused ? `${num(a.refused)} refused` : null,
    a.interrupted ? `${num(a.interrupted)} interrupted` : null,
  ].filter(Boolean);
  return h(
    "div",
    { class: "stack", style: { gap: "2px" } },
    h(
      "div",
      { class: "row-tight nowrap" },
      pill(label, tone),
      trouble.length
        ? h("span", { class: "faint tiny" }, trouble.join(" · "))
        : null,
    ),
    a.last_error
      ? h(
          "span",
          {
            class: "muted small",
            title: a.last_error,
          },
          oneLine(a.last_error, 70),
        )
      : outcomeOf(last) === "ok"
        ? null
        : h("span", { class: "faint small" }, why),
  );
}

export async function sessionDetailView(ctx) {
  let res;
  try {
    res = await api.session(ctx.orgID, ctx.param);
  } catch (err) {
    if (err instanceof ApiError && err.status === 404) {
      ctx.setTitle("Session", "");
      return emptyState(
        "No session has this ID",
        "Nothing was recorded under this ID, the request has no " +
          "conversation (such as an embedding), or retention has deleted it.",
      );
    }
    throw err;
  }

  const s = res.session;
  const requests = res.requests || [];
  const names = namesFrom(res);
  const [label, tone] = outcomeMeaning({
    status: s.last_status,
    error: s.last_error,
  });
  const ran = new Date(s.ended_at) - new Date(s.started_at);

  ctx.setTitle("Session", s.session_key);

  const user = names.users[s.user_id] || s.user_id;
  const about = card(
    "This session",
    facts([
      ["Outcome", pill(label, tone)],
      [
        "Key",
        s.key_id
          ? link(
              ctx,
              path`/keys/${s.key_id}`,
              names.keys[s.key_id] || s.key_id,
              "Open this key",
            )
          : h("span", { class: "faint" }, "No key"),
      ],
      s.project_id
        ? [
            "Project",
            link(
              ctx,
              path`/projects/${s.project_id}`,
              names.projects[s.project_id] || s.project_id,
              "Open this project",
            ),
          ]
        : null,
      s.user_id ? ["User", userFact(ctx, s.user_id, user)] : null,
      (s.models || []).length
        ? [
            "Models",
            h(
              "div",
              { class: "stack" },
              s.models.map((m) =>
                link(ctx, path`/models/${m}`, m, "Open this model"),
              ),
            ),
          ]
        : null,
      res.key_issued_by === "agents"
        ? ["Created by", agentsLink(ctx, s.key_id) || agentsPill()]
        : null,
      ["Started", when(s.started_at)],
      [
        "Grouped",
        h(
          "span",
          { class: "muted" },
          s.stated ? "Named by the client" : "Inferred from the opening prompt",
        ),
      ],
    ]),
  );

  const wrap = h("div", {});

  wrap.append(
    h(
      "div",
      { class: "grid grid-4" },
      stat(
        "Requests",
        num(s.requests),
        s.ok === s.requests ? "all served" : `${num(s.ok)} served`,
      ),
      stat(
        "Duration",
        duration(ran),
        s.requests > 1
          ? `${duration(ran / Math.max(1, s.requests - 1))} between requests on average`
          : "one request",
      ),
      stat(
        "Tokens",
        compact(s.input_tokens + s.output_tokens),
        tokens(s.input_tokens, s.output_tokens),
      ),
      moneyStat(
        "Cost",
        s.cost_micros,
        `${money(Math.round(s.cost_micros / Math.max(1, s.requests)))} a request`,
      ),
    ),
  );

  wrap.append(
    h(
      "div",
      { class: "grid grid-2", style: { marginTop: "16px" } },
      about,
      card(
        "Cost per request",
        requests.length
          ? turnStrip(ctx, requests, names)
          : empty("Nothing recorded", "Its requests are no longer stored."),
        {
          tools: h("span", { class: "faint small" }, "each bar is one request"),
        },
      ),
    ),
  );

  if (s.last_error) {
    wrap.append(
      banner(
        "warn",
        { style: { marginTop: "16px" } },
        h("strong", {}, "How this session ended: "),
        s.last_error,
      ),
    );
  }

  // A session is loaded whole, so its counts and the filter are worked out
  // here. The outcome is the one every entity's screen shares.
  const counts = { ...NO_COUNTS, total: requests.length };
  for (const q of requests) counts[outcomeOf(q)]++;
  const shown = (outcome) =>
    requestTable(
      ctx,
      outcome ? requests.filter((q) => outcomeOf(q) === outcome) : requests,
      names,
      { key: true, project: true },
      {
        sortBy: "When",
        sortDir: "desc",
        emptyTitle: "No requests match this filter",
        emptyBody: "Pick a different outcome above.",
      },
    );
  const outcome = currentOutcome();
  const list = h("div", { style: { marginTop: "12px" } }, shown(outcome));
  const seg = outcomeSeg(ctx, outcome, counts, (next) =>
    list.replaceChildren(shown(next)),
  );

  wrap.append(
    h(
      "div",
      { style: { marginTop: "24px" } },
      sectionHead("Requests", seg.el),
      list,
    ),
  );

  const tools = res.tool_calls || [];
  if (tools.length) {
    wrap.append(
      h(
        "div",
        { style: { marginTop: "24px" } },
        sectionHead(
          "Tool calls",
          s.stated
            ? "named by the client with this session"
            : "this key's calls while the session ran",
        ),
        h(
          "div",
          { style: { marginTop: "12px" } },
          toolCallTable(tools, { sortDir: "asc" }),
        ),
      ),
    );
  }

  wrap.append(hint(res.gap_seconds, true));
  return wrap;
}

// turnStrip draws one bar per call, sized by cost and coloured by outcome.
// Even bars mean the agent is working, a tail of identical small ones that it
// is looping, and a red bar is where it went wrong. Cost rather than latency,
// as a refused call has no latency worth drawing.
function turnStrip(ctx, requests, names) {
  const max = Math.max(...requests.map((q) => q.cost_micros || 0), 1);
  // The tip sits outside the strip, which scrolls and would clip it. It
  // stays as short as the strip, as the card clips what overflows it.
  const tip = h("div", {
    class: "chart-tip turn-tip",
    style: { display: "none" },
  });
  const strip = h("div", { class: "turns" });
  const show = (bar, q, i) => {
    const [label] = outcomeMeaning(q);
    tip.replaceChildren(
      h("div", { class: "t" }, money(q.cost_micros)),
      h(
        "div",
        {},
        `Request ${i + 1} of ${requests.length} · ${q.alias || "No model"}`,
      ),
      h(
        "div",
        { class: "muted" },
        q.ttft_ms ? `${label} · ${ms(q.ttft_ms)} to the first token` : label,
      ),
    );
    const left = bar.offsetLeft - strip.scrollLeft;
    placeTip(tip, left, left + bar.offsetWidth, 8, strip.clientWidth);
  };
  const hide = () => {
    tip.style.display = "none";
  };
  strip.append(
    ...requests.map((q, i) => {
      const [label, tone] = outcomeMeaning(q);
      const share = (q.cost_micros || 0) / max;
      const bar = h("button", {
        class: "turn",
        dataset: { tone: tone || "", ...(q.cost_micros ? {} : { empty: "1" }) },
        style: { height: Math.max(6, Math.round(share * 60)) + "px" },
        "aria-label": `Request ${i + 1}, ${label}, ${money(q.cost_micros)}`,
        onClick: () => showRequest(ctx, q, names),
        onMouseenter: () => show(bar, q, i),
        onMouseleave: hide,
        onFocus: () => show(bar, q, i),
        onBlur: hide,
      });
      return bar;
    }),
  );
  strip.addEventListener("scroll", hide);
  return h("div", { class: "chart-holder" }, strip, tip);
}

// hint explains how sessions are inferred, and so what they cannot promise.
function hint(gapSeconds, detail) {
  const gap = duration((gapSeconds || 0) * 1000);
  const how =
    `Requests belong to one session when they share a conversation and are less than ` +
    `${gap} apart.`;
  return h(
    "div",
    { class: "hint", style: { marginTop: "16px" } },
    detail
      ? how +
          " A conversation is matched by a hash of its opening prompt, or of " +
          "an ID the client sent. The prompt is not stored and cannot be " +
          "recovered from the hash. If a client changes its opening prompt, a " +
          "new session starts."
      : how,
  );
}
