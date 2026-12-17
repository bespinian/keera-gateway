// The request log: one row per recorded request. It is the Requests screen,
// and ends each project's, key's and model's screen. Those are already
// narrowed, so they offer only the outcome buttons, not the filters.

import { api, path } from "../api.js";
import {
  h,
  table,
  pill,
  emptyState,
  modal,
  num,
  money,
  amount,
  ms,
  duration,
  tokens,
  liveControl,
  dash,
  remembered,
  remember,
  pageMore,
  banner,
  csvButton,
  listHead,
  sectionHead,
  followRequests,
  throttled,
  when,
  link,
  timeKey,
} from "../ui.js";
import { userFact } from "./detail.js";
import { outcomeMeaning, oneLine } from "../status.js";
import { flameChart } from "../flame.js";
import {
  currentOutcome,
  narrowRow,
  outcomeSeg,
  ranking,
  pageOrNote,
  readNarrowing,
  namesFrom,
  addNames,
} from "./logfilters.js";

const PAGE = 100;

// Live is on by default: people open the log to see what is happening now.
const LIVE_KEY = "keera.requests.live";

// Kept apart from the session list's ranking, which offers other choices.
const SORT_KEY = "keera.requests.sort";

const ID_KEY = "keera.requests.id";

// Long enough to catch the eye, short enough not to leave a wall of
// highlights.
const FRESH_MS = 4000;

// How often, at most, a live ranked log refetches its page.
const REFRESH_MS = 3000;

/** requestLog is the section itself.
 *
 *  `scope` is what the caller is about ({ project_id }, { key_id }, { alias }).
 *  `win` is the window, { since } or { from, to }.
 *  `filters` shows the narrowing controls instead of the outcome buttons.
 *  `hide` drops columns that would repeat the scope. `title` is empty when
 *  the page title already says it. `trail` goes at the right end of the
 *  controls. `live` is opt-in because it holds a connection open. `open`
 *  is a request id to search for and show, on the Requests screen.
 *
 *  The counts come before the rows: two refusals in 400 and 300 in 400 can
 *  look the same on the first page. */
export async function requestLog(
  ctx,
  {
    scope = {},
    win = {},
    hide = {},
    filters = false,
    title = "Requests",
    trail = null,
    live = false,
    open = null,
  },
) {
  if (filters && open) remember(ID_KEY, open);
  const outcome = filters ? "" : currentOutcome();
  const narrowed = filters ? readNarrowing(ctx, { log: true }) : {};
  const searchedID = filters ? remembered(ID_KEY) || "" : "";
  const rank = ranking(ctx, SORT_KEY);
  // The scope wins over whatever was last picked on the dashboard.
  const params = {
    org_id: ctx.orgID,
    ...win,
    limit: PAGE,
    outcome,
    sort: rank.by,
    ...narrowed,
    ...scope,
    request_id: searchedID,
  };

  // The filter choices count the whole window, which takes a while on a busy
  // organisation, so the log is drawn without waiting for them. Their call
  // lists one request too, newest first, which is the cheapest list.
  const counted = filters
    ? api.requests({
        ...params,
        sort: "",
        limit: 1,
        outcomes: "0",
        facets: "1",
      })
    : null;
  // Without counts the filters still work, so a failure is not reported.
  counted?.catch(() => {});

  let res;
  try {
    res = await api.requests(params);
  } catch (err) {
    // A log that will not load must not take the charts above it with it.
    return h(
      "div",
      { style: { marginTop: "24px" } },
      banner("bad", err.message || "The request log could not be read."),
    );
  }

  const rows = res.data || [];
  const counts = res.outcomes || {
    total: 0,
    ok: 0,
    failed: 0,
    refused: 0,
    interrupted: 0,
  };
  const names = namesFrom(res);
  const facets = counted?.then((more) => {
    addNames(names, more);
    return more.filters || {};
  });
  if (filters && open) {
    const q = rows.find(
      (r) => r.request_id === open || r.client_request_id === open,
    );
    // After the screen is drawn, so the details open over it.
    if (q) setTimeout(() => showRequest(ctx, q, names));
  }
  const anyNarrowed = Object.values(narrowed).some(Boolean) || !!searchedID;

  const wrap = h("div", { style: { marginTop: "24px" } });

  // Kept, not only drawn: the stream sends fresh counts with every batch.
  const seg = filters ? null : outcomeSeg(ctx, outcome, counts);

  const watch = live
    ? liveControl({
        key: LIVE_KEY,
        label: "Watch for new requests",
        titles: {
          live: "Live: new requests appear here. Click to stop.",
          connecting:
            "Reconnecting to the request log. Click to stop watching.",
          paused: "Paused. Click to see new requests live.",
          stopped:
            "The stream stopped and could not reconnect. Click to try again, " +
            "or reload the page.",
        },
      })
    : null;
  const controls = [
    seg ? seg.el : null,
    watch ? watch.el : null,
    trail,
    csvButton("Download all matching requests as CSV", () =>
      api.download("/v1/requests", params),
    ),
  ];
  // Without a title the log is the screen, so its controls are the screen's
  // and sit beside the page title on a wide screen.
  wrap.append(title ? sectionHead(title, controls) : listHead(null, controls));

  if (filters) {
    wrap.append(
      narrowRow(ctx, narrowed, facets, names, idSearch(ctx, searchedID)),
    );
  }

  // Both empty states still watch: someone may be waiting for their first
  // request.
  if (!counts.total && !anyNarrowed) {
    const waiting = watch && watch.on;
    wrap.append(
      emptyState(
        waiting
          ? "No requests yet in this period"
          : "No requests in this period",
        waiting
          ? "New requests appear here as they arrive."
          : "Pick a longer period, or check that a client points at this " +
              "gateway.",
      ),
    );
    attachLive(null);
    return wrap;
  }

  const log = rows.length
    ? requestTable(ctx, rows, names, hide, { rank })
    : null;
  wrap.append(
    log ||
      (searchedID
        ? emptyState(
            "No request has this ID",
            "Check the ID. Every period is searched, but the other " +
              "filters still apply.",
          )
        : emptyState(
            filters
              ? "No requests match these filters"
              : "No requests match this filter",
            filters
              ? "Clear some, or pick a longer period."
              : "Pick a different outcome above, or a longer period.",
          )),
  );

  const tail = pageOrNote(rows.length, PAGE, rank, "requests", () =>
    pageMore(
      PAGE,
      res.next_before,
      async (before) => {
        const next = await api.requests({ ...params, before });
        addNames(names, next);
        return next;
      },
      rows,
      log,
      "That is the whole period.",
    ),
  );
  if (tail) wrap.append(tail);
  attachLive(log);
  return wrap;

  /** attachLive keeps this section up to date from the stream. `log` is the
   *  table, or null. */
  function attachLive(log) {
    if (!watch) return;
    const ranked = rank.by !== "";

    // The stream takes the narrowing but not the paging: it sends rows after
    // the newest one shown. With `after` 0 the control plane starts at the
    // log's end instead of replaying the window.
    const listen = {
      org_id: ctx.orgID,
      since: win.since,
      outcome,
      ...narrowed,
      ...scope,
      // A ranked page's first row is not the newest, so it starts at the end.
      after: rows.length && !ranked ? rows[0].id : 0,
    };

    // A ranked page is refetched, as the control plane decides where a new
    // row ranks.
    const rerank = throttled(async () => {
      // The stream keeps the counts, so they are not counted again.
      const next = await api.requests({ ...params, outcomes: "0" });
      addNames(names, next);
      rows.splice(0, rows.length, ...(next.data || []));
      log.redraw();
    }, REFRESH_MS);
    ctx.onTeardown(rerank.stop);

    function arrived(payload) {
      if (payload.next_after) listen.after = payload.next_after;
      if (seg && payload.outcomes) seg.retally(payload.outcomes);
      // Labels come only for things newer than this screen.
      addNames(names, payload);

      const fresh = payload.data || [];
      if (!fresh.length) return;
      if (!log) {
        // No table to add to, so redraw once.
        ctx.reload();
        return;
      }
      if (ranked) {
        rerank();
        return;
      }
      // Newest first. A row committed late goes where its id belongs.
      for (const q of fresh) {
        q.fresh = true;
        const at = rows.findIndex((r) => r.id < q.id);
        rows.splice(at < 0 ? rows.length : at, 0, q);
      }
      log.redraw();
      // Left on, the mark would light up again on the next sort.
      setTimeout(() => {
        for (const q of fresh) delete q.fresh;
        log.redraw();
      }, FRESH_MS);
    }

    followRequests(ctx, watch, () => api.requestStream(listen), {
      onRequests: arrived,
    });
  }
}

/** statusCell is a log's status: the pill, its code beside it, any tag
 *  after that, and any message cut to one line under it. */
export function statusCell(badge, code, message, tag = null) {
  return h(
    "div",
    { class: "stack" },
    h(
      "div",
      { class: "row-tight nowrap" },
      badge,
      h("span", { class: "mono faint tiny" }, code),
      tag,
    ),
    message
      ? h(
          "span",
          { class: "muted small", title: message },
          oneLine(message, 90),
        )
      : null,
  );
}

/** requestTable is a page of the log, also used by a session's screen.
 *  `opts` is merged into the table's options, such as the log's ranking. */
export function requestTable(ctx, rows, names, hide, opts = {}) {
  const columns = [
    {
      label: "When",
      shrink: true,
      rank: "",
      sortKey: (q) => timeKey(q.created_at),
      sortDir: "desc",
      cell: (q) => when(q.created_at),
    },
    {
      // The message sits under the status: most rows have none, and an empty
      // column pushes the numbers off the screen.
      label: "Status",
      sortKey: (q) => q.status,
      cell: (q) => {
        const [label, tone] = outcomeMeaning(q);
        return statusCell(
          pill(label, tone),
          String(q.status),
          q.error || q.note,
          // In the status, not the model, so it shows on a model's own
          // screen, where a mirrored model's rows are often all copies.
          q.mirror ? mirrorTag() : null,
        );
      },
    },
    hide.model
      ? null
      : {
          label: "Model",
          shrink: true,
          sortKey: (q) => q.alias,
          cell: (q) => (q.alias ? h("span", {}, q.alias) : dash()),
        },
    hide.key
      ? null
      : {
          label: "Key",
          shrink: true,
          sortKey: (q) => names.keys[q.key_id] || q.key_id || null,
          cell: (q) =>
            q.key_id
              ? h(
                  "span",
                  { class: "muted nowrap" },
                  names.keys[q.key_id] || q.key_id,
                )
              : h("span", { class: "faint" }, "No key"),
        },
    hide.project
      ? null
      : {
          label: "Project",
          shrink: true,
          sortKey: (q) => names.projects[q.project_id] || q.project_id || null,
          cell: (q) =>
            q.project_id
              ? h(
                  "span",
                  { class: "muted nowrap" },
                  names.projects[q.project_id] || q.project_id,
                )
              : h("span", { class: "faint" }, "No project"),
        },
    {
      label: "Tokens",
      num: true,
      shrink: true,
      rank: "tokens",
      sortKey: (q) => q.input_tokens + q.output_tokens,
      sortDir: "desc",
      cell: (q) =>
        q.input_tokens + q.output_tokens
          ? h(
              "span",
              { class: "nowrap muted" },
              tokens(q.input_tokens, q.output_tokens),
            )
          : dash(),
    },
    {
      label: "Cost (CHF)",
      num: true,
      shrink: true,
      rank: "cost",
      sortKey: (q) => q.cost_micros || null,
      sortDir: "desc",
      cell: (q) =>
        q.cost_micros
          ? h(
              "span",
              { class: "nowrap" },
              amount(q.cost_micros),
              // Marked, as someone will check it against an invoice.
              q.estimated ? h("span", { class: "faint" }, "~") : null,
            )
          : dash(),
    },
    {
      // First token rather than total: it is the wait a developer feels. The
      // total is on hover.
      label: "First token",
      num: true,
      shrink: true,
      rank: "ttft",
      sortKey: (q) => q.ttft_ms || null,
      sortDir: "desc",
      cell: (q) =>
        q.ttft_ms
          ? h(
              "span",
              { class: "nowrap muted", title: `${ms(q.latency_ms)} in total` },
              ms(q.ttft_ms),
            )
          : h(
              "span",
              { class: "faint", title: `${ms(q.latency_ms)} in total` },
              "-",
            ),
    },
  ].filter(Boolean);

  return table(columns, rows, {
    emptyTitle: "Nothing here",
    rowClass: (q) => (q.fresh ? "row-new" : null),
    pick: (q) => showRequest(ctx, q, names),
    pickTitle: "Request details",
    ...opts,
  });
}

/** mirrorTag marks a copy a router's mirror step sent. */
function mirrorTag() {
  return h(
    "span",
    {
      class: "pill",
      title: "A copy a router's mirror step sent. The client never saw it.",
    },
    "Mirror",
  );
}

// idSearch finds a request by its id or the client's own. It searches every
// period: someone holding an id rarely knows the day.
function idSearch(ctx, value) {
  const apply = (e) => {
    const id = e.target.value.trim();
    if (id === value) return;
    remember(ID_KEY, id);
    ctx.reload();
  };
  return h("input", {
    class: "input toolbar-search",
    type: "search",
    placeholder: "Find by request ID",
    "aria-label": "Find by request ID",
    autocomplete: "off",
    spellcheck: "false",
    value,
    onChange: apply,
    // A search box's clear button fires this, not a change event.
    onSearch: apply,
  });
}

// showRequest shows every recorded field of one request, and links to its
// session, since one call says little about the task.
export function showRequest(ctx, q, names) {
  const [label, , why] = outcomeMeaning(q);
  const recorded = [
    // The outcome is the title: a stream that stopped halfway was still
    // sent a 200.
    ["Status", String(q.status)],
    [
      "Key",
      q.key_id
        ? link(ctx, path`/keys/${q.key_id}`, names.keys[q.key_id] || q.key_id)
        : "No key",
    ],
    [
      "Project",
      q.project_id
        ? link(
            ctx,
            path`/projects/${q.project_id}`,
            names.projects[q.project_id] || q.project_id,
          )
        : "No project",
    ],
    [
      "User",
      q.user_id
        ? userFact(ctx, q.user_id, names.users[q.user_id] || q.user_id)
        : "No user",
    ],
    // Rows from before v0.7.0 have no id.
    ["Request ID", q.request_id || "-"],
    // A copy shares the id of the request it copied.
    q.mirror ? ["Sent by", "A router's mirror step, as a copy"] : null,
    // Most clients send no id of their own.
    q.client_request_id ? ["Client request ID", q.client_request_id] : null,
    [
      "Input tokens",
      num(q.input_tokens) +
        // Cached tokens have their own rate, so the cost needs them.
        (q.cached_input_tokens
          ? ` (${num(q.cached_input_tokens)} from the provider's cache)`
          : "") +
        (q.cache_write_tokens
          ? ` (${num(q.cache_write_tokens)} written to it)`
          : "") +
        (q.estimated ? " (estimated)" : ""),
    ],
    [
      "Output tokens",
      num(q.output_tokens) + (q.estimated ? " (estimated)" : ""),
    ],
    q.audio_ms
      ? [
          "Audio",
          // Rounded up to the second, as it is billed.
          duration(Math.ceil(q.audio_ms / 1000) * 1000) +
            (q.estimated ? " (estimated)" : ""),
        ]
      : null,
    ["Cost", money(q.cost_micros) + (q.estimated ? " (estimated)" : "")],
    ["First token", ms(q.ttft_ms)],
    ["Duration", ms(q.latency_ms)],
    ["Streamed", q.stream ? "yes" : "no"],
    ["Interrupted", q.canceled ? "yes" : "no"],
  ].filter(Boolean);
  const actions = (close) => [
    h("button", { class: "btn", onClick: close }, "Close"),
    q.session_key
      ? h(
          "button",
          {
            class: "btn",
            title: "All requests in the same session",
            onClick: () => ctx.navigate(path`/sessions/${q.id}`),
          },
          "View its session",
        )
      : null,
  ];

  // Where the time went comes first: it is why most people open this.
  const steps = flameChart(q.spans, q.latency_ms);

  modal({
    title: label,
    subtitle: [
      `${q.alias || "No model"} · `,
      q.mirror ? "Mirror copy · " : null,
      when(q.created_at, { cls: null }),
    ],
    actions,
    wide: true,
    body: h(
      "div",
      { class: "stack", style: { gap: "16px" } },
      h("div", { class: "muted" }, why),
      steps
        ? h(
            "div",
            { class: "stack", style: { gap: "8px" } },
            h(
              "div",
              { class: "flame-head" },
              h("div", { class: "stat-label" }, "Where the time went"),
              h(
                "span",
                { class: "muted", style: { fontSize: "12px" } },
                `${ms(q.latency_ms)} in total`,
              ),
            ),
            steps,
          )
        : null,
      q.error
        ? textBlock(
            // Nobody was told about a copy's failure.
            q.mirror ? "Why the copy failed" : "What the client was told",
            q.error,
          )
        : null,
      // What went wrong on the way to an answer that was still served, such as
      // a router falling back.
      q.note ? textBlock("On the way to the answer", q.note) : null,
      h(
        "div",
        { class: "stack", style: { gap: "4px" } },
        recorded.map(([k, v]) =>
          h(
            "div",
            { class: "row" },
            h("span", { class: "stat-label", style: { minWidth: "140px" } }, k),
            h("span", { class: "muted", style: { fontSize: "12px" } }, v),
          ),
        ),
      ),
    ),
  });
}

// textBlock is whole and selectable, as people paste it to someone else.
function textBlock(title, text) {
  return h(
    "div",
    { class: "stack", style: { gap: "4px" } },
    h("div", { class: "stat-label" }, title),
    h(
      "pre",
      {
        class: "key-value",
        style: { whiteSpace: "pre-wrap", userSelect: "text", margin: 0 },
      },
      text,
    ),
  );
}
