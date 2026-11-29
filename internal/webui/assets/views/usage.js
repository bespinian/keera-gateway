// The usage report: who spent what, grouped the way the question was asked.

import { api } from "../api.js";
import {
  h,
  table,
  compact,
  money,
  amount,
  plural,
  rangePicker,
  remembered,
  remember,
  RANGES as SHARED_RANGES,
  csvButton,
  listHead,
  card,
} from "../ui.js";
import { lineChart, axisMoney } from "../chart.js";
import { orgNameOf } from "./orgs.js";

// The table's columns that the chart's views sort by, and the name the first
// column's sort is kept under.
const REQUESTS = "Requests";
const COST = "Cost (CHF)";
const NAME = "name";

const GROUPS = [
  { key: "project", label: "Project" },
  { key: "model", label: "Model" },
  // The Live map draws the same rows.
  { key: "client", label: "Client" },
  { key: "key", label: "Key" },
  { key: "user", label: "User" },
  { key: "day", label: "Day" },
];

const MEASURES = [
  { key: "requests", label: "Requests" },
  { key: "cost", label: "Cost" },
];

const PALETTE = [1, 2, 3, 4, 5, 6].map((i) => `var(--s${i})`);

// Offered only across every organisation: inside one it is a single row.
const ORG_GROUP = { key: "org", label: "Organisation" };

// The shared windows plus a quarter, for chargebacks. Kept apart from the
// shared choice, so a quarter does not carry over to the dashboard.
const RANGES = [
  ...SHARED_RANGES,
  { label: "90d", since: "2160h", long: "Last 90 days" },
];

export async function usageView(ctx) {
  const groups =
    !ctx.orgID && ctx.state.me.unrestricted ? [ORG_GROUP, ...GROUPS] : GROUPS;
  const stored = remembered("keera.usage.group");
  const groupBy = groups.some((g) => g.key === stored) ? stored : "project";
  const since = remembered("keera.usage.range") || "720h";

  const res = await api.usage(ctx.orgID, groupBy, since);
  const rows = res.data || [];
  // Every grouping resolves to a name: raw ids are no use to anyone.
  const names = {
    project: res.project_names || {},
    key: res.key_names || {},
    user: res.user_names || {},
    client: res.client_names || {},
  };
  const fullNames = groupBy === "user" ? res.user_full_names || {} : {};
  const nameOf = (id) => fullNames[id] || names[groupBy]?.[id];
  const total = rows.reduce((a, r) => a + r.cost_micros, 0);
  const requests = rows.reduce((a, r) => a + r.requests, 0);

  // Only served requests are counted, but the cost adds up every row: a
  // refused one may still have paid for a filter or router call.
  ctx.setSubtitle(
    `${compact(requests)} served ${plural(requests, "request")} · ${money(total)}`,
  );

  const head = listHead(null, [
    rangePicker(ctx, since, { ranges: RANGES, key: "keera.usage.range" }),
    csvButton("Download this report as CSV", () =>
      api.download("/v1/usage", {
        org_id: ctx.orgID,
        group_by: groupBy,
        since,
      }),
    ),
  ]);

  // The grouping changes the report, not the screen, so it stays above the
  // chart, as the filters do on Requests.
  const controls = h(
    "div",
    { class: "row", style: { marginBottom: "16px" } },
    h(
      "div",
      { class: "seg" },
      groups.map((g) =>
        h(
          "button",
          {
            "aria-pressed": String(g.key === groupBy),
            onClick: () => {
              remember("keera.usage.group", g.key);
              ctx.reload();
            },
          },
          g.label,
        ),
      ),
    ),
  );

  // A row with no group is real traffic, such as the operator key. A dash
  // would read as a bug.
  const nothing =
    groupBy === "project"
      ? "No project"
      : groupBy === "user"
        ? "No user"
        : groupBy === "client"
          ? "Unidentified client"
          : "-";

  // The busiest groups each get a line and the rest share one.
  const lineName = (l, cost) => {
    if (l.other) return "Other";
    if (groupBy === "day") return cost ? "Spent" : "Served";
    if (!l.group) return nothing;
    if (l.org_id) return `${l.group} · ${orgNameOf(ctx, l.org_id)}`;
    if (groupBy === "org") return orgNameOf(ctx, l.group);
    if (groupBy === "model") return l.group;
    return nameOf(l.group) || "Deleted";
  };
  const chartData = res.chart || {};
  const requestLines = chartData.lines || [];
  const costLines = chartData.cost_lines || [];
  // A group keeps its colour in both views. One that leads only by cost takes
  // a colour no other cost line has.
  const lineKey = (l) => `${l.org_id || ""}/${l.group}`;
  const colours = new Map(
    requestLines
      .filter((l) => !l.other)
      .map((l, i) => [lineKey(l), PALETTE[i]]),
  );
  const free = PALETTE.filter(
    (c) => !costLines.some((l) => colours.get(lineKey(l)) === c),
  );
  for (const l of costLines) {
    if (!l.other && !colours.has(lineKey(l))) {
      colours.set(lineKey(l), free.shift());
    }
  }
  const colourOf = (l) => (l.other ? "var(--faint)" : colours.get(lineKey(l)));

  const chartCard = (measure) => {
    const cost = measure === "cost";
    const picker = h(
      "div",
      { class: "seg" },
      MEASURES.map((m) =>
        h(
          "button",
          {
            "aria-pressed": String(m.key === measure),
            onClick: () => {
              if (m.key === measure) return;
              remember("keera.usage.chart", m.key);
              // Both are in the report already, so only the chart changes.
              shown.replaceWith((shown = chartCard(m.key)));
              // The table follows, so its top rows are the chart's lines.
              // Days stay in date order, a timeline.
              if (groupBy === "day") return;
              const by = m.key === "cost" ? COST : REQUESTS;
              keepSort(by, "desc");
              body.sortBy(by, "desc");
            },
          },
          m.label,
        ),
      ),
    );
    return card(
      cost ? "Cost (CHF)" : "Served requests",
      lineChart(
        chartData.at,
        (cost ? costLines : requestLines).map((l) => ({
          label: lineName(l, cost),
          color: colourOf(l),
          dashed: l.other,
          counts: l.counts,
        })),
        cost
          ? {
              bucket: chartData.bucket,
              value: money,
              axis: axisMoney,
              title: "Cost over time",
              none: "Nothing spent in this period",
            }
          : { bucket: chartData.bucket },
      ),
      { tools: picker, style: { marginBottom: "16px" } },
    );
  };
  const chosen =
    remembered("keera.usage.chart") === "cost" ? "cost" : "requests";
  let shown = chartCard(chosen);

  // The sort carries over to every grouping. The first column is named after
  // the grouping, so it is kept as NAME. Without a choice, the table sorts as
  // the chart does.
  const groupLabel = groups.find((g) => g.key === groupBy).label;
  const keepSort = (label, dir) =>
    remember(
      "keera.usage.sort",
      `${label === groupLabel ? NAME : label}:${dir}`,
    );
  const [keptBy, keptDir] = (remembered("keera.usage.sort") || "").split(":");
  const sortBy =
    keptBy === NAME
      ? groupLabel
      : keptBy || (chosen === "cost" ? COST : REQUESTS);
  const sortDir = keptBy ? keptDir : "desc";

  const label = (r) => {
    if (!r.group) return h("span", { class: "faint" }, nothing);
    if (r.org_id) {
      // Across organisations, two can have a model of the same alias.
      return h(
        "div",
        { class: "stack" },
        h("span", {}, r.group),
        h(
          "span",
          { class: "faint", style: { fontSize: "11px" } },
          orgNameOf(ctx, r.org_id),
        ),
      );
    }
    if (groupBy === "org") {
      return h(
        "div",
        { class: "stack" },
        h("span", {}, orgNameOf(ctx, r.group)),
        h(
          "span",
          { class: "mono faint", style: { fontSize: "11px" } },
          r.group,
        ),
      );
    }
    if (groupBy === "model") return h("span", {}, r.group);
    if (groupBy === "day") return h("span", { class: "mono" }, r.group);
    const named = nameOf(r.group);
    if (!named) {
      // An id with no name is gone, such as a deleted user.
      return h(
        "span",
        { class: "stack" },
        h("span", { class: "faint" }, "Deleted"),
        h(
          "span",
          { class: "mono faint", style: { fontSize: "11px" } },
          r.group,
        ),
      );
    }
    return h(
      "div",
      { class: "stack" },
      h("span", {}, named),
      // Under the name, a user's address, or the id unless it is the name.
      groupBy === "user"
        ? fullNames[r.group]
          ? h(
              "span",
              { class: "faint", style: { fontSize: "11px" } },
              names.user[r.group],
            )
          : null
        : named === r.group
          ? null
          : h(
              "span",
              { class: "mono faint", style: { fontSize: "11px" } },
              r.group,
            ),
    );
  };

  const body = table(
    [
      // So the first column does not jump when the grouping changes.
      {
        label: groupLabel,
        width: "36%",
        cell: label,
        sortKey: (r) =>
          groupBy === "org"
            ? orgNameOf(ctx, r.group)
            : nameOf(r.group) || r.group || "",
      },
      {
        label: REQUESTS,
        width: "16%",
        num: true,
        cell: (r) => compact(r.requests),
        sortKey: (r) => r.requests,
        sortDir: "desc",
      },
      {
        label: "Input tokens",
        width: "16%",
        num: true,
        cell: (r) => compact(r.input_tokens),
        sortKey: (r) => r.input_tokens,
        sortDir: "desc",
      },
      {
        label: "Output tokens",
        width: "16%",
        num: true,
        cell: (r) => compact(r.output_tokens),
        sortKey: (r) => r.output_tokens,
        sortDir: "desc",
      },
      {
        label: COST,
        width: "16%",
        num: true,
        cell: (r) => h("strong", {}, amount(r.cost_micros)),
        sortKey: (r) => r.cost_micros,
        sortDir: "desc",
      },
    ],
    rows,
    {
      // Days open in date order, a timeline.
      sortBy: groupBy === "day" ? null : sortBy,
      sortDir,
      onSort: keepSort,
      emptyTitle: "Nothing in this period",
      emptyBody: "Usage appears here as soon as a request is served.",
    },
  );

  const foot = rows.length
    ? h(
        "div",
        { class: "card", style: { marginTop: "12px" } },
        h(
          "div",
          { class: "card-body row" },
          h("strong", {}, "Total"),
          h("div", { class: "spacer" }),
          h(
            "span",
            { class: "muted" },
            `${compact(requests)} served ${plural(requests, "request")}`,
          ),
          h("strong", {}, money(total)),
        ),
      )
    : null;

  const note = h(
    "div",
    { class: "hint", style: { marginTop: "14px" } },
    "Cost uses the prices set on each model. Only served requests are " +
      "counted, but a refused or failed one can still cost what its filters " +
      "and router spent. Requests cancelled mid-stream are charged an " +
      "estimate, and the log marks them.",
  );

  return h("div", {}, head, controls, shown, body, foot, note);
}
