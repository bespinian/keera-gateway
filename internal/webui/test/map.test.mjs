// Unit tests for how often the traffic map rereads its window.

import { test } from "node:test";
import assert from "node:assert/strict";

import { refreshEvery } from "../assets/views/map.js";

test("a longer window is reread less often", () => {
  assert.equal(refreshEvery("24h"), 30e3);
  assert.equal(refreshEvery("168h"), 210e3);
  assert.equal(refreshEvery("720h"), 15 * 60e3);
});

test("the map rereads at least every half minute and every quarter hour", () => {
  assert.equal(refreshEvery("1h"), 30e3);
  assert.equal(refreshEvery("2160h"), 15 * 60e3);
  // An unreadable window reads as a day.
  assert.equal(refreshEvery(""), 30e3);
});
