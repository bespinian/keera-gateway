// The MCP servers: the tools an agent calls, behind the same keys and
// guardrails as the models. A server belongs to one organisation.

import { api } from "../api.js";
import { orgNameOf } from "./orgs.js";
import {
  h,
  stat,
  compact,
  table,
  pill,
  num,
  ms,
  pct,
  icons,
  iconButton,
  copyText,
  field,
  aliasProblem,
  takenProblem,
  currentRange,
  rangePicker,
  bytes,
  plural,
  isAdmin,
  rowActions,
  rowLink,
  listHead,
  sectionHead,
  dash,
  banner,
  card,
  empty,
  deleteButton,
  formModal,
} from "../ui.js";
import { areaChart } from "../chart.js";
import { toolCallTable } from "./tools.js";
import { trafficCard } from "./detail.js";

const DELETE_WARNING =
  "Clients lose access to its tools. Its call log is kept. " +
  "To pause it instead, disable it.";

// mcpView lists the servers and each one's address. A server's calls are on
// its own screen.
export async function mcpView(ctx) {
  const canEdit = isAdmin(ctx);
  const [servers, connect] = await Promise.all([
    api.mcpServers(ctx.orgID).then((r) => r.data || []),
    api.connect().catch(() => null),
  ]);
  const base = baseOf(connect);
  ctx.setSubtitle(`${servers.length} ${plural(servers.length, "server")}`);

  const head = listHead(
    null,
    [],
    canEdit && {
      label: "Add MCP server",
      onClick: () => editServer(ctx, null),
    },
  );

  const columns = [
    {
      label: "Alias",
      sortKey: (m) => m.alias,
      cell: (m) =>
        h(
          "div",
          { class: "stack" },
          rowLink(
            ctx,
            "/mcp/" + encodeURIComponent(m.alias),
            m.alias,
            "This server's calls and tools",
          ),
          m.description
            ? h("span", { class: "faint small" }, m.description)
            : null,
        ),
    },
    {
      label: "Address for clients",
      cell: (m) => h("span", {}, urlOf(base, m.alias)),
    },
    {
      label: "Status",
      shrink: true,
      cell: (m) =>
        m.enabled ? pill("Enabled", "good") : pill("Disabled", "warn"),
    },
  ];
  if (canEdit) {
    columns.push({
      label: "",
      shrink: true,
      cell: (m) =>
        rowActions(ctx, m.alias, {
          editTitle: "Edit this server",
          onEdit: () => editServer(ctx, m),
          deleteTitle: "Delete this server",
          body: DELETE_WARNING,
          confirmLabel: "Delete server",
          remove: () => api.deleteMCPServer(m.org_id, m.alias),
        }),
    });
  }

  return h(
    "div",
    {},
    head,
    connect
      ? null
      : banner(
          "warn",
          "Could not load the gateway's address, so only the path is shown.",
        ),
    table(columns, servers, {
      emptyTitle: "No MCP servers yet",
      emptyBody: canEdit
        ? "MCP servers hold tools your models and agents can use when " +
          "fulfilling your tasks."
        : "An administrator adds them.",
      ctx,
      open: (m) => "/mcp/" + encodeURIComponent(m.alias),
    }),
  );
}

// mcpDetailView is one server: its calls over time, each tool's calls, and
// the latest calls. Only an admin may read the call log, so a member sees
// the address alone.
export async function mcpDetailView(ctx) {
  const canEdit = isAdmin(ctx);
  const since = currentRange();
  const read = (params) =>
    canEdit
      ? api
          .toolCalls({ org_id: ctx.orgID, since, server: ctx.param, ...params })
          .catch(() => null)
      : null;
  const [servers, connect, series, summary, calls] = await Promise.all([
    api.mcpServers(ctx.orgID).then((r) => r.data || []),
    api.connect().catch(() => null),
    read({ series: "1" }),
    read({ summary: "1" }),
    read({ limit: 100 }),
  ]);
  const m = servers.find((s) => s.alias === ctx.param) || null;

  ctx.setTitle(
    ctx.param,
    m ? m.description || "" : `no longer in ${orgNameOf(ctx)}`,
    !m ? pill("Deleted", "bad") : m.enabled ? null : pill("Disabled", "warn"),
  );

  const wrap = h(
    "div",
    {},
    listHead(m ? address(baseOf(connect), m.alias) : null, [
      canEdit ? rangePicker(ctx, since) : null,
      m && canEdit
        ? h(
            "button",
            {
              class: "btn",
              title: "Edit this server",
              onClick: () => editServer(ctx, m),
            },
            "Edit",
          )
        : null,
      m && canEdit
        ? deleteButton(ctx, m.alias, "/mcp", {
            title: "Delete this server",
            body: DELETE_WARNING,
            confirmLabel: "Delete server",
            remove: () => api.deleteMCPServer(m.org_id, m.alias),
          })
        : null,
    ]),
  );

  // A removed server still has calls, which is usually why someone is here.
  if (!m) {
    wrap.append(
      banner(
        "warn",
        `This alias is no longer one of ${orgNameOf(ctx)}'s MCP servers. ` +
          "Its calls are below.",
      ),
    );
  }
  if (!canEdit) {
    wrap.append(
      card(
        "Calls",
        empty(
          "Only administrators see the calls",
          "Point a client at the address above, with a Keera key.",
        ),
      ),
    );
    return wrap;
  }
  if (!series || !summary || !calls) {
    wrap.append(
      banner("bad", "Could not load the tool calls. Reload to try again."),
    );
    return wrap;
  }

  const tools = summary.data || [];
  wrap.append(figures(tools));
  wrap.append(
    trafficCard(
      { requests: sumOf(tools, "calls"), failed: sumOf(tools, "failed") },
      {
        // Failures are rare and would vanish on the same scale.
        chart: areaChart(series.data || [], {
          bucket: series.bucket,
          title: "Calls over time",
          value: (p) => p.calls,
          describe: (p) => [
            `${num(p.calls)} ${plural(p.calls, "call")}` +
              (p.failed ? ` · ${num(p.failed)} failed` : ""),
          ],
        }),
        none: [
          "No calls in this period",
          "Pick a longer period, or point a client at this server's " +
            "address with a Keera key.",
        ],
      },
    ),
  );

  const gap = { marginTop: "24px" };
  wrap.append(
    sectionHead("Tools", "each tool's calls in this period", gap),
    table(
      [
        {
          label: "Tool",
          sortKey: (t) => t.tool,
          cell: (t) => h("span", { class: "mono" }, t.tool),
        },
        {
          label: "Calls",
          num: true,
          sortKey: (t) => t.calls,
          cell: (t) => num(t.calls),
        },
        {
          label: "Failed",
          num: true,
          sortKey: (t) => t.failed,
          cell: (t) => countPill(t.failed, "bad"),
        },
        {
          label: "Not allowed",
          num: true,
          sortKey: (t) => t.denied,
          cell: (t) => countPill(t.denied, "warn"),
        },
        {
          label: "Refused",
          num: true,
          sortKey: (t) => t.refused,
          cell: (t) => countPill(t.refused, "warn"),
        },
        {
          label: "Median",
          num: true,
          sortKey: (t) => t.latency_median_ms,
          cell: (t) => ms(t.latency_median_ms),
        },
        {
          label: "Sent",
          num: true,
          sortKey: (t) => t.arg_bytes,
          cell: (t) => bytes(t.arg_bytes),
        },
        {
          label: "Back",
          num: true,
          sortKey: (t) => t.result_bytes,
          cell: (t) => bytes(t.result_bytes),
        },
      ],
      tools,
      {
        sortBy: "Calls",
        sortDir: "desc",
        emptyTitle: "No tool calls in this period",
        emptyBody: "Nothing has called this server's tools yet.",
      },
    ),
    sectionHead("Requests", "newest first, at most 100", gap),
    toolCallTable(calls.data || [], {
      bareTool: true,
      emptyBody: "Nothing has called a tool in this period.",
    }),
  );
  return wrap;
}

function baseOf(connect) {
  return ((connect && connect.gateway_url) || "").replace(/\/$/, "");
}

function urlOf(base, alias) {
  return `${base}/mcp/${alias}`;
}

function address(base, alias) {
  const url = urlOf(base, alias);
  return h(
    "span",
    { class: "row-tight" },
    h("span", { class: "mono" }, url),
    iconButton(icons.copy, "Copy", () => copyText(url)),
  );
}

// figures are the four numbers above the chart, as on every detail screen.
// They add up the tools' rows: the server keeps no median across tools.
const sumOf = (rows, key) => rows.reduce((n, r) => n + (r[key] || 0), 0);

function figures(tools) {
  const sum = (key) => sumOf(tools, key);
  const calls = sum("calls");
  const failed = sum("failed");
  const denied = sum("denied");
  const refused = sum("refused");
  const sent = sum("arg_bytes");
  const back = sum("result_bytes");
  return h(
    "div",
    { class: "grid grid-4" },
    stat(
      "Calls",
      compact(calls),
      calls
        ? `to ${num(tools.length)} ${plural(tools.length, "tool")}`
        : "none in this period",
    ),
    stat(
      "Failed",
      pct(failed, calls),
      failed ? `${num(failed)} ${plural(failed, "call")}` : "none failed",
    ),
    stat(
      "Blocked",
      pct(denied + refused, calls),
      denied + refused
        ? `${num(denied)} not allowed · ${num(refused)} refused`
        : "none blocked",
    ),
    stat(
      "Data",
      bytes(sent + back),
      `${bytes(sent)} sent · ${bytes(back)} back`,
    ),
  );
}

// countPill fades out a zero so any other count stands out.
function countPill(n, tone) {
  return n ? pill(num(n), tone) : dash();
}

function editServer(ctx, existing) {
  const m = existing || { enabled: true };
  const orgID = existing ? existing.org_id : ctx.orgID;
  const input = (value, props = {}) =>
    h("input", {
      class: "input",
      value: value || "",
      ...props,
    });

  const alias = input(m.alias, {
    class: "input mono",
    placeholder: "github",
    disabled: !!existing,
  });
  const url = input(m.url, {
    class: "input mono",
    placeholder: "https://mcp.example.ch/mcp",
  });
  const description = input(m.description, {
    placeholder: "Issues and pull requests",
  });
  // No placeholder: naming Authorization here sends the value without
  // "Bearer ", which is not what an empty field does.
  const authHeader = input(m.auth_header, { class: "input mono" });

  // Write-only: an empty field keeps the stored credential.
  const apiKey = h("input", {
    class: "input",
    type: "password",
    autocomplete: "off",
    placeholder: m.has_api_key
      ? "•••••••• stored - type to replace"
      : "the server's token",
  });
  const clearKey = m.has_api_key ? h("input", { type: "checkbox" }) : null;
  const enabled = h("input", {
    type: "checkbox",
    checked: m.enabled !== false,
  });

  const body = h(
    "form",
    { onSubmit: (e) => e.preventDefault() },
    field("Alias", alias, "Used in the address clients connect to."),
    field("Description", description, "What the server is for, in a sentence."),
    field("Endpoint", url, "The server's Streamable HTTP address."),
    field(
      "Credential",
      apiKey,
      h(
        "span",
        {},
        "The gateway sends it to the server. Clients never see it. Stored encrypted.",
        clearKey
          ? h(
              "label",
              { class: "row-tight", style: { marginTop: "6px" } },
              clearKey,
              "Remove the stored credential",
            )
          : null,
      ),
    ),
    field(
      "Header",
      authHeader,
      "The header for the credential. Empty sends it as a bearer token in " +
        "Authorization. A header named here, Authorization too, gets the value " +
        "as is.",
    ),
    h("label", { class: "row-tight" }, enabled, "Enabled"),
  );

  formModal({
    title: existing ? `Edit ${m.alias}` : "Add MCP server",
    body,
    submitLabel: existing ? "Save" : "Add MCP server",
    done: existing ? "MCP server saved" : "MCP server added",
    ctx,
    submit: async () => {
      const name = alias.value.trim();
      const problem = existing ? "" : aliasProblem(name);
      if (problem) throw new Error(problem);
      if (!url.value.trim())
        throw new Error("The server's address is required.");
      // Sent only when typed or cleared: "" would wipe it.
      let credential;
      if (clearKey && clearKey.checked) credential = "";
      else if (apiKey.value) credential = apiKey.value;
      if (!existing) {
        const taken = takenProblem(
          (await api.mcpServers(orgID)).data,
          name,
          "MCP server",
        );
        if (taken) throw new Error(taken);
      }
      await api.putMCPServer(orgID, name, {
        url: url.value.trim(),
        description: description.value.trim(),
        auth_header: authHeader.value.trim(),
        enabled: enabled.checked,
        ...(credential === undefined ? {} : { api_key: credential }),
      });
    },
  });
}
