// The audit log: who changed what. It answers compliance questions, so it
// filters, pages, and downloads as a file.

import { api } from "../api.js";
import {
  h,
  table,
  pill,
  modal,
  emptyState,
  num,
  plural,
  rangePicker,
  dash,
  remembered,
  remember,
  RANGES as SHARED_RANGES,
  loadMore,
  banner,
  csvButton,
  listHead,
  when,
} from "../ui.js";

// The tone says what happened to the target, by the same rule as Keera
// Agents' audit log: accent for new, good for turned on, warn for stopped
// or overridden, bad for gone. Changes stay plain. It goes by the last word
// of the action, so a new action of a known verb is toned without a change.
const TONES = {
  create: "accent",
  passkey_link: "accent",
  sign_in: "good",
  cli_token: "good",
  enable: "good",
  activate: "good",
  grant: "good",
  paid: "good",
  directory_check: "warn",
  sign_out_everywhere: "warn",
  disable: "warn",
  rotate: "warn",
  delete: "bad",
  revoke: "bad",
  clear: "bad",
  remove: "bad",
  failed: "bad",
};

const toneOf = (action) =>
  TONES[action.slice(action.lastIndexOf(".") + 1)] || "";

// The wire keeps `noun.verb`, which filters and exports use. An action
// missing here shows its wire id.
const LABELS = {
  "auth.sign_in": "Signed in",
  "auth.cli_token": "Signed in from the command line",
  "auth.directory_check": "Changed by the directory",
  "auth.switch_org": "Switched organisation",
  "auth.sign_out_everywhere": "Signed out everywhere",
  "org.create": "Organisation created",
  "org.update": "Organisation changed",
  "org.delete": "Organisation deleted",
  "project.create": "Project created",
  "project.update": "Project changed",
  "project.delete": "Project deleted",
  "user.create": "User added",
  "user.set_role": "User role changed",
  "user.disable": "User disabled",
  "user.enable": "User enabled",
  "key.create": "API key issued",
  "key.rename": "API key renamed",
  "key.revoke": "API key revoked",
  "key.rotate": "API key rotated",
  "key.activate": "API key activated",
  "control_key.create": "Control key created",
  "control_key.rename": "Control key renamed",
  "control_key.revoke": "Control key revoked",
  "control_key.rotate": "Control key rotated",
  "passkey.create": "Passkey added",
  "passkey.delete": "Passkey removed",
  "user.passkey_link": "Passkey set-up link created",
  "guardrail.put": "Guardrails changed",
  "guardrail.allow_model": "Model allowed by the organisation",
  "model.put": "Model saved",
  "model.check": "Model checked",
  "model.delete": "Model deleted",
  "model.credential.set": "Model credential set",
  "model.credential.clear": "Model credential removed",
  "mcp_server.put": "MCP server saved",
  "mcp_server.delete": "MCP server deleted",
  "mcp_server.credential.set": "MCP server credential set",
  "mcp_server.credential.clear": "MCP server credential removed",
  "filter.put": "Filter saved",
  "filter.check": "Filter checked",
  "filter.try": "Filter tried",
  "filter.delete": "Filter deleted",
  "router.put": "Router saved",
  "router.check": "Router checked",
  "router.try": "Router tried",
  "router.delete": "Router deleted",
  "billing.account.update": "Billing settings changed",
  "billing.card.remove": "Saved card removed",
  "billing.topup": "Top-up started",
  "billing.grant": "Credit granted",
  "billing.charge.create": "Recurring charge added",
  "billing.charge.delete": "Recurring charge removed",
  "billing.charge.pay": "Charge payment started",
  "billing.payment.paid": "Payment received",
  "billing.payment.failed": "Payment failed",
};

function label(action) {
  return LABELS[action] || action;
}

// Kept apart from the shared range: the audit log is searched over a chosen
// period.
const RANGES = [
  ...SHARED_RANGES,
  { label: "All", since: "", long: "Everything" },
];

const PAGE = 100;

export async function auditView(ctx) {
  // In the session, so it survives a visit to another screen.
  const filter = {
    action: remembered("keera.audit.action") || "",
    actor: remembered("keera.audit.actor") || "",
    since: remembered("keera.audit.since") ?? "720h",
  };

  const params = {
    org_id: ctx.orgID,
    action: filter.action,
    actor: filter.actor,
    since: filter.since,
  };
  const res = await api.audit({ ...params, limit: PAGE });
  const entries = res.data || [];
  const facets = res.filters || { actions: [], actors: [] };

  ctx.setSubtitle(describe(filter, entries.length));

  const set = (key, value) => {
    remember("keera.audit." + key, value);
    ctx.reload();
  };

  const head = listHead(null, [
    rangePicker(
      ctx,
      { since: filter.since },
      {
        ranges: RANGES,
        key: "keera.audit.since",
      },
    ),
    csvButton("Download all matching entries as CSV", () =>
      api.download("/v1/audit", params),
    ),
  ]);

  // On their own row under the head, as on Requests and Sessions.
  const active = filter.action || filter.actor;
  const filters = h(
    "div",
    { class: "row", style: { margin: "0 0 12px", flexWrap: "wrap" } },
    choose(
      "User",
      "All users",
      facets.actors,
      filter.actor,
      (a) => a,
      (v) => set("actor", v),
    ),
    choose("Action", "All actions", facets.actions, filter.action, label, (v) =>
      set("action", v),
    ),
    active
      ? h(
          "button",
          {
            class: "btn btn-quiet btn-sm",
            onClick: () => {
              remember("keera.audit.action", null);
              remember("keera.audit.actor", null);
              ctx.reload();
            },
          },
          "Clear",
        )
      : null,
  );

  const list = entries.length ? auditTable(entries) : null;
  const body =
    list ||
    (active
      ? emptyState(
          "Nothing matches these filters",
          filter.since
            ? "Clear the filters, or pick a longer period."
            : "Clear the filters.",
        )
      : filter.since
        ? emptyState(
            "Nothing recorded in this period",
            "Pick a longer period. Changes made in the panel, the CLI or " +
              "the API show up here.",
          )
        : emptyState(
            "Nothing recorded yet",
            "Changes made in the panel, the CLI or the API show up here.",
          ));

  const wrap = h("div", {}, head, filters, body);

  if (entries.length === PAGE) {
    let before = res.next_before;
    wrap.append(
      loadMore(
        PAGE,
        async () => {
          const next = await api.audit({ ...params, limit: PAGE, before });
          const rows = next.data || [];
          entries.push(...rows);
          list.redraw();
          before = next.next_before;
          return rows.length;
        },
        "That is the whole log.",
      ),
    );
  }

  if (!ctx.state.me.sso) {
    wrap.append(
      banner(
        "warn",
        { style: { marginTop: "16px" } },
        "No identity provider is set up, so changes show as " +
          '"operator@localhost" or "operator key", not as a person. Set up ' +
          "single sign-on to see names here.",
      ),
    );
  }
  return wrap;
}

// A filter with fewer than two values is left out, unless one is set.
function choose(aria, all, values, selected, name, onPick) {
  if (!selected && values.length < 2) return null;
  const options =
    values.includes(selected) || !selected ? values : [selected, ...values];
  return h(
    "select",
    {
      class: "select",
      style: { width: "auto" },
      "aria-label": aria,
      onChange: (e) => onPick(e.target.value),
    },
    h("option", { value: "" }, all),
    options.map((v) =>
      h("option", { value: v, selected: v === selected }, name(v)),
    ),
  );
}

function describe(filter, count) {
  const bits = [
    `${count === PAGE ? PAGE + "+" : num(count)} ${plural(count, "entry", "entries")}`,
  ];
  const range = RANGES.find((r) => r.since === filter.since);
  if (range) bits.push(range.since ? `last ${range.label}` : "all time");
  if (filter.action) bits.push(label(filter.action));
  if (filter.actor) bits.push(filter.actor);
  return bits.join(" · ");
}

function auditTable(entries) {
  return table(
    [
      {
        label: "When",
        shrink: true,
        cell: (e) => when(e.created_at),
      },
      {
        label: "User",
        // The operator key has no identity. As a header it is logged as
        // "operator key"; in the panel it signs in as operator@localhost.
        cell: (e) =>
          e.actor === "operator key" || e.actor === "operator@localhost"
            ? h(
                "span",
                { class: "muted" },
                e.actor,
                h(
                  "span",
                  { class: "faint" },
                  e.actor === "operator key"
                    ? " (no identity)"
                    : " (operator key)",
                ),
              )
            : h("strong", {}, e.actor),
      },
      {
        label: "Action",
        cell: (e) => pill(label(e.action), toneOf(e.action)),
      },
      {
        label: "Target",
        cell: (e) =>
          e.target_id
            ? h(
                "span",
                { class: "mono muted", style: { fontSize: "12px" } },
                e.target_id,
              )
            : dash(),
      },
    ],
    entries,
    {
      emptyTitle: "Nothing here",
      // An entry without details has nothing more to show.
      pickable: (e) => !!e.detail,
      pick: (e) =>
        modal({
          title: label(e.action),
          subtitle: [`${e.actor} · `, when(e.created_at, { cls: null })],
          body: h(
            "pre",
            {
              class: "key-value",
              style: { whiteSpace: "pre-wrap", userSelect: "text" },
            },
            JSON.stringify(e.detail, null, 2),
          ),
        }),
      pickTitle: "Show details",
    },
  );
}
