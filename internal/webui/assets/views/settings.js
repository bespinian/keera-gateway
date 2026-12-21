// Settings: the organisation itself and its guardrails, the ceiling for every
// project and key. An administrator edits the guardrails and can delete the
// organisation. Only an operator changes the name and email domain, as the
// domain decides which organisation a sign-in joins. An operator deletes
// organisations under Organisations.

import { api } from "../api.js";
import {
  h,
  icon,
  icons,
  card,
  link,
  busyButton,
  emptyState,
  isAdmin,
} from "../ui.js";
import { facts } from "./detail.js";
import { openGuardrails, guardrailFacts } from "./guardrails.js";
import { orgSettings, deleteOrg } from "./orgs.js";

export async function settingsView(ctx) {
  const orgID = ctx.orgID || ctx.state.me.org_id;
  const [orgsRes, limits, modelsRes] = await Promise.all([
    api.orgs(),
    api.guardrails("org", orgID),
    api.models(orgID).catch(() => ({ data: [] })),
  ]);
  const org = (orgsRes.data || []).find((o) => o.id === orgID);
  if (!org) {
    return emptyState(
      "No such organisation",
      "It was deleted, or you no longer belong to it.",
    );
  }
  const models = (modelsRes.data || []).filter((m) => m.enabled !== false);
  ctx.setSubtitle(org.name);

  const operator = ctx.state.me.unrestricted;
  const note = [
    org.email_domain
      ? "People who sign in with an email at this domain join this organisation."
      : "",
    operator ? "" : "Only an operator can change the name or domain.",
  ]
    .filter(Boolean)
    .join(" ");
  const about = card(
    "Organisation",
    [
      facts([
        ["Name", org.name],
        ["ID", h("span", { class: "mono" }, org.id)],
        [
          "Email domain",
          org.email_domain
            ? h("span", { class: "mono" }, org.email_domain)
            : h("span", { class: "faint" }, "None"),
        ],
      ]),
      note
        ? h("p", { class: "hint", style: { marginBottom: 0 } }, note)
        : null,
    ],
    {
      tools: operator
        ? h(
            "button",
            {
              class: "btn btn-sm",
              title: "Change the name or email domain",
              onClick: () => orgSettings(ctx, org),
            },
            icon(icons.pencil),
            "Edit",
          )
        : null,
    },
  );

  const guardrails = card(
    "Guardrails",
    [
      facts(guardrailFacts(limits)),
      h(
        "p",
        { class: "hint", style: { marginBottom: 0 } },
        "The ceiling for the whole organisation. Projects and keys can " +
          "narrow it, never widen it. Each shows its own under ",
        link(ctx, "/projects", "Projects"),
        " and ",
        link(ctx, "/keys", "API keys"),
        ".",
      ),
    ],
    {
      tools: busyButton(
        { class: "btn btn-sm", title: "Change the organisation's guardrails" },
        [icon(icons.pencil), "Edit"],
        () =>
          openGuardrails(ctx, {
            scope: "org",
            id: orgID,
            name: org.name,
            models,
            orgID,
          }),
      ),
    },
  );

  // The server refuses what the operator has to settle first, and says why.
  const leave =
    isAdmin(ctx) && !operator
      ? card(
          "Delete organisation",
          h(
            "p",
            { class: "hint", style: { marginBottom: 0 } },
            "Deletes this organisation with its projects, people and keys, " +
              "your own account too. It cannot be undone, and needs a " +
              "sign-in from the last 15 minutes.",
          ),
          {
            tools: h(
              "button",
              {
                class: "btn btn-sm btn-danger",
                title: `Delete ${org.name}`,
                onClick: () => deleteOrg(ctx, org, { own: true }),
              },
              icon(icons.trash),
              "Delete",
            ),
          },
        )
      : null;

  return h("div", { class: "grid grid-2" }, about, guardrails, leave);
}
