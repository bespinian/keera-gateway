// Organisations, for the operator only: one row per customer, and the email
// domain that decides where their people land on first sign-in. An
// administrator deletes their own from Settings, through deleteOrg.

import { api } from "../api.js";
import { addressFields } from "../address.js";
import {
  h,
  table,
  modal,
  num,
  compact,
  icons,
  iconButton,
  emptyState,
  plural,
  field,
  pill,
  listHead,
  formModal,
  banner,
  controlID,
  when,
  timeKey,
  blank,
  money,
} from "../ui.js";
import { orgChoices, noteRecent, pickOrg } from "../orgpicker.js";

export async function orgsView(ctx) {
  const list = await api.orgsWithStats();
  const orgs = list.data || [];
  const days = list.stats_days;
  ctx.setSubtitle(`${orgs.length} ${plural(orgs.length, "organisation")}`);

  const head = listHead(null, null, {
    label: "Create organisation",
    onClick: () => newOrg(ctx),
  });

  const rows = table(
    [
      {
        label: "Organisation",
        sortKey: (o) => o.name,
        cell: (o) =>
          h(
            "div",
            { class: "stack" },
            h(
              "div",
              { class: "row-tight" },
              h("strong", {}, o.name),
              o.limited ? pill("Limited", "warn") : null,
            ),
            h("span", { class: "sub mono" }, o.id),
          ),
      },
      {
        label: "Email domain",
        sortKey: (o) => o.email_domain || null,
        cell: (o) =>
          o.email_domain
            ? h("span", { class: "mono" }, o.email_domain)
            : h("span", { class: "faint" }, "Not set"),
      },
      {
        label: "Models",
        num: true,
        shrink: true,
        sortKey: (o) => o.stats.models,
        sortDir: "desc",
        cell: (o) => num(o.stats.models),
      },
      {
        label: `Requests, ${days} days`,
        num: true,
        shrink: true,
        sortKey: (o) => o.stats.requests,
        sortDir: "desc",
        cell: (o) =>
          h(
            "span",
            { title: `${num(o.stats.requests)} in the last ${days} days` },
            compact(o.stats.requests),
          ),
      },
      {
        label: "Created",
        shrink: true,
        sortKey: (o) => timeKey(o.created_at),
        sortDir: "desc",
        cell: (o) => when(o.created_at),
      },
      {
        label: "",
        shrink: true,
        cell: (o) =>
          h(
            "div",
            { class: "row-tight" },
            o.limited
              ? h(
                  "button",
                  {
                    class: "btn btn-sm",
                    title: "Open models and MCP servers inside your network",
                    onClick: () => liftLimit(ctx, o),
                  },
                  "Lift limit",
                )
              : null,
            // Not an edit: it switches the organisation every screen shows.
            h(
              "button",
              {
                class: "btn btn-sm",
                title: `Show ${o.name} on the other screens`,
                onClick: async () => {
                  await ctx.setOrg(o.id);
                  ctx.navigate("/");
                },
              },
              "Switch to",
            ),
            iconButton(
              icons.pencil,
              "Edit this organisation",
              () => orgSettings(ctx, o),
              { label: `Edit ${o.name}` },
            ),
            iconButton(
              icons.trash,
              "Delete this organisation",
              () =>
                o.id === ctx.state.me.org_id
                  ? cannotDeleteOwn(o)
                  : deleteOrg(ctx, o),
              { danger: true, label: `Delete ${o.name}` },
            ),
          ),
      },
    ],
    orgs,
    {
      emptyTitle: "No organisations yet",
      emptyBody: "Create one per customer.",
      sortBy: "Created",
      sortDir: "desc",
      search: (o) => [o.name, o.id, o.email_domain || ""].join(" "),
      searchLabel: "organisations",
    },
  );

  return h("div", {}, head, rows);
}

// newOrg asks for a new organisation. switchTo moves the panel to it, so the
// first-run checklist does not still say "pick one".
export function newOrg(ctx, { switchTo = false } = {}) {
  const name = h("input", {
    class: "input",
    placeholder: "Example Bank",
    autofocus: true,
  });
  const domain = h("input", { class: "input", placeholder: "example.ch" });
  // With payments on, receipts can carry the organisation's address.
  const address = ctx.state.me.payments ? addressFields() : null;
  formModal({
    title: "Create organisation",
    body: h(
      "form",
      {},
      field("Name", name),
      field(
        "Email domain",
        domain,
        "Optional. New users who sign in from this domain join here.",
      ),
      address
        ? h(
            "details",
            { class: "fold" },
            h("summary", {}, "Billing address"),
            h(
              "p",
              { class: "hint" },
              "Optional. Receipts are made out to it. The organisation's " +
                "administrators can change it under Settings.",
            ),
            address.el,
          )
        : null,
    ),
    submitLabel: "Create organisation",
    done: "Organisation created",
    ctx,
    submit: async () => {
      if (blank(name)) return false;
      const org = await api.createOrg(
        name.value.trim(),
        domain.value.trim(),
        address ? address.value() : null,
      );
      // The shell's list, as in keepOrg, is ordered by creation.
      (ctx.state.orgs = ctx.state.orgs || []).push(org);
      if (switchTo) await ctx.setOrg(org.id);
    },
  });
}

// liftLimit gives a self-signed-up organisation what its first payment
// would.
function liftLimit(ctx, org) {
  formModal({
    title: `Lift the limit of ${org.name}`,
    body: h(
      "div",
      {},
      h(
        "p",
        {},
        ctx.state.me.payments
          ? "Somebody created this organisation by signing up. Until it buys " +
              "credit, it can only use models billed from its credit and " +
              "services on public addresses."
          : "Somebody created this organisation by signing up. Until the " +
              "limit is lifted, it can only use services on public addresses " +
              "with keys of its own.",
      ),
      h(
        "p",
        {},
        "Lifting the limit opens the models and MCP servers inside your " +
          "network" +
          (ctx.state.me.payments || !ctx.state.me.provider_keys
            ? ". "
            : ", and models on this deployment's provider keys. ") +
          "Only do this for a customer you know.",
      ),
    ),
    submitLabel: "Lift limit",
    done: "Limit lifted",
    ctx,
    submit: async () => {
      keepOrg(ctx, org.id, await api.liftOrgLimit(org.id));
    },
  });
}

// keepOrg updates the shell's copy of the list, which the switcher reads and
// reload() does not refetch.
function keepOrg(ctx, id, saved) {
  const i = (ctx.state.orgs || []).findIndex((o) => o.id === id);
  if (i >= 0) ctx.state.orgs[i] = saved;
}

export function orgSettings(ctx, org) {
  const name = h("input", { class: "input", value: org.name });
  const domain = h("input", {
    class: "input",
    value: org.email_domain || "",
    placeholder: "example.ch",
  });
  formModal({
    title: `Edit ${org.name}`,
    body: h(
      "form",
      {},
      field("Name", name, "Must differ from every other organisation's name."),
      field(
        "Email domain",
        domain,
        "Leave empty to clear it. Existing users stay where they are.",
      ),
    ),
    done: "Organisation saved",
    ctx,
    submit: async () => {
      if (blank(name)) return false;
      const saved = await api.updateOrg(
        org.id,
        name.value.trim(),
        domain.value.trim(),
      );
      keepOrg(ctx, org.id, saved);
      if (org.id === ctx.state.me.org_id) ctx.state.me.org_name = saved.name;
    },
  });
}

// cannotDeleteOwn explains why the operator's own organisation cannot be
// deleted here: it would take their user and session with it.
function cannotDeleteOwn(org) {
  modal({
    title: `You cannot delete ${org.name} here`,
    body: h(
      "div",
      { class: "muted" },
      `You are signed in to ${org.name}. Delete it as an operator in ` +
        "another organisation, or run ",
      h("code", {}, "keera org delete"),
      " with ",
      h("code", {}, "KEERA_OPERATOR_KEY"),
      " set.",
    ),
  });
}

// deleteOrg is the most damaging thing the panel can do, so it shows what
// would go and asks for the name to be typed. own is an administrator
// deleting their own: their account goes too, so the panel goes back to
// sign-in, and credit left over is given up only when they tick it.
export function deleteOrg(ctx, org, { own = false } = {}) {
  const summary = h("div", { class: "muted" }, "Counting what it holds…");
  const name = h("input", {
    class: "input",
    placeholder: org.name,
    autocomplete: "off",
    disabled: true,
    onInput: () => ready(),
  });
  const credit = h("div");
  let giveUp = null;
  const ready = () => {
    button.disabled =
      name.value.trim() !== org.name || (giveUp !== null && !giveUp.checked);
  };
  const { button } = formModal({
    title: `Delete ${org.name}?`,
    body: h(
      "form",
      {},
      banner(
        "bad",
        "This cannot be undone. Usage history and the audit log are kept " +
          "for reports. Everything else is deleted.",
      ),
      summary,
      h(
        "div",
        { class: "field", style: { marginTop: "16px" } },
        h(
          "label",
          { for: controlID(name) },
          "Type ",
          h("strong", {}, org.name),
          " to confirm",
        ),
        name,
      ),
      credit,
    ),
    submitLabel: "Delete organisation",
    danger: true,
    // Their session went with it: nothing here can load any more.
    done: own ? undefined : (gone) => `${gone.name || org.name} deleted`,
    ctx: own ? undefined : ctx,
    submit: async () => {
      const gone = await api.deleteOrg(org.id, {
        giveUpCredit: !!(giveUp && giveUp.checked),
      });
      if (own) {
        location.href = "/";
        return gone;
      }
      // The shell's list, as in keepOrg.
      ctx.state.orgs = (ctx.state.orgs || []).filter((o) => o.id !== org.id);
      if (ctx.state.orgID === org.id) {
        await ctx.setOrg(ctx.state.orgs[0]?.id || "");
      }
      return gone;
    },
  });
  button.disabled = true;

  // Loaded after the modal is up, and failing softly: the typed name confirms
  // the deletion.
  Promise.all([
    api.projects(org.id).catch(() => null),
    api.users(org.id).catch(() => null),
    api.keys(org.id).catch(() => null),
    // Off without card payments. The server refuses credit not given up
    // anyway, so a failed read only loses the box.
    own ? api.creditAccount(org.id).catch(() => null) : null,
  ]).then(([projects, users, keys, account]) => {
    const balance = account?.account?.balance_micros || 0;
    if (balance > 0) {
      giveUp = h("input", { type: "checkbox", onChange: () => ready() });
      credit.replaceChildren(
        h(
          "label",
          { class: "row-tight", style: { marginTop: "12px" } },
          giveUp,
          `Give up the ${money(balance)} of credit left. It is not refunded.`,
        ),
      );
    }
    // A list that failed to load is left out, not shown as 0.
    const counts = [
      [projects && (projects.data || []).length, "project"],
      [users && (users.data || []).length, "user"],
      [keys && (keys.data || []).length, "API key"],
    ];
    summary.replaceChildren(
      h("div", {}, "Deleting it removes:"),
      h(
        "ul",
        { class: "muted", style: { margin: "8px 0 0", paddingLeft: "20px" } },
        ...counts.map(([n, label]) =>
          n === null
            ? h("li", {}, `all its ${plural(2, label)}`)
            : h("li", {}, h("strong", {}, String(n)), ` ${plural(n, label)}`),
        ),
        h("li", {}, "its guardrails and its budget counters"),
        h(
          "li",
          {},
          "its models and their stored provider keys, MCP servers, filters " +
            "and routers",
        ),
      ),
      h(
        "div",
        { class: "hint", style: { marginTop: "8px" } },
        own
          ? "Everyone in it is signed out, you too, and every key stops " +
              "working at once. Usage history and the audit log are kept."
          : "Everyone in it is signed out, and every key stops working at once. " +
              "Usage history and the audit log are kept.",
      ),
    );
    name.disabled = false;
    name.focus();
  });
}

/** orgNameOf is the name of orgID, or of the organisation in view. start
 *  says it opens a sentence. */
export function orgNameOf(ctx, orgID, { start = false } = {}) {
  const id = orgID || ctx.orgID || ctx.state.me.org_id;
  const name =
    (id === ctx.state.me.org_id && ctx.state.me.org_name) ||
    ((ctx.state.orgs || []).find((o) => o.id === id) || {}).name;
  if (name) return name;
  return start ? "This organisation" : "this organisation";
}

/** chooseOrg is shown on a screen that needs one organisation while the
 *  operator views all of them. what is the plural of what the screen holds. */
export function chooseOrg(ctx, what) {
  const orgs = ctx.state.orgs || [];
  if (!orgs.length) {
    return emptyState(
      "No organisations yet",
      "Create one first. The Dashboard guides you through setup.",
    );
  }

  const open = async (id) => {
    noteRecent(id);
    await ctx.setOrg(id);
    ctx.reload();
  };

  // A few organisations get a row of buttons, more get the account menu's
  // searchable list.
  const picker =
    orgs.length <= 8
      ? h(
          "div",
          {
            class: "wrap-chips",
            style: { justifyContent: "center", marginTop: "14px" },
          },
          orgs.map((o) =>
            h("button", { class: "btn", onClick: () => open(o.id) }, o.name),
          ),
        )
      : h(
          "div",
          {
            class: "row",
            style: { justifyContent: "center", marginTop: "14px" },
          },
          h(
            "button",
            {
              class: "btn btn-primary",
              onClick: () =>
                pickOrg(
                  orgChoices(ctx.state).filter((o) => !o.all),
                  open,
                ),
            },
            "Search organisations",
          ),
        );

  return h(
    "div",
    { class: "card" },
    h(
      "div",
      { class: "empty" },
      h("strong", {}, "Choose an organisation"),
      `${what} belong to one organisation, but you are viewing all of them. ` +
        "You can also switch from your account menu.",
      picker,
    ),
  );
}
