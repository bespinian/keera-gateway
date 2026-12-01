// Rate limits and budgets, for the guardrails dialog and a router's steps.

import { h, num, compact, money, meter, field, when } from "../ui.js";

// As in 60 req/min.
const PER = { minute: "min", day: "day", month: "month" };

/** rateShort is one rate limit for a list of chips, such as "120 req/min". */
export function rateShort(rl) {
  const per = PER[rl.period || "minute"] || rl.period;
  const bits = [];
  if (rl.requests > 0) bits.push(`${num(rl.requests)} req/${per}`);
  if (rl.tokens > 0) bits.push(`${compact(rl.tokens)} tok/${per}`);
  return bits;
}

/** budgetShort is one budget on a card, such as "CHF 50.00 / month",
 *  with its throttle, such as "then 5 req/min". */
export function budgetShort(b) {
  return withThrottle(`${money(b.budget_micros)} / ${b.period || "month"}`, b);
}

/** budgetText is one budget, such as "CHF 50.00 per month", with its
 *  throttle like budgetShort. */
export function budgetText(b) {
  return withThrottle(
    `${money(b.budget_micros)} per ${b.period || "month"}`,
    b,
  );
}

function withThrottle(text, b) {
  return b.throttle ? `${text}, then ${throttleShort(b.throttle)}` : text;
}

/** throttleShort is what a spent budget still lets through, such as
 *  "5 req/min · 50k tok/min". A throttle has no period, so it reads as per
 *  minute. */
function throttleShort(t) {
  return rateShort(t).join(" · ");
}

/** budgetUse is a meter that warns from 80%, the amounts, and when it
 *  resets. */
export function budgetUse(b) {
  const frac = b.spend_micros / b.budget_micros;
  return h(
    "div",
    { class: "stack", style: { gap: "6px" } },
    meterRow(frac),
    h(
      "span",
      { class: "muted small" },
      `${money(b.spend_micros)} of ${budgetText(b)}`,
      b.resets_at ? resetsAt(b.resets_at) : "",
      frac < 1
        ? ""
        : b.throttle
          ? " · used up, so requests are slowed until it resets"
          : " · used up, so requests are refused until it resets",
    ),
  );
}

/** stepUse is how much of a router step's budget, or rate limit per day or
 *  month, is used, small enough for the step's card. The card already says
 *  how much the step allows. */
export function stepUse(l) {
  let frac = 0;
  let text;
  let resets = "";
  if (l.budget) {
    frac = l.budget.spend_micros / l.budget.budget_micros;
    text = `${money(l.budget.spend_micros)} spent`;
    if (l.budget.resets_at) resets = resetsAt(l.budget.resets_at);
  } else {
    const parts = [];
    for (const [limit, used, show] of [
      [l.rate.requests, l.rate.requests_used || 0, (n) => `${num(n)} req`],
      [l.rate.tokens, l.rate.tokens_used || 0, (n) => `${compact(n)} tok`],
    ]) {
      if (!(limit > 0)) continue;
      parts.push(show(used));
      frac = Math.max(frac, used / limit);
    }
    text = `${parts.join(" · ")} used`;
  }
  return h(
    "div",
    { class: "stack", style: { gap: "4px" } },
    meterRow(frac),
    h("span", { class: "muted small" }, frac >= 1 ? "Used up" : text, resets),
  );
}

function resetsAt(iso) {
  return [" · resets ", when(iso, { cls: null })];
}

function meterRow(frac) {
  const tone = frac >= 1 ? "bad" : frac >= 0.8 ? "warn" : "";
  return h(
    "div",
    { class: "row-tight" },
    meter(frac, tone),
    h("span", { class: "muted nowrap small" }, `${Math.round(frac * 100)}%`),
  );
}

/** rateFields edits a rate limit; the first of periods is the default.
 *  read throws when neither count is set, and leaves out the one that is
 *  not. */
export function rateFields(cur, periods, hint) {
  const requests = numberInput(cur.requests, "60");
  const tokens = numberInput(cur.tokens, "200000");
  const period = periodSelect(periods, cur.period || periods[0]);
  return {
    el: h(
      "div",
      {},
      h(
        "div",
        { class: "field-row" },
        field("Requests", requests, "Empty for no limit on requests."),
        field("Tokens", tokens, "Empty for no limit on tokens."),
      ),
      field("Per", period, hint),
    ),
    read: () => {
      const out = { period: period.value };
      const r = whole(requests);
      const t = whole(tokens);
      if (r) out.requests = r;
      if (t) out.tokens = t;
      if (!r && !t)
        throw new Error("Set a number of requests or tokens, or both.");
      return out;
    },
  };
}

/** budgetFields edits a budget, like rateFields. hint goes under both
 *  fields. With throttle, a choice below says whether a spent budget refuses
 *  or throttles requests, and shows what it still lets through per minute
 *  only when it throttles; a router step's budget has no throttle. */
export function budgetFields(cur, periods, hint, { throttle = false } = {}) {
  const amount = amountInput(cur.budget_micros);
  const period = periodSelect(periods, cur.period || periods[0]);
  const t = throttle ? throttleFields(cur.throttle) : null;
  return {
    el: h(
      "div",
      {},
      h(
        "div",
        { class: "field-row" },
        field("Amount (CHF)", amount),
        field("Per", period),
      ),
      h("div", { class: "hint" }, hint),
      t && t.el,
    ),
    read: () => {
      const out = { budget_micros: amountOf(amount), period: period.value };
      const th = t && t.read();
      if (th) out.throttle = th;
      return out;
    },
  };
}

/** throttleFields is the choice and the counts of a budget's throttle.
 *  read returns null when it refuses, and throws when it throttles with
 *  neither count. */
function throttleFields(cur) {
  const mode = h(
    "select",
    { class: "select" },
    h("option", { value: "refuse", selected: !cur }, "Refuse requests"),
    h("option", { value: "throttle", selected: !!cur }, "Throttle requests"),
  );
  const requests = numberInput(cur && cur.requests, "5");
  const tokens = numberInput(cur && cur.tokens, "50000");
  const counts = h(
    "div",
    { style: { marginTop: "12px" } },
    h(
      "div",
      { class: "field-row" },
      field("Requests per minute", requests),
      field("Tokens per minute", tokens),
    ),
    h(
      "div",
      { class: "hint" },
      "What may still go through once the budget is spent, until it " +
        "resets. Spend then goes past the budget. Empty for no limit on " +
        "that count.",
    ),
  );
  const throttles = () => mode.value === "throttle";
  const sync = () => {
    counts.hidden = !throttles();
  };
  mode.addEventListener("change", sync);
  sync();
  return {
    el: h(
      "div",
      { style: { marginTop: "20px" } },
      field("When used up", mode),
      counts,
    ),
    read: () => {
      if (!throttles()) return null;
      const out = {};
      const r = whole(requests);
      const k = whole(tokens);
      if (r) out.requests = r;
      if (k) out.tokens = k;
      if (!r && !k)
        throw new Error(
          "Set requests or tokens per minute, or choose to refuse requests.",
        );
      return out;
    },
  };
}

function periodSelect(periods, chosen) {
  return h(
    "select",
    { class: "select" },
    periods.map((p) =>
      h("option", { value: p, selected: p === chosen }, `per ${p}`),
    ),
  );
}

function numberInput(value, placeholder) {
  return h("input", {
    class: "input",
    type: "number",
    min: "0",
    step: "1",
    placeholder,
    value: value || "",
  });
}

/** whole returns 0 for an empty input. */
function whole(input) {
  const v = parseInt(input.value, 10);
  return Number.isFinite(v) && v > 0 ? v : 0;
}

function amountInput(micros) {
  return h("input", {
    class: "input",
    type: "number",
    min: "0",
    step: "0.01",
    placeholder: "50",
    value: micros ? micros / 1e6 : "",
  });
}

/** amountOf returns micros, or throws when not above zero. */
function amountOf(input) {
  const v = parseFloat(input.value);
  if (!Number.isFinite(v) || v <= 0) {
    throw new Error("Set an amount above zero.");
  }
  return Math.round(v * 1e6);
}
