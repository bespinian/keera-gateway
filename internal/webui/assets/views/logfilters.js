// The filters and rankings the request log and the session list share.
// Readers move between the two mid-question, so the choices carry over.

import { h, num, remembered, remember } from "../ui.js";
import { statusLabel } from "../status.js";

export function namesFrom(res) {
  return {
    keys: res.key_names || {},
    projects: res.project_names || {},
    users: res.user_names || {},
  };
}

export function addNames(names, res) {
  for (const [kind, more] of Object.entries(namesFrom(res))) {
    Object.assign(names[kind], more);
  }
}

// "All" leads: often the answer is that the calls were served, which a log
// of failures cannot show.
//
// On a session list, a lens keeps the tasks with at least one such request,
// and "Success" the tasks where every request was.
const OUTCOMES = [
  { key: "", label: "All", of: (c) => c.total },
  { key: "ok", label: "Success", of: (c) => c.ok },
  { key: "failed", label: "Failed", of: (c) => c.failed },
  { key: "refused", label: "Refused", of: (c) => c.refused },
  { key: "interrupted", label: "Interrupted", of: (c) => c.interrupted },
];

// Remembered on its own: only an entity's screen offers the outcome. The
// Requests and Sessions screens filter by status instead.
const OUTCOME_KEY = "keera.log.outcome";

// One list, so reading, drawing and clearing cannot drift apart. A session's
// status is that of its last request.
const NARROWINGS = [
  {
    param: "status",
    facet: "statuses",
    label: "All statuses",
    aria: "Status",
    name: statusFilterLabel,
    options: statusOptions,
  },
  { param: "alias", facet: "models", label: "All models", aria: "Model" },
  {
    param: "project_id",
    facet: "projects",
    label: "All projects",
    aria: "Project",
    name: (v, names) => names.projects[v] || v,
  },
  {
    param: "key_id",
    facet: "keys",
    label: "All keys",
    aria: "Key",
    name: (v, names) => names.keys[v] || v,
  },
  {
    param: "user_id",
    facet: "users",
    label: "All users",
    aria: "User",
    name: (v, names) => names.users[v] || v,
  },
  // Only the request log: a session is what a client sent.
  {
    param: "origin",
    facet: "origins",
    label: "Clients and mirrors",
    aria: "Sent by",
    name: (v) => (v === "mirror" ? "Mirror copies" : "Sent by clients"),
    logOnly: true,
  },
];

// Status classes, above the exact statuses: people ask "did anything fail"
// without knowing the code. The control plane reads `value` as a class;
// `holds` splits the facet counts the same way.
const STATUS_CLASSES = [
  { value: "5xx", label: "Server errors (5xx)", holds: (s) => s >= 500 },
  {
    value: "4xx",
    label: "Client errors (4xx)",
    holds: (s) => s >= 400 && s < 500,
  },
  { value: "2xx", label: "Success (2xx)", holds: (s) => s >= 200 && s < 300 },
];

function statusFilterLabel(v) {
  const cls = STATUS_CLASSES.find((c) => c.value === v);
  return cls ? cls.label : `${v} - ${statusLabel(Number(v))}`;
}

// statusOptions lists a class only when the window has rows in it.
function statusOptions(counts, selected) {
  const groups = STATUS_CLASSES.map((c) => ({
    ...c,
    count: counts.reduce(
      (n, f) => (c.holds(Number(f.value)) ? n + Number(f.count) : n),
      0,
    ),
  })).filter((c) => c.count > 0 || c.value === selected);

  const exact = counts.map((c) =>
    h(
      "option",
      { value: c.value, selected: c.value === selected },
      `${statusFilterLabel(c.value)} (${num(c.count)})`,
    ),
  );
  // Kept with (0), as in narrowSelect.
  if (
    selected &&
    !groups.some((c) => c.value === selected) &&
    !counts.some((c) => c.value === selected)
  ) {
    exact.unshift(
      h(
        "option",
        { value: selected, selected: true },
        `${statusFilterLabel(selected)} (0)`,
      ),
    );
  }

  return [
    groups.length
      ? h(
          "optgroup",
          { label: "Groups" },
          groups.map((c) =>
            h(
              "option",
              { value: c.value, selected: c.value === selected },
              `${c.label} (${num(c.count)})`,
            ),
          ),
        )
      : null,
    exact.length ? h("optgroup", { label: "Exact status" }, exact) : null,
  ].filter(Boolean);
}

/** narrowings leaves out the user filter for a member, and the request
 *  log's own filters elsewhere. */
function narrowings(ctx, log) {
  return NARROWINGS.filter(
    (n) =>
      (n.param !== "user_id" || ctx.state.me.can_admin_org) &&
      (log || !n.logOnly),
  );
}

const narrowKey = (param) => "keera.log." + param;

/** readNarrowing reads the remembered filters. `log` adds the request log's
 *  own. */
export function readNarrowing(ctx, { log = false } = {}) {
  const out = {};
  for (const n of narrowings(ctx, log))
    out[n.param] = remembered(narrowKey(n.param)) || "";
  return out;
}

function clearNarrowing() {
  for (const n of NARROWINGS) remember(narrowKey(n.param), null);
}

/** setOutcome points the log at the rows a failure pill counted. */
export function setOutcome(outcome) {
  remember(OUTCOME_KEY, outcome);
}

/** openFailed points the Requests screen at the dashboard's 5xx rows. It
 *  clears the other filters, which would show fewer rows than the count. */
export function openFailed() {
  clearNarrowing();
  remember(narrowKey("status"), "5xx");
}

export function currentOutcome() {
  return remembered(OUTCOME_KEY) || "";
}

/** outcomeSeg is the row of lenses with their counts. `retally` takes fresh
 *  counts from the stream, not a running total, so they cannot drift. A
 *  screen that holds every row filters them itself through onPick, rather
 *  than loading them again. */
export function outcomeSeg(ctx, outcome, counts, onPick = null) {
  const shown = { ...counts };
  const tallies = new Map();
  const mark = () => {
    for (const [oc, { button }] of tallies) {
      button.setAttribute("aria-pressed", String(oc.key === outcome));
      button.disabled = oc.key !== outcome && oc.of(shown) === 0;
    }
  };
  const el = h(
    "div",
    { class: "seg" },
    OUTCOMES.map((oc) => {
      const tally = h("span", { class: "faint" }, num(oc.of(counts)));
      const button = h(
        "button",
        {
          "aria-pressed": String(oc.key === outcome),
          disabled: oc.key !== outcome && oc.of(counts) === 0,
          onClick: () => {
            setOutcome(oc.key);
            if (!onPick) return ctx.reload();
            outcome = oc.key;
            mark();
            onPick(outcome);
          },
        },
        oc.label,
        " ",
        tally,
      );
      tallies.set(oc, { button, tally });
      return button;
    }),
  );
  const retally = (next) => {
    Object.assign(shown, next);
    for (const [oc, { tally }] of tallies)
      tally.textContent = num(oc.of(shown));
    mark();
  };
  return { el, retally };
}

/** narrowRow is the filters of a screen with no scope. Each keeps its value
 *  when another or the range changes, as combining them is the point.
 *
 *  facets may be a promise. Counting a busy organisation's window takes
 *  seconds, so the list need not wait: until the counts come, a set filter
 *  shows its value alone. */
export function narrowRow(ctx, narrowed, facets, names, lead = null) {
  // The filters readNarrowing read, so the log draws its own.
  const list = narrowings(ctx, true).filter((n) => n.param in narrowed);
  const selects = (counts) =>
    list
      .map((n) =>
        narrowSelect(
          ctx,
          n,
          narrowed[n.param],
          counts && (counts[n.facet] || []),
          names,
        ),
      )
      .filter(Boolean);
  const pending = facets instanceof Promise;
  // Its selects lay out as the row's own.
  const slot = h(
    "span",
    { style: { display: "contents" } },
    selects(pending ? null : facets),
  );
  if (pending) {
    // A failure leaves the set filters, so they can still be cleared.
    facets.then(
      (counts) => slot.replaceChildren(...selects(counts || {})),
      () => {},
    );
  }
  return h(
    "div",
    { class: "row", style: { margin: "0 0 12px", flexWrap: "wrap" } },
    lead,
    slot,
    list.some((n) => narrowed[n.param])
      ? h(
          "button",
          {
            class: "btn btn-quiet btn-sm",
            onClick: () => {
              clearNarrowing();
              ctx.reload();
            },
          },
          "Clear",
        )
      : null,
  );
}

/** ranking is a list's ranking, remembered under key, in the form table()
 *  takes as `rank`. */
export function ranking(ctx, key) {
  return {
    by: remembered(key) || "",
    set: (by) => {
      remember(key, by);
      ctx.reload();
    },
  };
}

/** rankedNote goes under a full ranked page. Paging works only in time order,
 *  so the rest is reached by narrowing. */
function rankedNote(count, what) {
  return h(
    "div",
    { class: "hint", style: { marginTop: "12px", textAlign: "center" } },
    `The top ${num(count)} ${what}. Narrow the filters or the period to see ` +
      "others, or sort by time to page through all of them.",
  );
}

/** pageOrNote goes under a log's first page: nothing when it was not full,
 *  the pager in time order, and a note under a ranking, since the cursor
 *  cannot page a ranking. */
export function pageOrNote(count, size, rank, what, pager) {
  if (count < size) return null;
  if (rank.by !== "") return rankedNote(size, what);
  return pager();
}

// narrowSelect lists only the values in the window, with their counts, so
// unused keys do not bury the used ones. A selected value that no longer
// occurs is kept with (0), so the filter still shows as set. A filter with
// fewer than two values is left out, unless it is set.
function narrowSelect(ctx, n, selected, counts, names) {
  if (!selected && (!counts || counts.length < 2)) return null;
  const label = (v) => (n.name ? n.name(v, names) : v);
  // Counts not here yet: only the set value, without one.
  const options = !counts
    ? [h("option", { value: selected, selected: true }, label(selected))]
    : n.options
    ? n.options(counts, selected)
    : counts.map((c) =>
        h(
          "option",
          { value: c.value, selected: c.value === selected },
          `${label(c.value)} (${num(c.count)})`,
        ),
      );
  if (
    counts &&
    !n.options &&
    selected &&
    !counts.some((c) => c.value === selected)
  ) {
    options.unshift(
      h(
        "option",
        { value: selected, selected: true },
        `${label(selected)} (0)`,
      ),
    );
  }
  return h(
    "select",
    {
      class: "select",
      style: { width: "auto" },
      "aria-label": n.aria,
      onChange: (e) => {
        remember(narrowKey(n.param), e.target.value);
        ctx.reload();
      },
    },
    h("option", { value: "" }, n.label),
    options,
  );
}
