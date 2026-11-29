// API keys: issue, list, rename, rotate and revoke.

import { api } from "../api.js";
import {
  h,
  table,
  modal,
  confirm,
  toast,
  pill,
  ago,
  date,
  dateTime,
  money,
  num,
  icons,
  iconButton,
  rowLink,
  isAdmin,
  field,
  secretField,
  currentRange,
  rangePicker,
  RANGES,
  listHead,
  plural,
  personName,
  dash,
  formModal,
  rangeOf,
  busyButton,
  locationName,
} from "../ui.js";
import { openGuardrails, ceilingsFor, summarise } from "./guardrails.js";
import { budgetText } from "./limits.js";
import { orgNameOf } from "./orgs.js";
import { oldestProject } from "./projects.js";
import { openConnectClient } from "./connect.js";

export async function keysView(ctx) {
  const since = currentRange();
  const range = rangeOf(since, RANGES[1]);
  const [keysRes, projectsRes, modelsRes, usersRes] = await Promise.all([
    api.keys(ctx.orgID, { since }),
    api.projects(ctx.orgID).catch(() => ({ data: [] })),
    api.models(ctx.orgID).catch(() => ({ data: [] })),
    // Empty without an identity provider.
    api.users(ctx.orgID).catch(() => ({ data: [] })),
  ]);
  const keys = keysRes.data || [];
  const projects = projectsRes.data || [];
  const users = usersRes.data || [];
  const models = (modelsRes.data || []).filter((m) => m.enabled !== false);
  const projectNames = Object.fromEntries(projects.map((t) => [t.id, t.name]));
  const userNames = Object.fromEntries(users.map((u) => [u.id, personName(u)]));
  const userEmails = Object.fromEntries(users.map((u) => [u.id, u.email]));
  const canEdit = isAdmin(ctx);

  const live = keys.filter((k) => stateOf(k) === "active").length;
  ctx.setSubtitle(`${live} active of ${keys.length}`);

  const head = listHead(
    canEdit
      ? null
      : "A key is shown only once, when it is issued. An administrator " +
          "issues keys and sets their guardrails. You can rename, rotate or " +
          "revoke your own.",
    rangePicker(ctx, since),
    canEdit
      ? {
          label: "Issue key",
          // A disabled person cannot be given a key, so they are not offered.
          onClick: () =>
            issueKey(
              ctx,
              projects,
              users.filter((u) => !u.disabled_at),
            ),
        }
      : null,
  );

  const rows = table(
    [
      {
        // A key's requests get their own screen rather than a cell.
        label: "Name",
        sortKey: (k) => k.name,
        cell: (k) =>
          h(
            "div",
            { class: "stack" },
            h(
              "div",
              { class: "row-tight" },
              rowLink(
                ctx,
                "/keys/" + encodeURIComponent(k.id),
                k.name,
                "This key's traffic, cost and requests",
              ),
              k.issued_by === "agents"
                ? h(
                    "span",
                    {
                      title:
                        "Issued by Keera Agents for an agent, which holds the " +
                        "only copy. Revoke it to stop the agent.",
                    },
                    pill("Keera Agents"),
                  )
                : null,
            ),
            h(
              "span",
              { class: "faint mono", style: { fontSize: "11px" } },
              prefixOf(k),
            ),
            k.kind === "subscription"
              ? h(
                  "span",
                  {
                    title:
                      "For Claude Code signed in to a Claude plan. It reaches " +
                      "only the models that plan pays for.",
                  },
                  pill("Claude plan"),
                )
              : null,
          ),
      },
      {
        label: "Project",
        // Only a revoked key can have none: its project was deleted.
        sortKey: (k) =>
          k.project_id ? projectNames[k.project_id] || k.project_id : null,
        cell: (k) =>
          k.project_id
            ? h("span", {}, projectNames[k.project_id] || k.project_id)
            : h("span", { class: "faint" }, "Deleted project"),
      },
      // Without an identity provider this column would always be empty.
      users.length
        ? {
            label: "User",
            sortKey: (k) =>
              k.user_id ? userNames[k.user_id] || k.user_id : null,
            cell: (k) => userCell(ctx, k, userNames),
          }
        : null,
      {
        // Active first: people look for the live ones.
        label: "Status",
        shrink: true,
        sortKey: (k) =>
          ({ active: 0, pending: 1, expired: 2, revoked: 3 })[stateOf(k)],
        cell: (k) => statePill(stateOf(k)),
      },
      {
        // Says whether revoking the key would break someone.
        label: "Last used",
        shrink: true,
        sortKey: (k) =>
          k.last_used_at ? new Date(k.last_used_at).getTime() : null,
        sortDir: "desc",
        cell: (k) =>
          k.last_used_at
            ? h(
                "span",
                { class: "muted nowrap", title: dateTime(k.last_used_at) },
                ago(k.last_used_at),
              )
            : h("span", { class: "faint nowrap" }, `Not ${inPeriod(since)}`),
      },
      {
        label: range.long,
        num: true,
        shrink: true,
        sortKey: (k) => k.requests || null,
        sortDir: "desc",
        cell: (k) =>
          k.requests
            ? h(
                "div",
                { class: "stack" },
                h("span", { class: "nowrap" }, num(k.requests), " req"),
                h(
                  "span",
                  { class: "faint nowrap small" },
                  money(k.spend_micros),
                ),
                k.subscription_micros
                  ? h(
                      "span",
                      {
                        class: "faint nowrap small",
                        title:
                          "What the Claude plan paid for, at API prices. " +
                          "No budget is charged it.",
                      },
                      `${money(k.subscription_micros)} on the plan`,
                    )
                  : null,
                planUsed(k.plan),
              )
            : dash(),
      },
      {
        label: "Guardrails",
        shrink: true,
        cell: (k) => {
          const bits = summarise(k.limits || {});
          for (const b of (k.limits && k.limits.budgets) || []) {
            bits.push(budgetText(b));
          }
          if (k.limits && k.limits.allowed_locations) {
            const locs = k.limits.allowed_locations;
            bits.unshift(
              locs.length
                ? `models in ${locs.map(locationName).join(", ")}`
                : "No location",
            );
          }
          if (k.limits && k.limits.allowed_models) {
            const n = k.limits.allowed_models.length;
            bits.unshift(n ? `${n} ${plural(n, "model")}` : "No models");
          }
          return bits.length
            ? h("span", { class: "muted nowrap small" }, bits.join(" · "))
            : h("span", { class: "faint" }, "Inherited");
        },
      },
      {
        label: "Expires",
        shrink: true,
        sortKey: (k) =>
          k.expires_at ? new Date(k.expires_at).getTime() : null,
        cell: (k) =>
          k.expires_at
            ? h("span", { class: "muted nowrap" }, date(k.expires_at))
            : h("span", { class: "faint" }, "Never"),
      },
      {
        // Limits are worth reading in any state; revoking needs a live key.
        label: "",
        shrink: true,
        cell: (k) =>
          h(
            "div",
            { class: "row-tight" },
            busyButton(
              { class: "btn btn-sm", title: "Guardrails for this key" },
              "Guardrails",
              () =>
                openKey(ctx, k, models, projectNames[k.project_id], canEdit),
            ),
            // Revoked keys can be renamed too: the name heads their usage.
            canRevoke(ctx, k)
              ? iconButton(
                  icons.pencil,
                  "Rename this key",
                  () => renameKey(ctx, k),
                  { label: `Rename ${k.name}` },
                )
              : null,
            canActivate(ctx, k) && stateOf(k) === "pending"
              ? activateButton(ctx, k, "btn btn-sm")
              : null,
            canRotate(ctx, k)
              ? h(
                  "button",
                  {
                    class: "btn btn-sm",
                    title: "Replace this key with a new one",
                    onClick: () => confirmRotate(ctx, k),
                  },
                  "Rotate",
                )
              : null,
            canRevoke(ctx, k) && canBeRevoked(k)
              ? h(
                  "button",
                  {
                    class: "btn btn-sm btn-danger",
                    onClick: () =>
                      confirmRevoke(k, ctx.reload, inPeriod(since)),
                  },
                  "Revoke",
                )
              : null,
          ),
      },
    ].filter(Boolean),
    keys,
    {
      emptyTitle: "No keys yet",
      emptyBody: canEdit
        ? "Issue one to get started. Usage and the audit log are tracked per key."
        : "An administrator issues keys. Usage and the audit log are tracked per key.",
      search: (k) =>
        [
          k.name,
          k.prefix,
          projectNames[k.project_id] || "",
          userNames[k.user_id] || "",
          userEmails[k.user_id] || "",
        ].join(" "),
      searchLabel: "keys",
      ctx,
      open: (k) => "/keys/" + encodeURIComponent(k.id),
      choices: [
        {
          label: "Projects",
          options: byLabel(
            keys.filter((k) => k.project_id),
            (k) => k.project_id,
            (k) => projectNames[k.project_id] || k.project_id,
          ),
          test: (k, v) => k.project_id === v,
        },
        {
          label: "Users",
          options: [
            ...byLabel(
              keys.filter((k) => k.user_id),
              (k) => k.user_id,
              (k) => userNames[k.user_id] || k.user_id,
            ),
            // The shared keys an administrator issued for a pipeline.
            ...(keys.some((k) => !k.user_id)
              ? [{ value: NOBODY, label: NO_USER }]
              : []),
          ],
          test: (k, v) => (k.user_id || NOBODY) === v,
        },
        // A dropdown with one choice filters nothing.
      ].filter((c) => c.options.length > 1),
      // Revoked keys are hidden by default. Expired keys always show.
      toggles: [
        {
          label: "Show revoked",
          hidden: (k) => stateOf(k) === "revoked",
        },
      ],
    },
  );

  return h("div", {}, head, rows);
}

// Only an administrator has a user's page to open.
function userCell(ctx, k, userNames) {
  if (!k.user_id) return h("span", { class: "faint" }, NO_USER);
  const name = userNames[k.user_id] || k.user_id;
  return isAdmin(ctx)
    ? rowLink(
        ctx,
        "/users/" + encodeURIComponent(k.user_id),
        name,
        "This user's keys and usage",
      )
    : h("span", {}, name);
}

// The user filter's value for a key with no user. No user id looks like it.
const NOBODY = "-";

export const NO_USER = "No user";

// The period last_used_at covers for since, worded to follow "used" or "not".
export function inPeriod(since) {
  return `in the ${rangeOf(since, RANGES[1]).long.toLowerCase()}`;
}

function byLabel(rows, value, label) {
  const seen = new Map();
  for (const r of rows) seen.set(value(r), label(r));
  return [...seen]
    .map(([v, l]) => ({ value: v, label: l }))
    .sort((a, b) => a.label.localeCompare(b.label));
}

// Also covers renaming and rotating. A member may only touch their own key,
// so the user id must be present and match.
export function canRevoke(ctx, k) {
  if (isAdmin(ctx)) return true;
  return !!k.user_id && k.user_id === ctx.state.me.user_id;
}

// period is the span last_used_at covers. My access reads this month.
function revokeBody(k, period = "this month") {
  if (stateOf(k) === "expired") {
    return (
      `${k.name} has already expired, so no client can use it. ` +
      "Revoking it lets its project be deleted. You cannot undo this."
    );
  }
  const base =
    `Clients using ${k.name} stop working within a second. ` +
    "You cannot undo this. To replace the key instead, rotate it.";
  if (!k.last_used_at) return base + ` This key has not been used ${period}.`;
  return base;
}

export function confirmRevoke(k, done, period) {
  confirm({
    title: k.name ? `Revoke ${k.name}?` : "Revoke this key?",
    body: revokeBody(k, period),
    confirmLabel: "Revoke",
    danger: true,
    onConfirm: async () => {
      await api.revokeKey(k.id);
      toast("Key revoked", "good");
      done();
    },
  });
}

export function statePill(state) {
  if (state === "revoked") return pill("Revoked", "bad");
  if (state === "expired") return pill("Expired", "warn");
  if (state === "pending") return pill("Not activated", "warn");
  return pill("Active", "good");
}

// Matches store.KeyInfo.State on the server.
export function stateOf(k) {
  if (k.revoked_at) return "revoked";
  if (k.expires_at && new Date(k.expires_at) < new Date()) return "expired";
  if (k.pending) return "pending";
  return "active";
}

// Expired keys can be revoked too: a project cannot be deleted until they are.
export function canBeRevoked(k) {
  return stateOf(k) !== "revoked";
}

// A pending key has no secret to replace yet, so it is activated instead. A
// key an app issued is held by that app, so a new secret would reach nobody.
// A member's new key ends when the old one would have, so an expired key is
// an administrator's to rotate.
export function canRotate(ctx, k) {
  const state = stateOf(k);
  if (state === "expired" && !isAdmin(ctx)) return false;
  return (
    canRevoke(ctx, k) &&
    state !== "revoked" &&
    state !== "pending" &&
    !k.issued_by
  );
}

export function prefixOf(k) {
  return k.pending ? "No secret yet" : k.prefix + "…";
}

// The person a pending key is for, or an admin, who could rotate it anyway.
export function canActivate(ctx, k) {
  return canRevoke(ctx, k);
}

export async function activateKey(ctx, k, button) {
  button.disabled = true;
  try {
    const created = await api.activateKey(k.id);
    showSecret(ctx, created, null, "Key activated");
  } catch (ex) {
    toast(ex.message, "bad");
    button.disabled = false;
  }
}

export function activateButton(ctx, k, cls = "btn") {
  return h(
    "button",
    {
      class: cls + " btn-primary",
      title: "Create this key's secret and see it once",
      onClick: (e) => activateKey(ctx, k, e.currentTarget),
    },
    "Activate",
  );
}

// Read-only for a member: it answers "why was my editor refused".
export async function openKey(ctx, key, models, projectName, canEdit) {
  // An ended key is never used again, so its guardrails no longer apply.
  const state = stateOf(key);
  const ended = state === "revoked" || state === "expired";
  const ceilings = await ceilingsFor("key", {
    orgID: key.org_id,
    orgName: orgNameOf(ctx, key.org_id),
    projectID: key.project_id,
    projectName,
  });
  await openGuardrails(ctx, {
    scope: "key",
    id: key.id,
    name: key.name,
    models,
    orgID: key.org_id,
    ceilings,
    canEdit: canEdit && !ended,
    why: ended
      ? `This key ${state === "revoked" ? "was revoked" : "expired"}, so ` +
        "these guardrails no longer apply and cannot be changed."
      : undefined,
  });
}

// done gets the new key, so a screen about the old one can move to it.
export function confirmRotate(ctx, k, { done } = {}) {
  confirm({
    title: k.name ? `Rotate ${k.name}?` : "Rotate this key?",
    body:
      `A new key replaces ${k.name}, with the same project, user and ` +
      "guardrails. The old key stops working at once, so update its clients " +
      "with the new one.",
    confirmLabel: "Rotate",
    danger: true,
    onConfirm: async () => {
      const created = await api.rotateKey(k.id);
      if (done) done(created);
      showSecret(ctx, created, null, "Key rotated");
    },
  });
}

export function renameKey(ctx, k) {
  const name = h("input", { class: "input", value: k.name, autofocus: true });
  formModal({
    title: `Rename ${k.name}`,
    subtitle:
      "The key keeps working as it is. The old name stays in the audit log.",
    body: h(
      "form",
      { onSubmit: (e) => e.preventDefault() },
      field("Name", name),
    ),
    submitLabel: "Rename",
    done: "Key renamed",
    ctx,
    submit: async (close) => {
      const next = name.value.trim();
      if (!next) {
        name.focus();
        return false;
      }
      if (next === k.name) {
        close();
        return false;
      }
      await api.renameKey(k.id, next);
    },
  });
}

// "date" asks for the last day the key works.
const EXPIRIES = [
  { value: "720h", label: "30 days", hours: 720 },
  { value: "2160h", label: "90 days", hours: 2160 },
  { value: "8760h", label: "1 year", hours: 8760 },
  { value: "date", label: "Custom date" },
  { value: "", label: "Never" },
];

// As a date input writes it, in local time.
function localDay(d) {
  const pad = (n) => String(n).padStart(2, "0");
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}`;
}

// The last second, so a key works all of the day it expires on.
function endOfDay(day) {
  const [y, m, d] = day.split("-").map(Number);
  return new Date(y, m - 1, d, 23, 59, 59);
}

// For a screen that has not loaded projects and people.
export async function openIssueKey(ctx) {
  if (!ctx.orgID && ctx.state.me.unrestricted) return ctx.navigate("/keys");
  const [projectsRes, usersRes] = await Promise.all([
    api.projects(ctx.orgID).catch(() => ({ data: [] })),
    api.users(ctx.orgID).catch(() => ({ data: [] })),
  ]);
  issueKey(
    ctx,
    projectsRes.data || [],
    (usersRes.data || []).filter((u) => !u.disabled_at),
  );
}

// last holds the previous key's project and expiry, for "Issue another". The
// key is the reader's own by default. The user is not carried over, since a
// key given to the wrong person counts as theirs.
function issueKey(ctx, projects, users, last = {}) {
  if (!projects.length) {
    const close = modal({
      title: "Create a project first",
      body: h(
        "div",
        { class: "muted" },
        "Every key is in a project, and this organisation has none.",
      ),
      actions: (dismiss) => [
        h("button", { class: "btn", onClick: dismiss }, "Cancel"),
        h(
          "button",
          {
            class: "btn btn-primary",
            onClick: () => {
              close();
              ctx.navigate("/projects");
            },
          },
          "Go to projects",
        ),
      ],
    });
    return;
  }
  const name = h("input", {
    class: "input",
    placeholder: "Alice Laptop",
    autofocus: true,
  });
  // The oldest project is the default, as in the control plane.
  const first = projects.some((t) => t.id === last.project)
    ? last.project
    : oldestProject(projects);
  const project = h(
    "select",
    { class: "select" },
    projects.map((t) =>
      h("option", { value: t.id, selected: t.id === first }, t.name),
    ),
  );
  const me = ctx.state.me.user_id;
  const person = h(
    "select",
    { class: "select" },
    h("option", { value: "" }, "No user (service account)"),
    users.map((u) =>
      h(
        "option",
        { value: u.id, selected: u.id === me },
        u.name ? `${u.name} (${u.email})` : u.email,
      ),
    ),
  );
  // A key for someone else is theirs to activate by default, so only they see
  // its secret. The admin can still take it now to hand it over.
  const activation = h(
    "select",
    { class: "select" },
    h("option", { value: "them" }, "They activate it and see it once"),
    h("option", { value: "me" }, "I see it now, and hand it over"),
  );
  const activationField = field(
    "Secret",
    activation,
    "Until the key is activated it has no secret, and does not work.",
  );
  const forSomebodyElse = () => person.value !== "" && person.value !== me;
  activationField.hidden = !forSomebodyElse();
  person.addEventListener("change", () => {
    activationField.hidden = !forSomebodyElse();
  });
  // Each span shows its end day: "90 days" is hard to picture.
  const expiry = h(
    "select",
    { class: "select" },
    EXPIRIES.map(({ value, label, hours }) =>
      h(
        "option",
        { value, selected: value === (last.expiry ?? "2160h") },
        hours
          ? `${label} (${date(new Date(Date.now() + hours * 3600e3))})`
          : label,
      ),
    ),
  );
  const today = localDay(new Date());
  const lastDay = h("input", {
    class: "input",
    type: "date",
    min: today,
    value:
      last.lastDay >= today
        ? last.lastDay
        : localDay(new Date(Date.now() + 2160 * 3600e3)),
  });
  const lastDayField = field(
    "Last day",
    lastDay,
    "The key works until the end of this day.",
  );
  lastDayField.hidden = expiry.value !== "date";
  expiry.addEventListener("change", () => {
    lastDayField.hidden = expiry.value !== "date";
  });
  formModal({
    title: "Issue key",
    body: h(
      "form",
      {},
      field(
        "Name",
        name,
        "What the key is for. Reports and the audit log show it.",
      ),
      field(
        "Project",
        project,
        "The project's guardrails apply to this key, inside the " +
          "organisation's.",
      ),
      users.length
        ? field(
            "User",
            person,
            h(
              "span",
              {},
              "The key shows on their ",
              h("strong", {}, "My access"),
              " screen, and its usage counts as theirs.",
            ),
          )
        : null,
      users.length ? activationField : null,
      field("Expires", expiry),
      lastDayField,
    ),
    submitLabel: "Issue key",
    submit: async (close) => {
      if (!name.value.trim()) {
        name.focus();
        return false;
      }
      const span = EXPIRIES.find((e) => e.value === expiry.value);
      let lifetime = span?.hours
        ? { expires_in_seconds: span.hours * 3600 }
        : {};
      if (expiry.value === "date") {
        if (!lastDay.value) {
          lastDay.focus();
          return false;
        }
        lifetime = { expires_at: endOfDay(lastDay.value) };
      }
      const created = await api.createKey({
        org_id: ctx.orgID || ctx.state.me.org_id,
        project_id: project.value,
        user_id: person.value,
        name: name.value.trim(),
        pending: forSomebodyElse() && activation.value === "them",
        ...lifetime,
      });
      close();
      const again = () =>
        issueKey(ctx, projects, users, {
          project: project.value,
          expiry: expiry.value,
          lastDay: lastDay.value,
        });
      if (created.pending) {
        const holder = users.find((u) => u.id === created.user_id);
        showPending(ctx, holder ? holder.email : "", again);
      } else {
        showSecret(ctx, created, again);
      }
    },
  });
}

// The only time the secret can be seen, so the reader's own key is set up
// here.
function showSecret(ctx, created, again, title = "Key issued") {
  const body = field("The key", secretField(created.key, "The API key"));
  const own =
    created.user_id &&
    created.user_id === ctx.state.me.user_id &&
    created.kind !== "subscription";

  modal({
    title,
    subtitle: "Shown only this once. It is not stored.",
    body,
    actions: (close) => [
      own
        ? h(
            "button",
            {
              class: "btn",
              title: "Set up a client with this key",
              onClick: (e) => {
                const button = e.currentTarget;
                openConnectClient(ctx, button, created).then((opened) => {
                  if (!opened) return;
                  close();
                  ctx.reload();
                });
              },
            },
            "Connect a client",
          )
        : null,
      ...closeButtons(ctx, close, again),
    ],
  });
}

function showPending(ctx, email, again) {
  modal({
    title: "Key issued",
    subtitle: "It has no secret yet, so nobody has seen it.",
    body: h(
      "p",
      { class: "muted" },
      email ? h("strong", {}, email) : "Its user",
      " activates it on their Dashboard or ",
      h("strong", {}, "My access"),
      ", or with ",
      h("code", {}, "keera connect claude-code"),
      ", and sees its secret once. Until then it does not work.",
    ),
    actions: (close) => closeButtons(ctx, close, again),
  });
}

// again, when given, opens the form for another key.
function closeButtons(ctx, close, again) {
  return [
    again
      ? h(
          "button",
          {
            class: "btn",
            title: "Same project and expiry",
            onClick: () => {
              close();
              ctx.reload();
              again();
            },
          },
          "Issue another",
        )
      : null,
    h(
      "button",
      {
        class: "btn btn-primary",
        onClick: () => {
          close();
          ctx.reload();
        },
      },
      "Done",
    ),
  ];
}

// As Anthropic last reported it, in the plan's two windows.
function planUsed(plan) {
  if (!plan) return null;
  const parts = [];
  // Whole percent: a plan's use is a rough figure, and a decimal would claim
  // more.
  const whole = (x) => `${Math.round(x * 100)}%`;
  if (plan.five_hour != null) parts.push(`5h ${whole(plan.five_hour)}`);
  if (plan.seven_day != null) parts.push(`7d ${whole(plan.seven_day)}`);
  if (!parts.length) return null;
  const limited = plan.status === "rejected";
  return h(
    "span",
    {
      class: (limited ? "" : "faint ") + "nowrap small",
      title:
        "How much of the Claude plan is used: in the last five hours, and " +
        "in the last seven days.",
    },
    "plan " + parts.join(" · "),
    limited ? h("span", {}, " ", pill("Limit reached", "warn")) : null,
  );
}
