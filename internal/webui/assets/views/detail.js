// One project, key, model or user: the dashboard narrowed to it, and the
// requests or sessions behind the numbers. All four are one screen with a
// different scope, so their totals cannot drift apart.

import { api } from "../api.js";
import {
  h,
  stat,
  pill,
  dotPill,
  empty,
  go,
  compact,
  num,
  money,
  moneyStat,
  ms,
  tokens,
  icon,
  icons,
  chatLink,
  currentRange,
  rangePicker,
  emptyState,
  isAdmin,
  personName,
  pct,
  listHead,
  busyButton,
  banner,
  card,
  deleteButton,
  when,
} from "../ui.js";
import { areaChart, barList } from "../chart.js";
import { requestLog } from "./requestlog.js";
import { setOutcome, namesFrom } from "./logfilters.js";
import { sessionLog } from "./sessions.js";
import { modelsCell, summarise } from "./guardrails.js";
import {
  openModel,
  checkModel,
  deleteWarning,
  servedName,
  kindName,
  capabilityCell,
  priceCell,
  providerCell,
  locationCell,
  releasedCell,
  servesCell,
} from "./models.js";
import {
  activateButton,
  canActivate,
  canRevoke,
  canRotate,
  confirmRevoke,
  confirmRotate,
  renameKey,
  inPeriod,
  canBeRevoked,
  NO_USER,
  openKey,
  prefixOf,
  statePill,
  stateOf,
  keyGuardrails,
} from "./keys.js";
import { openProject, editProject, deleteProject } from "./projects.js";
import { orgNameOf } from "./orgs.js";
import { budgetUse } from "./limits.js";
import {
  TONE,
  roleLabel,
  signsInWith,
  changeRole,
  disablePerson,
  enablePerson,
} from "./people.js";

export async function projectDetailView(ctx) {
  const projectsRes = await api.projects(ctx.orgID);
  const project = (projectsRes.data || []).find((t) => t.id === ctx.param);
  // The project's own organisation; the switcher may show "All
  // organisations".
  const modelsRes = project
    ? await api.models(project.org_id).catch(() => ({ data: [] }))
    : { data: [] };
  const models = (modelsRes.data || []).filter((m) => m.enabled !== false);
  const canEdit = isAdmin(ctx);

  if (!project) {
    return emptyState(
      "No such project",
      "It was deleted, or it belongs to another organisation. Its requests " +
        "stay in the usage report.",
    );
  }

  const orgID = project.org_id || ctx.orgID || ctx.state.me.org_id;
  const orgName = orgNameOf(ctx, orgID);

  const about = card(
    "This project",
    facts([
      ["Models", modelsCell(project.limits)],
      ["Active keys", h("span", { class: "muted" }, num(project.active_keys))],
      ["Budget", projectBudget(project)],
      [
        "Guardrails",
        summarise(project.limits).length
          ? h("span", { class: "muted" }, summarise(project.limits).join(" · "))
          : h("span", { class: "faint" }, `Inherited from ${orgName}`),
      ],
      ["Created", when(project.created_at, { cls: "muted" })],
    ]),
  );

  return screen(ctx, {
    title: project.name,
    identity: project.description,
    scope: { project_id: project.id },
    hide: { project: true },
    actions: [
      busyButton(
        { title: "Guardrails for this project's keys" },
        [icon(icons.shield), "Guardrails"],
        () => openProject(ctx, project, models, orgID, orgName, canEdit),
      ),
      canEdit
        ? h(
            "button",
            {
              class: "btn",
              title: "Edit this project",
              onClick: () => editProject(ctx, project),
            },
            "Edit",
          )
        : null,
      canEdit
        ? h(
            "button",
            {
              class: "btn btn-danger",
              title: "Delete this project",
              onClick: () =>
                deleteProject(ctx, project, () => ctx.navigate("/projects")),
            },
            "Delete",
          )
        : null,
    ],
    panels: (o, names) => [about, modelsPanel(o), keysPanel(o, names)],
    note:
      "This project's guardrails apply to every key in it. A project can only " +
      "narrow what the organisation allows.",
  });
}

export async function keyDetailView(ctx) {
  // So Last used covers the same span as the numbers below it.
  const since = currentRange();
  const [keysRes, projectsRes, usersRes] = await Promise.all([
    api.keys(ctx.orgID, { since }),
    api.projects(ctx.orgID).catch(() => ({ data: [] })),
    api.users(ctx.orgID).catch(() => ({ data: [] })),
  ]);
  const key = (keysRes.data || []).find((k) => k.id === ctx.param);
  // The key's own organisation, not the switcher's.
  const modelsRes = key
    ? await api.models(key.org_id).catch(() => ({ data: [] }))
    : { data: [] };
  const models = (modelsRes.data || []).filter((m) => m.enabled !== false);
  const canEdit = isAdmin(ctx);

  if (!key) {
    return emptyState(
      "No such key",
      "No key has this id. Revoked keys stay listed, so it was not revoked.",
    );
  }

  const project = (projectsRes.data || []).find((t) => t.id === key.project_id);
  const person = (usersRes.data || []).find((u) => u.id === key.user_id);
  const state = stateOf(key);
  const guardrails = keyGuardrails(key.limits);

  return screen(ctx, {
    title: key.name,
    identity: prefixOf(key),
    scope: { key_id: key.id },
    // A key is one person or pipeline, so its traffic reads best as tasks.
    sessions: true,
    // Both columns would repeat the key.
    hide: { key: true, project: true },
    titleChip: state === "revoked" ? statePill(state) : null,
    actions: [
      busyButton(
        { title: "Guardrails for this key" },
        [icon(icons.shield), "Guardrails"],
        () => openKey(ctx, key, models, project ? project.name : "", canEdit),
      ),
      canRevoke(ctx, key)
        ? h(
            "button",
            {
              class: "btn",
              title: "Rename this key",
              onClick: () => renameKey(ctx, key),
            },
            "Rename",
          )
        : null,
      state === "pending" && canActivate(ctx, key)
        ? activateButton(ctx, key)
        : null,
      // Rotation revokes the old key, so the screen moves to the new one.
      canRotate(ctx, key)
        ? h(
            "button",
            {
              class: "btn",
              title: "Replace this key with a new one",
              onClick: () =>
                confirmRotate(ctx, key, {
                  done: (created) =>
                    ctx.navigate("/keys/" + encodeURIComponent(created.id)),
                }),
            },
            "Rotate",
          )
        : null,
      canRevoke(ctx, key) && canBeRevoked(key)
        ? h(
            "button",
            {
              class: "btn btn-danger",
              onClick: () =>
                confirmRevoke(
                  key,
                  () => ctx.navigate("/keys"),
                  inPeriod(since),
                ),
            },
            "Revoke",
          )
        : null,
    ],
    panels: (o) => [
      card(
        "This key",
        facts([
          [
            "Project",
            key.project_id
              ? factLink(
                  ctx,
                  "/projects/" + encodeURIComponent(key.project_id),
                  project ? project.name : key.project_id,
                )
              : h("span", { class: "faint" }, "Deleted project"),
          ],
          [
            "User",
            person
              ? userFact(ctx, person.id, personName(person))
              : h("span", { class: "faint" }, NO_USER),
          ],
          key.issued_by === "agents"
            ? [
                "Issued by",
                h(
                  "span",
                  {
                    title:
                      "Issued by Keera Agents for an agent, which holds the " +
                      "only copy. Revoke it to stop the agent.",
                  },
                  pill("Keera Agents"),
                ),
              ]
            : null,
          ["Issued", when(key.created_at, { cls: "muted" })],
          [
            "Expires",
            key.expires_at
              ? when(key.expires_at, { cls: "muted" })
              : h("span", { class: "faint" }, "Never"),
          ],
          [
            "Last used",
            key.last_used_at
              ? when(key.last_used_at, { cls: "muted" })
              : h("span", { class: "faint" }, `Not ${inPeriod(since)}`),
          ],
          [
            "Guardrails",
            guardrails.length
              ? h("span", { class: "muted" }, guardrails.join(" · "))
              : h(
                  "span",
                  { class: "faint" },
                  `Inherited from ${project ? project.name : orgNameOf(ctx, key.org_id)}`,
                ),
          ],
        ]),
      ),
      modelsPanel(o),
    ],
  });
}

export async function modelDetailView(ctx) {
  const models = (await api.models(ctx.orgID)).data || [];
  const model = models.find((m) => m.alias === ctx.param);
  const canEdit = model ? isAdmin(ctx) : false;

  const about = model
    ? card(
        "This model",
        facts([
          ["Kind", kindName(model.kind)],
          // Only chat models state capabilities.
          (model.kind || "chat") === "chat"
            ? ["Capabilities", capabilityCell(model)]
            : null,
          ["Serves", servesCell(model)],
          // Only a hosted model has one; the list's dash would say nothing.
          model.provider ? ["Provider", providerCell(model)] : null,
          model.location ? ["Location", locationCell(model.location)] : null,
          model.max_context_tokens
            ? ["Context", `${compact(model.max_context_tokens)} tokens`]
            : null,
          model.release_date
            ? ["Released", releasedCell(model.release_date)]
            : null,
          // Audio is priced per minute, and its value says so.
          [
            model.audio_micros_per_minute ? "Price (CHF)" : "Price CHF / MTok",
            priceCell(model),
          ],
        ]),
      )
    : null;

  return screen(ctx, {
    title: ctx.param,
    mono: true,
    identity: model
      ? [servedName(model), model.description].filter(Boolean).join(" · ")
      : `not one of ${orgNameOf(ctx)}'s models`,
    scope: { alias: ctx.param },
    hide: { model: true },
    titleChip: !model
      ? pill("Deleted", "bad")
      : model.enabled
        ? null
        : pill("Disabled", "warn"),
    // A removed model still has traffic, which is usually why someone is
    // here, so the screen still opens.
    banner: model
      ? null
      : `This alias is no longer one of ${orgNameOf(ctx)}'s models. Requests for it are ` +
        "refused with a 404. Its history is below.",
    actions: model
      ? [
          // Chat falls back to another model if no key of the person's
          // allows this one.
          model.kind === "chat" && model.enabled
            ? chatLink(
                ctx,
                "Chat",
                `Start a chat with ${model.alias} in Keera Chat`,
                model.alias,
              )
            : null,
          canEdit
            ? busyButton(
                { title: "Send a test request to this model's backend" },
                "Check",
                () => checkModel(model),
              )
            : null,
          h(
            "button",
            {
              class: "btn",
              title: canEdit
                ? "Edit this model's settings"
                : "This model's settings",
              "aria-label": canEdit ? "Edit model" : null,
              onClick: () => openModel(ctx, model),
            },
            canEdit ? "Edit" : "View model",
          ),
          canEdit
            ? deleteButton(ctx, model.alias, "/models", {
                title: "Delete this model",
                body: () => deleteWarning(model),
                confirmLabel: "Delete model",
                remove: () => api.deleteModel(model.org_id, model.alias),
              })
            : null,
        ]
      : [],
    panels: (o, names) => [
      about,
      barPanel(
        "Projects by cost",
        o.top_projects,
        (r) => names.projects[r.group] || r.group || "No project",
        (r) => r.cost_micros,
        0,
        true,
      ),
      keysPanel(o, names),
    ],
    note:
      "A failure is a 5xx: the backend did not answer, or no backend, filter " +
      "or router destination was available.",
  });
}

export async function userDetailView(ctx) {
  const [usersRes, keysRes] = await Promise.all([
    api.users(ctx.orgID),
    api.keys(ctx.orgID).catch(() => ({ data: [] })),
  ]);
  const user = (usersRes.data || []).find((u) => u.id === ctx.param);

  if (!user) {
    return emptyState(
      "No such user",
      "No user has this id, or they belong to another organisation.",
    );
  }

  const keys = (keysRes.data || []).filter(
    (k) => k.user_id === user.id && stateOf(k) === "active",
  );
  // Same rules as the Users screen: nobody edits themselves, an operator's
  // role comes from the configuration, and a directory role is changed there.
  const editable = user.id !== ctx.state.me.user_id && user.role !== "operator";
  const canAssign = !ctx.state.me.roles_from_directory;

  const about = card(
    "This user",
    facts([
      ["Role", pill(roleLabel(user.role), TONE[user.role] || "")],
      ["Added", when(user.created_at, { cls: "muted" })],
      [
        "Last active",
        user.last_active_at
          ? when(user.last_active_at, {
              cls: "muted",
              note: "last sign-in or request through one of their keys",
            })
          : h("span", { class: "faint" }, "Never"),
      ],
      user.disabled_at
        ? ["Disabled", when(user.disabled_at, { cls: "muted" })]
        : null,
      [
        "Active keys",
        keys.length
          ? h(
              "div",
              { class: "stack" },
              keys.map((k) =>
                factLink(ctx, "/keys/" + encodeURIComponent(k.id), k.name),
              ),
            )
          : h("span", { class: "faint" }, "None"),
      ],
    ]),
  );

  return screen(ctx, {
    title: personName(user),
    identity: user.name
      ? `${user.email}, ${signsInWith(user)}`
      : signsInWith(user),
    scope: { user_id: user.id },
    // A person's traffic reads best as the tasks they ran.
    sessions: true,
    titleChip: user.disabled_at ? pill("Disabled", "bad") : null,
    actions: editable
      ? [
          canAssign && !user.disabled_at
            ? h(
                "button",
                {
                  class: "btn",
                  title: "Edit this user's role",
                  onClick: () => changeRole(ctx, user),
                },
                "Edit role",
              )
            : null,
          user.disabled_at
            ? h(
                "button",
                { class: "btn", onClick: () => enablePerson(ctx, user) },
                "Enable",
              )
            : h(
                "button",
                {
                  class: "btn btn-danger",
                  onClick: () => disablePerson(ctx, user),
                },
                "Disable",
              ),
        ]
      : [],
    panels: (o, names) => [about, modelsPanel(o), keysPanel(o, names)],
    note: "Counts the requests made with this user's keys.",
  });
}

// Above the chart differs per entity; from the chart down is the same report.
async function screen(ctx, spec) {
  const since = currentRange();
  const res = await api.overview(ctx.orgID, since, spec.scope);
  const o = res.overview;
  const names = namesFrom(res);

  ctx.setTitle(spec.title, spec.identity || "", spec.titleChip);

  const head = listHead(null, [rangePicker(ctx, since), spec.actions]);

  const wrap = h("div", {}, head);
  if (spec.banner) {
    wrap.append(banner("warn", spec.banner));
  }

  wrap.append(overviewTiles(o));

  // The chart's failure count narrows the log below in place.
  wrap.append(
    trafficCard(o, {
      failure: (text) => failureJump(ctx, text, spec.sessions),
      none: ["Nothing recorded in this period", "Pick a longer period."],
    }),
  );

  const panels = spec.panels(o, names).filter(Boolean);
  if (panels.length) {
    wrap.append(
      h(
        "div",
        {
          class: panels.length === 3 ? "grid grid-3" : "grid grid-2",
          style: { marginTop: "16px" },
        },
        panels,
      ),
    );
  }

  // Only an admin gets the log here. A member's log holds only their own
  // keys' requests, which would not match the charts.
  if (isAdmin(ctx)) {
    const log = spec.sessions ? sessionLog : requestLog;
    wrap.append(
      await log(ctx, { scope: spec.scope, since, hide: spec.hide || {} }),
    );
  }

  if (spec.note)
    wrap.append(
      h("div", { class: "hint", style: { marginTop: "16px" } }, spec.note),
    );
  return wrap;
}

// overviewTiles are the four figures above the chart, on the dashboard too.
export function overviewTiles(o) {
  return h(
    "div",
    { class: "grid grid-4" },
    stat(
      "Requests",
      compact(o.requests),
      o.refused ? `${num(o.refused)} refused` : "none refused",
    ),
    stat(
      "Tokens",
      compact(o.input_tokens + o.output_tokens),
      tokens(o.input_tokens, o.output_tokens),
    ),
    // What Claude plans paid for is shown beside the cost, not added to it.
    moneyStat(
      "Cost",
      o.cost_micros,
      o.subscription_micros
        ? `+ ${money(o.subscription_micros)} covered by Claude plans`
        : null,
    ),
    stat("First token", ms(o.ttft_median_ms), `p95 ${ms(o.ttft_p95_ms)}`),
  );
}

// trafficCard charts the requests, on the dashboard too. failure makes the
// failed count into a pill, which differs by where the failures are listed.
// none is the title and body shown instead of a chart with nothing in it.
export function trafficCard(
  o,
  { failure = (text) => dotPill(text, "bad"), chart, none } = {},
) {
  const body =
    !o.requests && none
      ? empty(...none)
      : chart || areaChart(o.series, { bucket: o.bucket });
  return card("Traffic", body, {
    style: { marginTop: "16px" },
    tools:
      o.failed > 0
        ? failure(`${num(o.failed)} failed (${pct(o.failed, o.requests)})`)
        : dotPill("No failures", "good"),
  });
}

// Under a session log it shows the sessions holding a failed request.
function failureJump(ctx, text, sessions) {
  if (!isAdmin(ctx)) return dotPill(text, "bad");
  return dotPill(text, "bad", "button", {
    title: sessions
      ? "Show only the sessions with a failed request below"
      : "Show only the failed requests below",
    onClick: () => {
      setOutcome("failed");
      ctx.reload();
    },
  });
}

const modelsPanel = (o) =>
  barPanel(
    "Models by tokens",
    o.top_models,
    (r) => r.group || "Unknown model",
    (r) => r.input_tokens + r.output_tokens,
    1,
  );

const keysPanel = (o, names) =>
  barPanel(
    "Keys by cost",
    o.top_keys,
    (r) => names.keys[r.group] || r.group || "No key",
    (r) => r.cost_micros,
    3,
    true,
  );

function barPanel(title, rows, label, value, colorIndex, cost) {
  return card(title, barList(rows || [], { label, value, colorIndex, cost }));
}

export function facts(rows) {
  return h(
    "div",
    { class: "facts" },
    rows
      .filter(Boolean)
      .map(([k, v]) =>
        h(
          "div",
          { class: "fact" },
          h("div", { class: "stat-label" }, k),
          h("div", {}, v),
        ),
      ),
  );
}

// guardrailLinks opens the screen each guardrail is changed on. The
// organisation's opens from the Projects screen.
export function guardrailLinks(ctx, refs) {
  const path = (g) =>
    ({
      org: "/projects",
      project: "/projects/" + encodeURIComponent(g.scope_id),
      key: "/keys/" + encodeURIComponent(g.scope_id),
    })[g.scope_type];
  const kind = { org: "organisation", project: "project", key: "key" };
  return pillLinks(ctx, refs, path, (g) => `${kind[g.scope_type]} ${g.name}`);
}

export function routerLinks(ctx, routers) {
  if (!routers.length) return h("span", { class: "muted" }, "None");
  return pillLinks(
    ctx,
    routers,
    (p) => "/routers/" + encodeURIComponent(p.alias),
    (p) => p.alias,
  );
}

function pillLinks(ctx, items, pathOf, labelOf) {
  return h(
    "div",
    { class: "wrap-chips" },
    items.map((it) =>
      h(
        "a",
        { class: "pill", href: pathOf(it), onClick: go(ctx, pathOf(it)) },
        labelOf(it),
      ),
    ),
  );
}

export function factLink(ctx, path, text, title) {
  return h("a", { href: path, title, onClick: go(ctx, path) }, text);
}

/** userFact names a user. Only an administrator has a user's page to open. */
export function userFact(ctx, id, name) {
  return isAdmin(ctx)
    ? factLink(ctx, "/users/" + encodeURIComponent(id), name, "Open this user")
    : h("span", { class: "muted" }, name);
}

// Without a budget the month's spend is still worth seeing.
function projectBudget(project) {
  if (!project.budget_micros) {
    return h(
      "span",
      { class: "faint" },
      `None · ${money(project.spend_micros)} this month`,
    );
  }
  return budgetUse(project);
}
