// Providers: the hosted providers Keera Gateway knows, and the organisation's
// custom providers beside them. Models are added from the catalogue; this
// screen says where they can come from, and is where custom providers are
// added and changed.

import { api } from "../api.js";
import {
  h,
  table,
  pill,
  plural,
  dash,
  num,
  isAdmin,
  listHead,
  rowActions,
  rowNote,
  providerMark,
} from "../ui.js";
import { locationCell, modelSelects, providerName } from "./models.js";
import {
  customProviders,
  addCustomProvider,
  editCustomProvider,
  deleteWarning,
  customMark,
  providerOf,
} from "./customproviders.js";

export async function providersView(ctx) {
  const admin = isAdmin(ctx);
  const [builtIn, customs, models] = await Promise.all([
    api.providers().then((r) => r.data || []),
    customProviders(ctx.orgID),
    ctx.orgID ? api.models(ctx.orgID).then((r) => r.data || []) : [],
  ]);
  const selects = modelSelects(builtIn);

  // One row shape for both, so they sort and search together.
  const rows = [
    ...builtIn.map((p) => ({
      name: p.name,
      label: providerName(p.name),
      note: p.summary,
      location: p.location,
      // The models it offers, as the catalogue lists them.
      models: (p.models || []).length,
    })),
    ...customs.map((c) => ({
      name: providerOf(c),
      label: providerName(providerOf(c)),
      // Only administrators see where it runs.
      note: c.backend,
      location: c.location,
      models: models.filter((m) => m.provider === providerOf(c)).length,
      custom: c,
    })),
  ];
  ctx.setSubtitle(
    `${builtIn.length} built-in, ${customs.length} custom ` +
      plural(customs.length, "provider"),
  );

  const head = listHead(
    null,
    [],
    admin && {
      label: "Add provider",
      onClick: () => addCustomProvider(ctx, ctx.orgID, selects),
    },
  );

  const list = table(
    [
      {
        label: "Provider",
        sortKey: (r) => r.label.toLowerCase(),
        cell: (r) =>
          h(
            "div",
            { class: "stack" },
            h(
              "span",
              { class: "row-tight" },
              (r.custom ? customMark() : providerMark(r.name)) || null,
              r.label,
              r.custom ? pill("Custom") : null,
            ),
            r.note ? rowNote(r.note) : null,
          ),
      },
      {
        label: "Location",
        shrink: true,
        sortKey: (r) => r.location || "",
        cell: (r) => locationCell(r.location),
      },
      {
        label: "Models",
        num: true,
        shrink: true,
        sortKey: (r) => r.models,
        cell: (r) => num(r.models),
      },
      {
        // Built-in providers are a fixed list, so only a custom one reads
        // its backend's models.
        label: "Discovery",
        shrink: true,
        sortKey: (r) => (r.custom?.discover ? 1 : 0),
        cell: (r) => discoveryCell(r.custom),
      },
      // Built-in providers are part of the build, so only a custom one can
      // be changed.
      admin && {
        label: "",
        shrink: true,
        cell: (r) =>
          r.custom
            ? rowActions(ctx, r.custom.name, {
                editTitle: "Edit this provider",
                onEdit: () =>
                  editCustomProvider(ctx, ctx.orgID, r.custom, selects, models),
                deleteTitle: "Delete this provider",
                body: deleteWarning,
                confirmLabel: "Delete provider",
                remove: () =>
                  api.deleteCustomProvider(ctx.orgID, r.custom.name),
              })
            : null,
      },
    ].filter(Boolean),
    rows,
    {
      emptyTitle: "No providers",
      emptyBody: "This build knows no hosted providers.",
      sortBy: "Provider",
      search: (r) =>
        [r.name, r.label, r.note || "", r.location || ""].join(" "),
      searchLabel: "providers",
      choices: [
        {
          label: "Kinds of provider",
          options: [
            { value: "built-in", label: "Built-in" },
            { value: "custom", label: "Custom" },
          ],
          test: (r, v) => (v === "custom") === !!r.custom,
        },
      ],
      ctx,
    },
  );

  return h("div", {}, head, list);
}

// discoveryCell says whether a custom provider reads its backend's list, and
// how the last read went.
function discoveryCell(c) {
  if (!c) return dash();
  if (!c.discover) return h("span", { class: "muted" }, "Off");
  if (c.error) return h("span", { title: c.error }, pill("Read failed", "bad"));
  return pill("On", "good");
}
