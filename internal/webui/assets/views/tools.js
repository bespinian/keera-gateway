// Tool calls an agent made through the gateway's MCP servers, for a session's
// screen and the MCP screen.
//
// No call content is kept. Tool, outcome, time and bytes are enough to spot
// an agent looping on one tool.

import { h, table, pill, ms, bytes, capitalise, when, timeKey } from "../ui.js";
import { statusCell } from "./requestlog.js";

const OUTCOMES = {
  ok: ["Success", "good"],
  tool_error: ["Tool failed", "warn"],
  error: ["No result", "bad"],
  denied: ["Not allowed", "warn"],
  refused: ["Refused by a filter", "warn"],
  input_required: ["Asked for input", ""],
};

function toolOutcome(outcome) {
  // An unknown outcome is still shown as a word.
  const [label, tone] = OUTCOMES[outcome] || [
    capitalise(outcome).replace(/_/g, " "),
    "",
  ];
  return pill(label, tone);
}

// bareTool leaves out the server, on a screen that is already about one.
function toolName(t, opts) {
  return opts.bareTool ? t.tool : `${t.server}/${t.tool}`;
}

export function toolCallTable(rows, opts = {}) {
  return table(
    [
      {
        label: "When",
        sortKey: (t) => timeKey(t.created_at),
        cell: (t) => when(t.created_at),
      },
      {
        // Drawn as the request log's status, with the outcome in place of
        // the HTTP status.
        label: "Status",
        sortKey: (t) => t.outcome,
        cell: (t) => statusCell(toolOutcome(t.outcome), t.outcome, t.error),
      },
      {
        label: "Tool",
        sortKey: (t) => toolName(t, opts),
        cell: (t) => h("span", { class: "mono" }, toolName(t, opts)),
      },
      {
        label: "Duration",
        num: true,
        shrink: true,
        sortKey: (t) => t.latency_ms,
        cell: (t) => h("span", { class: "nowrap" }, ms(t.latency_ms)),
      },
      {
        label: "Sent",
        num: true,
        shrink: true,
        sortKey: (t) => t.arg_bytes,
        cell: (t) => h("span", { class: "nowrap" }, bytes(t.arg_bytes)),
      },
      {
        label: "Received",
        num: true,
        shrink: true,
        sortKey: (t) => t.result_bytes,
        cell: (t) => h("span", { class: "nowrap" }, bytes(t.result_bytes)),
      },
    ],
    rows,
    {
      sortBy: "When",
      sortDir: opts.sortDir || "desc",
      emptyTitle: "No tool calls",
      emptyBody: opts.emptyBody,
    },
  );
}
