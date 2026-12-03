// Filters rewrite, gate, pattern-match or send a request to an endpoint
// before it is forwarded.
// A filter that cannot run refuses what it covers, so a broken one must show
// at a glance. Check runs it to show what it does.

import { api, path } from "../api.js";
import {
  h,
  table,
  modal,
  pill,
  stat,
  meter,
  empty,
  rowLink,
  rowNote,
  compact,
  num,
  money,
  amount,
  moneyStat,
  ms,
  icons,
  aliasProblem,
  takenProblem,
  currentRange,
  chartWindow,
  rangePicker,
  isAdmin,
  plural,
  pct,
  field,
  modeTiles,
  rowActions,
  listHead,
  sectionHead,
  dash,
  trafficSummary,
  formModal,
  busyButton,
  banner,
  link,
  deleteButton,
  card,
  when,
  storedSecret,
} from "../ui.js";
import { areaChart } from "../chart.js";
import { orgNameOf } from "./orgs.js";
import { facts, guardrailLinks, routerLinks } from "./detail.js";
import { usedBy } from "./router-tree.js";
import { tryFilter } from "./try.js";
import { canDecide, deciderHint, readerSelect } from "./route-step.js";

const DELETE_WARNING =
  "A filter still used by a guardrail or a router cannot be " +
  "deleted. Take it out of those first; the error lists them.";

export async function filtersView(ctx) {
  const since = currentRange();
  const [res, models] = await Promise.all([
    api.filters(ctx.orgID, { stats: true, since }),
    api.models(ctx.orgID).then((r) => r.data || []),
  ]);
  const filters = res.data || [];
  const stats = res.stats || {};
  // A subscription model only answers its caller's own sign-in, so no
  // filter can run on it.
  const readers = models.filter(canDecide);
  const canEdit = isAdmin(ctx);
  ctx.setSubtitle(`${filters.length} ${plural(filters.length, "filter")}`);

  const head = listHead(
    null,
    [rangePicker(ctx, { since })],
    canEdit && {
      label: "Create filter",
      onClick: () => editFilter(ctx, null, readers),
    },
  );

  const known = new Set(models.map((m) => m.alias));
  const rows = table(
    [
      {
        label: "Alias",
        sortKey: (f) => f.alias,
        cell: (f) =>
          h(
            "div",
            { class: "stack" },
            rowLink(
              ctx,
              path`/filters/${f.alias}`,
              h("strong", {}, f.alias),
              "What this filter did to real requests",
            ),
            rowNote(f.description),
          ),
      },
      {
        label: "Mode",
        shrink: true,
        sortKey: (f) => modeName(f),
        cell: (f) => h("div", { class: "row-tight" }, modePills(f)),
      },
      {
        label: "Deciding model",
        shrink: true,
        sortKey: (f) => (usesModel(f) ? f.model : null),
        cell: (f) => {
          // A pattern or endpoint filter runs no model, so show what it holds.
          if (mode(f) === "endpoint") {
            return h("span", { class: "faint nowrap" }, "Endpoint, no model");
          }
          if (!usesModel(f)) {
            const rules = (f.rules || []).length;
            return h(
              "span",
              { class: "faint nowrap" },
              `${rules} ${plural(rules, "rule")}, no model`,
            );
          }
          return known.has(f.model)
            ? h("span", { class: "muted" }, f.model)
            : h(
                "div",
                { class: "row-tight" },
                h("span", { class: "muted" }, f.model),
                pill("Missing", "bad"),
              );
        },
      },
      {
        label: "In this period",
        shrink: true,
        sortKey: (f) => stats[f.alias]?.runs || null,
        sortDir: "desc",
        cell: (f) => trafficCell(stats[f.alias]),
      },
      canEdit && {
        label: "",
        shrink: true,
        cell: (f) =>
          rowActions(ctx, f.alias, {
            editTitle: "Edit this filter",
            onEdit: () => editFilter(ctx, f, readers),
            deleteTitle: "Delete this filter",
            body: DELETE_WARNING,
            confirmLabel: "Delete filter",
            remove: () => api.deleteFilter(ctx.orgID, f.alias),
          }),
      },
    ].filter(Boolean),
    filters,
    {
      emptyTitle: "No filters yet",
      emptyBody:
        "Filters can block or rewrite prompts for improved privacy and " +
        "security.",
      ctx,
      open: (f) => path`/filters/${f.alias}`,
    },
  );

  // A filter alone changes nothing, so the list says where one is used.
  const note = h(
    "div",
    { class: "hint", style: { marginTop: "14px" } },
    "Filters are used inside ",
    link(ctx, "/projects", "Guardrails"),
    " and ",
    link(ctx, "/routers", "Routers"),
    ".",
  );

  return h("div", {}, head, rows, note);
}

// A filter from before modes existed has none, and it rewrote.
function mode(f) {
  return ["gate", "pattern", "endpoint"].includes(f.mode) ? f.mode : "rewrite";
}

function usesModel(f) {
  return mode(f) !== "pattern" && mode(f) !== "endpoint";
}

// What an endpoint filter looks for, in one line.
function endpointWhat(e) {
  const what = (e.entities || []).length
    ? e.entities.join(", ")
    : "everything the endpoint knows";
  return `${what} (${e.language})`;
}

// What a filter does, as its screen and the try dialog show it.
function filterText(f) {
  if (usesModel(f)) return { label: "Instruction", text: f.prompt };
  if (mode(f) === "endpoint") {
    const e = f.endpoint || {};
    return {
      label: "Looks for",
      text:
        endpointWhat(e) +
        ((e.refuse || []).length ? `\nRefuses on ${e.refuse.join(", ")}` : ""),
    };
  }
  return { label: "Rules", text: formatRules(f.rules) };
}

function modeName(f) {
  return MODES.find((m) => m.value === mode(f)).name;
}

// A gate in shadow enforces nothing, so Shadow gets its own pill.
export function modePills(f) {
  const tone =
    { gate: "accent", pattern: "good", endpoint: "good" }[mode(f)] || "";
  return [
    pill(modeName(f), tone),
    f.shadow ? pill("Shadow", "warn") : null,
  ].filter(Boolean);
}

function trafficCell(st) {
  if (!st || !st.runs) return trafficSummary(0);
  const refusalRate = st.refused / st.runs;
  const tone = refusalRate >= 0.05 ? "warn" : "";
  return trafficSummary(
    st.runs,
    plural(st.runs, "run"),
    st.errored > 0
      ? pill(`${num(st.errored)} could not run`, "bad")
      : st.refused > 0
        ? pill(`${pct(st.refused, st.runs)} refused`, tone)
        : null,
    [ms(st.latency_median_ms), " added · ", money(st.cost_micros)],
  );
}

// Before and after: only the reader can judge whether the right things were
// removed.
function report(probe) {
  modal({
    wide: true,
    title: `Check - ${probe.alias}`,
    subtitle: !probe.ok
      ? probe.shadow
        ? "This filter cannot run. It is in shadow, so requests go on as sent."
        : "This filter would refuse every request its guardrails cover."
      : probe.mode === "gate"
        ? "The gate judged two requests: one it should stop, one it should not."
        : probe.refused
          ? probe.mode === "endpoint"
            ? "The endpoint found a type that refuses. Nothing would be forwarded."
            : "A rule refused the sample. Nothing would be forwarded."
          : probe.mode === "pattern"
            ? "The rules ran on the sample. Real requests with the same text " +
              "get the same result."
            : probe.mode === "endpoint"
              ? "The endpoint read the sample. Check what it found."
              : "The filter ran and returned every segment. Check what it changed.",
    body: h(
      "div",
      {},
      // A check runs even in shadow, where nothing would really happen.
      // Mistaking such a refusal for a real one is costly.
      probe.shadow
        ? banner(
            "warn",
            "This filter is in shadow. Nothing below would be acted on: " +
              "requests go on as sent.",
          )
        : null,
      probe.error
        ? banner("bad", probe.error)
        : probe.refused
          ? banner(
              "warn",
              h(
                "div",
                {},
                (probe.mode === "endpoint"
                  ? "The endpoint found a type that refuses. "
                  : "A rule refused the sample. ") +
                  "A request like this would be dropped with a 403 and this reason:",
              ),
              h(
                "div",
                { class: "prompt-text", style: { marginTop: "8px" } },
                probe.refusal || "REFUSED, no reason given",
              ),
              h(
                "div",
                { class: "hint" },
                "The samples contain a credential and a client name, so a " +
                  "refusal may be right. But this run cannot show what else " +
                  "would be replaced.",
              ),
            )
          : banner(
              "good",
              probe.mode === "endpoint"
                ? "It answered in the expected format."
                : "It answered in the expected format and returned the whole sample.",
            ),
      (probe.warnings || []).map((w) => banner("warn", w)),
      (probe.verdicts || []).map((v) =>
        h(
          "div",
          { class: "field" },
          h(
            "label",
            {},
            v.expect_refusal
              ? "A credential and a named client"
              : v.images
                ? "Ordinary source code and a test image"
                : "Ordinary source code",
            " ",
            pill(
              v.refused ? "Refused" : "Allowed",
              v.refused === v.expect_refusal ? "good" : "warn",
            ),
            // A gate right on both halves at 55% cannot tell them apart; the
            // pill alone hides that.
            v.confidence
              ? h(
                  "span",
                  { class: "muted", style: { marginLeft: "8px" } },
                  `${Math.round(v.confidence * 100)}% sure`,
                )
              : null,
          ),
          v.sent.map((sent) => h("div", { class: "prompt-text" }, sent)),
          v.reason
            ? h(
                "div",
                {},
                h(
                  "div",
                  { class: "hint" },
                  "the gate's reason, shown to the sender",
                ),
                h("div", { class: "prompt-text" }, v.reason),
              )
            : h(
                "div",
                { class: "hint" },
                v.refused
                  ? "Refused with no reason given."
                  : "Allowed through untouched.",
              ),
        ),
      ),
      (probe.hits || []).length
        ? h(
            "div",
            { class: "field" },
            h("label", {}, "Rules that matched"),
            h(
              "div",
              { class: "stack", style: { gap: "4px" } },
              probe.hits.map((hit) =>
                h(
                  "div",
                  { class: "row-tight" },
                  h("code", { class: "mono" }, hit.rule),
                  pill(
                    `${hit.matches} ${plural(hit.matches, "match", "matches")}`,
                    hit.refused ? "bad" : "accent",
                  ),
                  hit.refused ? pill("Refused the request", "bad") : null,
                ),
              ),
            ),
            h(
              "div",
              { class: "hint" },
              "No other rule matched the sample. They may still match real " +
                "traffic.",
            ),
          )
        : null,
      (probe.found || []).length
        ? h(
            "div",
            { class: "field" },
            h("label", {}, "What the endpoint found"),
            foundList(probe.found),
          )
        : null,
      (probe.segments || []).map((seg, i) =>
        h(
          "div",
          { class: "field" },
          h(
            "label",
            {},
            `Sample ${i + 1}`,
            " ",
            seg.changed ? pill("Rewritten", "accent") : pill("Unchanged"),
          ),
          h("div", { class: "prompt-text" }, seg.before),
          h("div", { class: "hint" }, "came back as"),
          h("div", { class: "prompt-text" }, seg.after),
        ),
      ),
      probe.mode === "gate"
        ? h(
            "div",
            { class: "hint", style: { marginTop: "14px" } },
            "A gate answers once per request, so it is checked twice. The " +
              "second check matters most: a gate that refuses ordinary code " +
              "blocks everyone the guardrail covers.",
          )
        : (probe.mode === "pattern" || probe.mode === "endpoint") &&
            !probe.refused
          ? h(
              "div",
              { class: "hint", style: { marginTop: "14px" } },
              "The third sample is ordinary code no filter should touch. " +
                "Anything found in it will also be changed in real source " +
                "code, and nothing will report it.",
            )
          : probe.refused
            ? null
            : h(
                "div",
                { class: "hint", style: { marginTop: "14px" } },
                "The third sample is ordinary code no filter should touch. If " +
                  "it changed, the instruction will also rewrite real source " +
                  "code, and nothing will report it.",
              ),
      probe.total_ms
        ? h(
            "div",
            { class: "hint" },
            "One run took ",
            ms(probe.total_ms),
            probe.cost_micros
              ? [
                  " and cost ",
                  money(probe.cost_micros),
                  ". Every request it covers pays this on top.",
                ]
              : ". Every request it covers waits this long on top.",
          )
        : null,
    ),
  });
}

export async function filterDetailView(ctx) {
  const { win, picker, onZoom } = chartWindow(ctx);
  const [res, routers] = await Promise.all([
    api.filterReport(ctx.orgID, ctx.param, win),
    api
      .routers(ctx.orgID)
      .then((r) => r.data || [])
      .catch(() => []),
  ]);
  const rep = res.report || {};
  const f = res.filter || null;
  const projectNames = res.project_names || {};
  const canEdit = isAdmin(ctx);

  ctx.setTitle(
    ctx.param,
    f ? f.description || "" : `no longer in ${orgNameOf(ctx)}`,
    f ? null : pill("Deleted", "bad"),
  );

  const wrap = h(
    "div",
    {},
    listHead(null, [
      picker,
      f && canEdit
        ? busyButton(
            { title: "Run this filter on a sample" },
            "Check",
            async () => report(await api.checkFilter(ctx.orgID, f.alias)),
          )
        : null,
      f && canEdit
        ? h(
            "button",
            {
              class: "btn",
              title:
                "Send your own prompts through this filter and see why it decided",
              onClick: () => tryFilter(ctx, f, filterText(f)),
            },
            "Try",
          )
        : null,
      f && canEdit
        ? busyButton({ title: "Edit this filter" }, "Edit", async () => {
            const r = await api.models(ctx.orgID);
            editFilter(ctx, f, (r.data || []).filter(canDecide));
          })
        : null,
      f && canEdit
        ? deleteButton(ctx, f.alias, "/filters", {
            title: "Delete this filter",
            body: DELETE_WARNING,
            confirmLabel: "Delete filter",
            remove: () => api.deleteFilter(ctx.orgID, f.alias),
          })
        : null,
    ]),
  );

  for (const banner of detailBanners(rep, f)) wrap.append(banner);

  // Runs lead, as the rest means nothing without them: 100% refused over
  // four runs is a filter nobody has used yet.
  wrap.append(
    h(
      "div",
      { class: "grid grid-4" },
      stat(
        "Runs",
        compact(rep.runs || 0),
        rep.requests
          ? `${pct(rep.runs, rep.requests)} of ${compact(rep.requests)} requests`
          : "no requests in this period",
      ),
      stat(
        f && f.shadow ? "Would refuse" : "Refused",
        pct(rep.refused, rep.runs),
        rep.refused
          ? `${num(rep.refused)} ${plural(rep.refused, "request")} ` +
              (f && f.shadow ? "would have been dropped" : "dropped")
          : "nothing refused",
      ),
      stat(
        "Added wait",
        ms(rep.latency_median_ms || 0),
        `p95 ${ms(rep.latency_p95_ms || 0)}, per request`,
      ),
      moneyStat(
        "Cost",
        rep.cost_micros || 0,
        rep.org_cost_micros
          ? `${pct(rep.cost_micros, rep.org_cost_micros)} of the organisation's bill`
          : "nothing charged yet",
      ),
    ),
  );

  wrap.append(
    card(
      "Traffic",
      rep.runs
        ? // Refusals are rare and would vanish on the same scale.
          areaChart(
            (rep.series || []).map((p) => ({
              ...p,
              failed: p.refused + p.errored,
            })),
            {
              bucket: rep.bucket,
              onZoom,
              title: "Runs over time",
              value: (p) => p.runs,
              // Rules run in the gateway and cost nothing.
              describe: (p) =>
                [
                  `${num(p.runs)} ${plural(p.runs, "run")}` +
                    (p.failed ? ` · ${num(p.failed)} refused or failed` : ""),
                  p.cost_micros ? money(p.cost_micros) : null,
                ].filter(Boolean),
            },
          )
        : empty(
            "Nothing ran in this period",
            f
              ? "No guardrail or router uses this filter, or nothing it " +
                  "covers was called. Widen the period or check the " +
                  "project's guardrails."
              : "This filter no longer exists.",
          ),
      { style: { marginTop: "16px" } },
    ),
  );

  if (f) {
    const inRouters = usedBy(routers, f.alias);
    const inGuardrails = res.guardrails || [];
    wrap.append(
      h(
        "div",
        { class: "grid grid-2", style: { marginTop: "16px" } },
        card(
          "This filter",
          facts([
            ["Mode", h("div", { class: "row-tight" }, modePills(f))],
            usesModel(f) && [
              "Deciding model",
              link(ctx, path`/models/${f.model}`, f.model, "Open this model"),
            ],
            // Members are not shown where the endpoint is.
            f.endpoint?.url && [
              "Endpoint",
              h("span", { class: "mono" }, f.endpoint.url),
            ],
            f.endpoint && ["Runs in", f.endpoint.location || "Not stated"],
            f.endpoint?.score_threshold > 0 && [
              "Ignores below",
              `a score of ${f.endpoint.score_threshold}`,
            ],
            inGuardrails.length > 0 && [
              "In guardrails",
              guardrailLinks(ctx, inGuardrails),
            ],
            inRouters.length > 0 && ["In routers", routerLinks(ctx, inRouters)],
            ["Last changed", when(f.updated_at, { cls: "muted" })],
          ]),
        ),
        card(
          filterText(f).label,
          h("div", { class: "prompt-text" }, filterText(f).text),
        ),
      ),
    );
  }

  // 4% across an organisation can be a whole project's working day.
  if ((rep.projects || []).length > 0) {
    wrap.append(
      h(
        "div",
        { style: { marginTop: "24px" } },
        sectionHead(
          "Decisions",
          h("span", { class: "faint small" }, "refusals by project"),
        ),
        projectTable(ctx, rep.projects, projectNames),
      ),
    );
  }

  return wrap;
}

// These come before the numbers, since each changes what they mean.
function detailBanners(rep, f) {
  const out = [];
  const style = { marginBottom: "16px" };
  if (!f) {
    out.push(
      banner(
        "warn",
        { style },
        "This filter no longer exists. Below is the traffic it saw before " +
          "it was deleted.",
      ),
    );
  } else if (f.shadow) {
    out.push(
      banner(
        "info",
        { style },
        h(
          "div",
          { class: "stack" },
          h(
            "div",
            {},
            h("strong", {}, "This filter is in shadow."),
            " It runs but enforces nothing: the refusals below did not " +
              "happen, the rewrites were discarded, and every request " +
              "reached the model as sent.",
          ),
          h(
            "div",
            {},
            "The cost is real: the generation runs and is charged. When the " +
              "numbers look right, edit the filter and turn shadow off.",
          ),
        ),
      ),
    );
  }
  if (rep.errored > 0) {
    out.push(
      banner(
        "bad",
        { style },
        `${num(rep.errored)} ${plural(rep.errored, "run")} failed. ` +
          (f && f.shadow
            ? "In shadow those requests were still forwarded, but they are " +
              "missing from these numbers."
            : "Those requests were refused, not sent unfiltered. Check " +
              (f && mode(f) === "endpoint"
                ? "this filter's endpoint."
                : "this filter's deciding model.")),
      ),
    );
  }
  if (rep.shadowed > 0 && rep.shadowed < rep.runs) {
    out.push(
      banner(
        "warn",
        { style },
        `${num(rep.shadowed)} of these runs were in shadow: the filter was ` +
          "switched during this period, so the refusal rate mixes both modes.",
      ),
    );
  }
  return out;
}

function projectTable(ctx, projects, names) {
  return table(
    [
      {
        label: "Project",
        cell: (t) =>
          t.project_id
            ? rowLink(
                ctx,
                path`/projects/${t.project_id}`,
                names[t.project_id] || t.project_id,
                "This project's traffic",
              )
            : h("span", { class: "faint" }, "No project"),
      },
      { label: "Runs", shrink: true, num: true, cell: (t) => compact(t.runs) },
      {
        label: "Refused",
        shrink: true,
        cell: (t) => {
          const rate = t.runs ? t.refused / t.runs : 0;
          const tone = rate >= 0.2 ? "bad" : rate >= 0.05 ? "warn" : "";
          return h(
            "div",
            { class: "row-tight" },
            meter(rate, tone),
            h(
              "span",
              { class: "nowrap" },
              `${num(t.refused)} · ${pct(t.refused, t.runs)}`,
            ),
          );
        },
      },
      {
        label: "Rewritten",
        shrink: true,
        num: true,
        cell: (t) => compact(t.rewrote),
      },
      {
        label: "Could not run",
        shrink: true,
        num: true,
        cell: (t) =>
          t.errored
            ? h("span", { class: "pill pill-bad" }, num(t.errored))
            : dash(),
      },
      {
        label: "Cost (CHF)",
        shrink: true,
        num: true,
        cell: (t) =>
          h("span", { class: "nowrap muted" }, amount(t.cost_micros)),
      },
    ],
    projects,
    {
      emptyTitle: "Nobody yet",
      ctx,
      open: (t) => (t.project_id ? path`/projects/${t.project_id}` : null),
    },
  );
}

const MODES = [
  {
    value: "rewrite",
    icon: icons.rewrite,
    name: "Rewrite",
    what: "A model edits the request. Its edit is what gets sent.",
  },
  {
    value: "gate",
    icon: icons.gate,
    name: "Gate",
    what: "A model passes or refuses the request, without editing it.",
  },
  {
    value: "pattern",
    icon: icons.pattern,
    name: "Pattern",
    what: "Regular expressions over the text. No model, no cost.",
  },
  {
    value: "endpoint",
    icon: icons.endpoint,
    name: "Endpoint",
    what: "A service such as Presidio finds names and numbers to replace.",
  },
];

/** For another screen, such as the router editor. onSaved gets the new alias
 *  instead of a reload, so what was typed there survives. */
export function newFilter(ctx, models, onSaved) {
  editFilter(ctx, null, models.filter(canDecide), { onSaved });
}

function editFilter(ctx, existing, readers, { onSaved } = {}) {
  const creating = !existing;
  // No default mode: choosing one is the first question.
  const f = existing || {
    alias: "",
    model: "",
    shadow: false,
    prompt: "",
    description: "",
  };

  const alias = h("input", {
    class: "input mono",
    placeholder: "redact-secrets",
    value: f.alias,
    disabled: !creating,
  });
  const description = h("input", {
    class: "input",
    placeholder:
      "Takes credentials and client names out of anything leaving the cluster",
    value: f.description || "",
  });
  const model = readerSelect(readers, f.model);
  const prompt = h("textarea", { class: "input", rows: "8" });

  const enforceSelect = h(
    "select",
    { class: "select" },
    h(
      "option",
      { value: "shadow", selected: !!f.shadow },
      "Shadow - run, but enforce nothing",
    ),
    h(
      "option",
      { value: "enforce", selected: !f.shadow },
      "Enforcing - act on its answer",
    ),
  );
  const enforceHint = h("div", { class: "hint" });

  // These follow the mode. The example is only swapped while unedited.
  const modelHint = h("div", { class: "hint" });
  const promptHint = h("div", { class: "hint" });
  const costBanner = banner("info");
  const rules = h("textarea", {
    class: "input mono",
    rows: "8",
    spellcheck: "false",
  });
  const rulesHint = h(
    "div",
    { class: "hint" },
    "One per line: a Go regular expression, '=>', then the replacement. " +
      "Or 'REFUSE: reason' to drop the request.",
  );
  rules.value = formatRules(f.rules);

  // An endpoint filter's settings.
  const e = f.endpoint || {};
  // Monospace, since these hold addresses, codes and type names.
  const input = (value, props = {}) =>
    h("input", { class: "input mono", value: value ?? "", ...props });
  const endpointURL = input(e.url, {
    placeholder: "http://presidio-analyzer:3000/analyze",
  });
  const language = input(e.language, {
    placeholder: "de",
    maxlength: "2",
  });
  const location = input(e.location, {
    placeholder: "onprem",
  });
  const entities = input((e.entities || []).join(", "), {
    placeholder: "PERSON, IBAN_CODE, CREDIT_CARD",
  });
  const refuse = input((e.refuse || []).join(", "), {
    placeholder: "CREDIT_CARD",
  });
  const threshold = input(e.score_threshold || "", {
    class: "input",
    type: "number",
    min: "0",
    max: "1",
    step: "0.05",
    placeholder: "0.5",
  });
  // No placeholder: naming Authorization here sends the value without
  // "Bearer ", which is not what an empty field does.
  const authHeader = input(e.auth_header);
  const apiKey = storedSecret(
    f.has_api_key,
    "the endpoint's token",
    "credential",
  );
  const endpointFields = h(
    "div",
    {},
    field(
      "Endpoint",
      endpointURL,
      "Where the gateway sends each request's text, as to Presidio's /analyze. " +
        "It answers where each finding is, and the gateway replaces it with " +
        "its type, such as <PERSON>.",
    ),
    h(
      "div",
      { class: "field-row" },
      field(
        "Language",
        language,
        "Two letters. The endpoint finds names only in languages it has models for.",
      ),
      field(
        "Runs in",
        location,
        "Such as ch or onprem. Location limits apply to it as to a model.",
      ),
    ),
    h(
      "div",
      { class: "field-row" },
      field(
        "Looks for",
        entities,
        "Entity types. Empty asks for all it knows.",
      ),
      field("Refuses on", refuse, "Types that drop the request instead."),
    ),
    // Presidio needs none of these, so they start folded unless one is set.
    h(
      "details",
      {
        class: "fold",
        open: !!(e.score_threshold || e.auth_header || f.has_api_key),
      },
      h("summary", {}, "Advanced options"),
      h(
        "div",
        {},
        field(
          "Ignore below",
          threshold,
          "A score from 0 to 1. Findings the endpoint is less sure of are " +
            "left in. Empty keeps all.",
        ),
        field(
          "Credential",
          apiKey.input,
          h(
            "span",
            {},
            "Only if the endpoint asks for one. The gateway sends it to the " +
              "endpoint. Stored encrypted.",
            apiKey.remove,
          ),
        ),
        field(
          "Header",
          authHeader,
          "For the credential. Empty sends it as a bearer token.",
        ),
      ),
    ),
  );
  const listOf = (el) =>
    el.value
      .split(",")
      .map((v) => v.trim())
      .filter(Boolean);

  // The mode comes first: it decides what the rest of the form means.
  let chosen = creating ? null : mode(f);

  const picker = modeTiles(MODES, chosen, (value) => {
    chosen = value;
    syncMode();
    // Before the dialog is shown, focus does nothing, which is right for an
    // edit's first choice.
    if (creating && !alias.value) alias.focus();
    else picker.change.focus();
  });
  const { tiles, chosenRow, choose } = picker;
  const modeField = h(
    "div",
    { class: "field" },
    h("label", {}, "What it does"),
    tiles,
    chosenRow,
  );
  // Fields only some modes have. Hidden, as they mean nothing in the others.
  const modelField = field("Deciding model", model, modelHint);
  const promptField = field("Instruction", prompt, promptHint);
  const rulesField = field("Rules", rules, rulesHint);
  let saveButton = null;
  const syncMode = () => {
    // Nothing below the tiles, not even Save, until a mode is chosen.
    rest.hidden = chosen === null;
    if (saveButton) {
      saveButton.hidden = chosen === null;
      saveButton.disabled = chosen === null;
    }
    if (chosen === null) return;
    const gate = chosen === "gate";
    const pattern = chosen === "pattern";
    const endpoint = chosen === "endpoint";
    const noModel = pattern || endpoint;
    const shadow = enforceSelect.value === "shadow";
    modelField.style.display = noModel ? "none" : "";
    promptField.style.display = noModel ? "none" : "";
    rulesField.style.display = pattern ? "" : "none";
    endpointFields.style.display = endpoint ? "" : "none";
    // A decision model writes no text, so the API refuses it for a rewrite.
    for (const opt of model.options) {
      const decision =
        readers.find((m) => m.alias === opt.value)?.kind === "decision";
      opt.hidden = opt.disabled = decision && !gate;
      if (opt.disabled && opt.selected) model.value = "";
    }
    for (const group of model.querySelectorAll("optgroup")) {
      group.hidden = [...group.children].every((opt) => opt.hidden);
    }
    // A gate's example suits a decision model too.
    if (prompt.value === "" || EXAMPLES.includes(prompt.value)) {
      prompt.value = gate ? GATE_EXAMPLE : PROMPT_EXAMPLE;
    }
    if (rules.value.trim() === "") rules.value = RULES_EXAMPLE;
    // No model runs for a pattern or endpoint filter, so there is no cost to
    // warn of.
    costBanner.hidden = noModel;
    if (endpoint) {
      enforceHint.textContent = shadow
        ? "Shadow mode just reports and doesn't actually replace or block. " +
          "For testing."
        : "What the endpoint finds is replaced before it reaches the model, " +
          "and a type that refuses drops the request. An endpoint that " +
          "cannot answer refuses too.";
      return;
    }
    if (pattern) {
      enforceHint.textContent = shadow
        ? "Shadow mode just reports and doesn't actually rewrite or block. " +
          "For testing."
        : "Replacements reach the model, and a REFUSE rule drops the request. " +
          "Rules that do not compile refuse too.";
      return;
    }
    modelHint.textContent = gate
      ? [
          "A small, fast model, ideally a local one.",
          deciderHint(readers, model.value, "the gate refuses anything longer"),
        ]
          .filter(Boolean)
          .join(" ")
      : "A small, fast model, ideally a local one. Its context must be at " +
        "least as large as the models it guards.";
    promptHint.textContent = gate
      ? "Say which requests must be refused. The answer format is added for " +
        "you."
      : "Write it as a rule about text. A rewrite filter cannot refuse a " +
        "request; use a gate for that.";
    enforceHint.textContent = shadow
      ? gate
        ? "Shadow mode just reports and doesn't actually block the request. " +
          "For testing."
        : "Shadow mode just reports and doesn't actually rewrite the " +
          "content. For testing."
      : gate
        ? "In enforcing, a refusal drops the request with a 403. A filter " +
          "that cannot run refuses too."
        : "Enforcing actually rewrites the content before it reaches the " +
          "destination.";
    // Shadow costs the same as enforcing, so the banner ignores it.
    costBanner.textContent =
      "Requests are sent to the deciding model, then to the destination " +
      "model. Both count against the same budgets.";
  };
  enforceSelect.addEventListener("change", syncMode);
  model.addEventListener("change", syncMode);
  prompt.value = f.prompt || "";

  // Held back until there is a mode. The alias too: a filter is easier to
  // name once its mode is chosen.
  const rest = h(
    "div",
    {},
    h(
      "div",
      { class: "field-row" },
      field(
        "Alias",
        alias,
        creating
          ? "Lowercase letters, digits and hyphens."
          : "Guardrails use this name, so it cannot change.",
      ),
      field("Description", description),
    ),
    modelField,
    field("Mode", enforceSelect, enforceHint),
    promptField,
    rulesField,
    endpointFields,
    costBanner,
  );

  if (creating) syncMode();
  else choose(chosen);

  ({ button: saveButton } = formModal({
    wide: true,
    title: creating ? "Create filter" : `Edit ${f.alias}`,
    subtitle: creating
      ? "Choose what it does first; the rest of the form depends on it. " +
        "It runs on every request its guardrails cover, and wherever a " +
        "router's filter step names it."
      : "It runs on every request its guardrails cover, and wherever a " +
        "router's filter step names it.",
    body: h("form", {}, modeField, rest),
    submitLabel: creating ? "Create filter" : "Save",
    done: () => {
      if (onSaved) onSaved(alias.value.trim());
      return creating ? "Filter created" : "Filter saved";
    },
    ctx: onSaved ? null : ctx,
    submit: async () => {
      // Checked here: with an empty alias the request never reaches the
      // handler that could say so.
      const problem =
        aliasProblem(alias.value.trim()) ||
        (creating &&
          takenProblem(
            (await api.filters(ctx.orgID)).data,
            alias.value.trim(),
            "filter",
          ));
      if (problem) {
        alias.focus();
        throw new Error(problem);
      }
      const pattern = chosen === "pattern";
      const endpoint = chosen === "endpoint";
      const noModel = pattern || endpoint;
      const credential = endpoint ? apiKey.read() : undefined;
      // Only this mode's fields are sent; the others stay in the form.
      await api.putFilter(ctx.orgID, alias.value.trim(), {
        model: noModel ? "" : model.value,
        mode: chosen,
        shadow: enforceSelect.value === "shadow",
        prompt: noModel ? "" : prompt.value,
        rules: pattern ? parseRules(rules.value) : [],
        endpoint: endpoint
          ? {
              url: endpointURL.value.trim(),
              language: language.value.trim(),
              location: location.value.trim(),
              entities: listOf(entities),
              refuse: listOf(refuse),
              score_threshold: Number(threshold.value) || 0,
              auth_header: authHeader.value.trim(),
            }
          : null,
        ...(credential === undefined ? {} : { api_key: credential }),
        description: description.value.trim(),
      });
    },
  }));
  syncMode(); // again, now that Save is there
  if (creating) tiles.firstChild.focus();
}

// foundList shows which types an endpoint found, and which refused.
function foundList(found) {
  return h(
    "div",
    { class: "stack", style: { gap: "4px" } },
    found.map((hit) =>
      h(
        "div",
        { class: "row-tight" },
        h("code", { class: "mono" }, hit.type),
        pill(`${hit.count}×`, hit.refused ? "bad" : "accent"),
        hit.refused ? pill("Refused the request", "bad") : null,
      ),
    ),
  );
}

// Same form as `keera filter add --rules`, so a list in a file pastes in
// unchanged.
function formatRules(list) {
  const rules = list || [];
  const width = rules.reduce((w, r) => Math.max(w, r.pattern.length), 0);
  return rules
    .map((r) => {
      const answer = r.refuse
        ? "REFUSE" + (r.reason ? ": " + r.reason : "")
        : r.replace || "";
      return r.pattern.padEnd(width) + " => " + answer;
    })
    .join("\n");
}

// Splits at the last arrow: the left side is an expression, the right a
// literal. A line without an arrow is refused, not read as "delete every
// match". The control plane checks the expressions.
function parseRules(text) {
  const out = [];
  text.split("\n").forEach((raw, i) => {
    const line = raw.trim();
    if (line === "" || line.startsWith("#")) return;
    const at = line.lastIndexOf("=>");
    if (at < 0) {
      throw new Error(
        `Line ${i + 1} has no "=>". A rule is an expression, then "=>", then ` +
          `what each match becomes, or "REFUSE" to drop the request: ${line}`,
      );
    }
    const pattern = line.slice(0, at).trim();
    const answer = line.slice(at + 2).trim();
    const reason = cutRefusal(answer);
    out.push(
      reason === null
        ? { pattern, replace: answer }
        : { pattern, refuse: true, reason },
    );
  });
  if (!out.length) {
    throw new Error(
      'Add at least one rule: an expression, then "=>", then what each match becomes.',
    );
  }
  return out;
}

// Mirrors the CLI: REFUSE or REFUSED, alone or followed by ':' or a space and
// the reason. null means a replacement, even one that starts with the word.
function cutRefusal(s) {
  if (s.slice(0, 6).toUpperCase() !== "REFUSE") return null;
  let rest = s.slice(6);
  if (rest === "") return "";
  if (rest[0] === "D" || rest[0] === "d") {
    rest = rest.slice(1);
    if (rest === "") return "";
  }
  for (const sep of [":", " ", "\t"]) {
    if (rest.startsWith(sep)) return rest.slice(1).trim();
  }
  return null;
}

// Patterns suit shapes, not judgements.
const RULES_EXAMPLE = `(?i)\\bsk-[a-z0-9]{20,}\\b     => <API-KEY>
[\\w.+-]+@[\\w-]+\\.[\\w.]+      => <EMAIL>
(?i)\\bexport all customers\\b => REFUSE: that moves the customer list out`;

// A gate cannot remove anything, so it says what may not go. One sentence
// works best on small chat models and decision models alike; see
// https://docs.keera.ch/manage/filters/#create-a-rewrite-or-gate-filter.
const GATE_EXAMPLE = `Refuse requests containing real customer data or credentials.`;

const PROMPT_EXAMPLE = `Replace passwords and API keys with <CREDENTIAL>, and \
customer names with <CLIENT>.`;

// A prompt equal to one of EXAMPLES is unedited and may be swapped.
const EXAMPLES = [PROMPT_EXAMPLE, GATE_EXAMPLE];
