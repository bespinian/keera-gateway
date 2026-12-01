// Unit tests for how the panel words budgets and their throttles.

import { test } from "node:test";
import assert from "node:assert/strict";

import { budgetShort, budgetText } from "../assets/views/limits.js";

test("a budget without a throttle names only its amount", () => {
  const b = { budget_micros: 50_000_000, period: "month" };
  assert.doesNotMatch(budgetText(b), /then/);
  assert.doesNotMatch(budgetShort(b), /then/);
});

test("a budget's throttle is named after its amount", () => {
  const b = {
    budget_micros: 50_000_000,
    period: "day",
    throttle: { requests: 5, tokens: 50_000 },
  };
  assert.match(budgetText(b), /per day, then 5 req\/min · 50k tok\/min$/);
  assert.match(budgetShort(b), /\/ day, then 5 req\/min/);
});
