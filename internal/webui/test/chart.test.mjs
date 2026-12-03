// Unit tests for zooming a chart: what a drag picks, and how the span is
// kept in the address and named.

import { test } from "node:test";
import assert from "node:assert/strict";

import { pickBuckets, zoomSpan } from "../assets/chart.js";
import { zoomed, spanLabel, windowLabel } from "../assets/ui.js";

test("a drag picks the buckets nearest its ends", () => {
  // Seven buckets across 600 pixels from 40: one every 100 pixels.
  assert.deepEqual(pickBuckets(140, 360, 40, 600, 7), [1, 3]);
  // Backwards is the same drag.
  assert.deepEqual(pickBuckets(360, 140, 40, 600, 7), [1, 3]);
  // A short drag between two points picks the nearer one.
  assert.deepEqual(pickBuckets(150, 170, 40, 600, 7), [1, 1]);
  // Past either edge stays on the chart.
  assert.deepEqual(pickBuckets(-20, 900, 40, 600, 7), [0, 6]);
});

test("a span runs from the first bucket's start to the last one's end", () => {
  assert.deepEqual(
    zoomSpan("2026-12-01T00:00:00Z", "2026-12-03T00:00:00Z", "day"),
    { from: "2026-12-01T00:00:00Z", to: "2026-12-04T00:00:00Z" },
  );
  assert.deepEqual(
    zoomSpan("2026-12-01T13:00:00+00:00", "2026-12-01T13:00:00+00:00", "hour"),
    { from: "2026-12-01T13:00:00Z", to: "2026-12-01T14:00:00Z" },
  );
});

test("the zoom is read from the address only when it is a real span", () => {
  assert.deepEqual(
    zoomed("?from=2026-12-01T00:00:00Z&to=2026-12-02T00:00:00Z"),
    { from: "2026-12-01T00:00:00Z", to: "2026-12-02T00:00:00Z" },
  );
  assert.equal(zoomed(""), null);
  assert.equal(zoomed("?from=2026-12-01T00:00:00Z"), null);
  assert.equal(zoomed("?from=yesterday&to=today"), null);
  assert.equal(
    zoomed("?from=2026-12-02T00:00:00Z&to=2026-12-01T00:00:00Z"),
    null,
  );
});

test("a span is named by its days, or by its times when it cuts a day", () => {
  // Local times, so the test holds in any time zone.
  const at = (d, hour = 0) => new Date(2026, 11, d, hour).toISOString();
  const day = (d) =>
    new Date(2026, 11, d).toLocaleDateString(undefined, {
      month: "short",
      day: "numeric",
    });
  const time = (hour) =>
    new Date(2026, 11, 1, hour).toLocaleTimeString(undefined, {
      hour: "2-digit",
      minute: "2-digit",
    });

  // The end is left out, so a span to midnight ends on the day before.
  assert.equal(spanLabel(at(1), at(2)), day(1));
  assert.equal(spanLabel(at(1), at(4)), `${day(1)} – ${day(3)}`);
  assert.equal(
    spanLabel(at(1, 14), at(1, 18)),
    `${day(1)}, ${time(14)} – ${time(18)}`,
  );
  assert.equal(
    spanLabel(at(1, 14), at(2, 6)),
    `${day(1)}, ${time(14)} – ${day(2)}, ${time(6)}`,
  );

  // Days of a daily chart are UTC days, in any time zone.
  const utcDay = (d) =>
    new Date(Date.UTC(2026, 10, d)).toLocaleDateString(undefined, {
      month: "short",
      day: "numeric",
      timeZone: "UTC",
    });
  assert.equal(
    spanLabel("2026-11-19T00:00:00Z", "2026-11-30T00:00:00Z"),
    `${utcDay(19)} – ${utcDay(29)}`,
  );

  assert.equal(windowLabel({ since: "168h" }), "Last 7 days");
  assert.equal(windowLabel({ from: at(1), to: at(2) }), day(1));
});
