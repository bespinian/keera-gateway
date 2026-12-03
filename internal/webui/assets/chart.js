// The panel's charts, drawn as inline SVG by hand: a charting library would
// be the largest dependency in a binary with almost none.

import {
  h,
  svg,
  compact,
  money,
  num,
  empty,
  spanLabel,
  dayLabel,
  clockLabel,
} from "./ui.js";

const PAD = { top: 12, right: 8, bottom: 22, left: 42 };

// The width before the chart can be measured, close to a real card so the
// first paint does not shift.
const GUESS_W = 900;
const MIN_W = 280;
const HEIGHT = 190;

/**
 * areaChart draws requests over time with failures as a baseline bar.
 * points: [{ at, requests, tokens, cost_micros, failed }]. For something
 * other than requests, value reads a point's count, describe gives its lines
 * in the tip and title names the chart. With onZoom, a drag across the chart
 * picks a span, which onZoom gets as two RFC 3339 times.
 */
export function areaChart(
  points,
  {
    bucket = "day",
    value = (p) => p.requests,
    describe = describeRequests,
    title = "Requests over time",
    onZoom = null,
  } = {},
) {
  if (!points || points.length === 0) {
    return noData("No requests in this period");
  }
  // A single point has no line, so it becomes a flat pair.
  const data = points.length === 1 ? [points[0], { ...points[0] }] : points;
  return responsive((w, tip) =>
    paintArea(data, w, HEIGHT, { bucket, tip, value, describe, title, onZoom }),
  );
}

function describeRequests(p) {
  return [
    `${num(p.requests)} requests · ${compact(p.tokens)} tokens`,
    money(p.cost_micros) + (p.failed ? ` · ${num(p.failed)} failed` : ""),
  ];
}

/**
 * lineChart draws one line per series over the same times, with a legend.
 * lines: [{ label, color, counts, dashed }], counts holding one number per
 * time in at. For something other than requests, value formats a count in
 * the tip, axis on the axis, title names the chart and none says it is empty.
 * onZoom is as for areaChart.
 */
export function lineChart(
  at,
  lines,
  {
    bucket = "day",
    value = num,
    axis = compact,
    title = "Requests over time",
    none = "No requests in this period",
    onZoom = null,
  } = {},
) {
  if (!at || at.length === 0 || !lines || lines.length === 0) {
    return noData(none);
  }
  const times = at.length === 1 ? [at[0], at[0]] : at;
  const series =
    at.length === 1
      ? lines.map((l) => ({ ...l, counts: [l.counts[0], l.counts[0]] }))
      : lines;
  const holder = responsive((w, tip) =>
    paintLines(times, series, w, HEIGHT, {
      bucket,
      tip,
      value,
      axis,
      title,
      onZoom,
    }),
  );
  holder.append(
    h(
      "div",
      { class: "chart-legend" },
      lines.map((l) => h("span", { class: "chart-key" }, swatch(l), l.label)),
    ),
  );
  return holder;
}

function noData(text) {
  return h("div", { class: "chart-holder" }, empty(text));
}

function swatch(l) {
  return h("span", {
    class: "chart-swatch" + (l.dashed ? " dashed" : ""),
    style: { background: l.color },
  });
}

// responsive draws in real pixels, as a stretched grid would stretch the
// labels too. A detached element has no width, so it is drawn at a guess and
// redrawn once its width is known.
function responsive(paint) {
  const holder = h("div", { class: "chart-holder" });
  const tip = h("div", { class: "chart-tip", style: { display: "none" } });
  let drawnAt = 0;
  function draw(width) {
    const w = Math.max(MIN_W, Math.round(width));
    if (w === drawnAt) return;
    drawnAt = w;
    const plot = paint(w, tip);
    const old = holder.querySelector("svg.chart");
    if (old) {
      // The shape the pointer was over is gone.
      tip.style.display = "none";
      old.replaceWith(plot);
    } else {
      holder.prepend(plot);
    }
  }

  draw(GUESS_W);
  holder.append(tip);
  // The height does not follow the width, so a redraw cannot cause another
  // resize.
  new ResizeObserver((entries) => {
    draw(entries[entries.length - 1].contentRect.width);
  }).observe(holder);
  return holder;
}

// frame is what every chart shares: scales, grid, time labels, a hover
// target per time that fills the tip through describe, and with onZoom a drag
// that picks a span.
function frame(
  times,
  maxY,
  W,
  H,
  { bucket, tip, describe, axis = compact, onZoom = null },
) {
  const n = times.length;
  const innerW = W - PAD.left - PAD.right;
  const innerH = H - PAD.top - PAD.bottom;
  const niceMax = niceCeil(Math.max(1, maxY));
  const x = (i) => PAD.left + (n === 1 ? innerW / 2 : (i / (n - 1)) * innerW);
  const y = (v) => PAD.top + innerH - (v / niceMax) * innerH;
  const path = (values) =>
    values
      .map(
        (v, i) => `${i === 0 ? "M" : "L"}${x(i).toFixed(1)},${y(v).toFixed(1)}`,
      )
      .join(" ");

  // Counts are whole, so a scale up to 1 has no half line.
  const ticks = [...new Set([0, 0.5, 1].map((f) => Math.round(niceMax * f)))];
  const grid = ticks.map((t) => [
    svg("line", {
      class: "grid-line",
      x1: PAD.left,
      x2: W - PAD.right,
      y1: y(t).toFixed(1),
      y2: y(t).toFixed(1),
    }),
    svg(
      "text",
      {
        class: "axis-text",
        x: PAD.left - 7,
        y: (y(t) + 3.5).toFixed(1),
        "text-anchor": "end",
      },
      axis(t),
    ),
  ]);

  const cursor = svg("line", {
    class: "cursor-line",
    x1: 0,
    x2: 0,
    y1: PAD.top,
    y2: PAD.top + innerH,
    opacity: 0,
  });

  // The tip sits beside from..to, for a hover as for a drag.
  const showTip = (from, to, ...children) => {
    tip.replaceChildren(...children);
    placeTip(tip, from, to, 12, W);
    tip.style.top = "6px";
  };
  const hideTip = () => {
    cursor.setAttribute("opacity", 0);
    tip.style.display = "none";
  };

  const hits = times.map((at, i) => {
    const w = innerW / n;
    return svg("rect", {
      class: "hit",
      x: (PAD.left + i * w).toFixed(1),
      y: PAD.top,
      width: w.toFixed(1),
      height: innerH,
      onMouseenter: () => {
        cursor.setAttribute("x1", x(i).toFixed(1));
        cursor.setAttribute("x2", x(i).toFixed(1));
        cursor.setAttribute("opacity", 1);
        showTip(
          x(i),
          x(i),
          h("div", { class: "t" }, bucketLabel(at, bucket, true)),
          ...describe(i),
        );
      },
      onMouseleave: hideTip,
    });
  });

  // Label as many positions as fit: a date needs about 70 pixels. The last
  // bucket is always named, and a label that would overlap it is dropped.
  const last = n - 1;
  const step = Math.max(1, Math.ceil(n / Math.max(2, Math.floor(innerW / 70))));
  const labelled = new Set([last]);
  for (let i = 0; i < last; i += step) {
    if (x(last) - x(i) >= 60) labelled.add(i);
  }
  const labels = times.map((at, i) =>
    labelled.has(i)
      ? svg(
          "text",
          {
            class: "axis-text",
            x: x(i).toFixed(1),
            y: H - 6,
            "text-anchor": i === 0 ? "start" : i === last ? "end" : "middle",
          },
          bucketLabel(at, bucket, false),
        )
      : null,
  );

  // A chart of one bucket has nothing to pick from.
  const zoomable = onZoom && times[0] !== times[last];
  const band = zoomable
    ? svg("rect", { class: "zoom-band", y: PAD.top, height: innerH })
    : null;

  const chart = (label, ...marks) => {
    const plot = svg(
      "svg",
      {
        class: "chart" + (zoomable ? " zoomable" : ""),
        viewBox: `0 0 ${W} ${H}`,
        width: W,
        height: H,
        role: "img",
        "aria-label": zoomable ? `${label}. Drag across it to zoom in.` : label,
      },
      grid,
      ...marks,
      band,
      cursor,
      labels,
      hits,
    );
    if (zoomable) {
      dragToZoom(plot, band, {
        times,
        bucket,
        W,
        innerW,
        x,
        showTip,
        hideTip,
        onZoom,
      });
    }
    return plot;
  };
  return { x, y, path, innerW, innerH, chart };
}

// A press that moves less than this is a click, which zooms nothing.
const DRAG_PX = 4;

const BUCKET_MS = { hour: 3600e3, day: 86400e3 };

// dragToZoom lets a drag across plot pick whole buckets, which band shows
// while the pointer is down. Letting go calls onZoom with the span.
function dragToZoom(
  plot,
  band,
  { times, bucket, W, innerW, x, showTip, hideTip, onZoom },
) {
  const n = times.length;
  let start = null;
  let picked = null;
  let shown = "";
  // The chart is drawn at its real width, but a narrow screen squeezes it.
  // It is measured once a press starts, as a drag does not move it.
  let left = 0;
  let scale = 1;

  const at = (e) => {
    const px = (e.clientX - left) * scale;
    return Math.min(PAD.left + innerW, Math.max(PAD.left, px));
  };
  // Escape gives up a drag, so a wrong pick need not be zoomed into.
  const escape = (e) => e.key === "Escape" && reset();
  // clear takes back what a drag shows. A plain click leaves the tip alone.
  const clear = () => {
    picked = null;
    shown = "";
    if (plot.classList.contains("dragging")) {
      plot.classList.remove("dragging");
      hideTip();
    }
  };
  const reset = () => {
    start = null;
    clear();
    document.removeEventListener("keydown", escape);
  };

  plot.addEventListener("pointerdown", (e) => {
    if (e.button !== 0 || !e.isPrimary) return;
    const box = plot.getBoundingClientRect();
    left = box.left;
    scale = W / box.width;
    start = at(e);
    plot.setPointerCapture(e.pointerId);
    document.addEventListener("keydown", escape);
  });
  plot.addEventListener("pointermove", (e) => {
    if (start === null) return;
    const now = at(e);
    if (Math.abs(now - start) < DRAG_PX) return clear();
    const [lo, hi] = pickBuckets(start, now, PAD.left, innerW, n);
    // Most moves stay on the same buckets, which are drawn already.
    if (shown === `${lo}-${hi}`) return;
    shown = `${lo}-${hi}`;
    picked = zoomSpan(times[lo], times[hi], bucket);
    // A bucket's point is in the middle of the band drawn for it.
    const half = innerW / (n - 1) / 2;
    const x1 = Math.max(PAD.left, x(lo) - half);
    const x2 = Math.min(PAD.left + innerW, x(hi) + half);
    band.setAttribute("x", x1.toFixed(1));
    band.setAttribute("width", (x2 - x1).toFixed(1));
    hideTip();
    plot.classList.add("dragging");
    showTip(
      x1,
      x2,
      h("div", { class: "t" }, spanLabel(picked.from, picked.to)),
      h("div", { class: "muted" }, "Let go to zoom in"),
    );
  });
  plot.addEventListener("pointerup", () => {
    const span = picked;
    reset();
    if (span) onZoom(span.from, span.to);
  });
  // Capture is lost after pointerup, and also when the browser cancels the
  // pointer, as it does for a swipe that scrolls the page.
  plot.addEventListener("lostpointercapture", reset);
}

/**
 * pickBuckets is the first and last bucket a drag from a to b covers, both
 * in pixels across a plot that starts at left and is width wide, with n
 * buckets spread evenly across it. Each takes the bucket nearest to it.
 */
export function pickBuckets(a, b, left, width, n) {
  const index = (px) =>
    Math.min(n - 1, Math.max(0, Math.round(((px - left) / width) * (n - 1))));
  return [index(Math.min(a, b)), index(Math.max(a, b))];
}

/**
 * zoomSpan is the span from the start of the first bucket to the end of the
 * last, as RFC 3339 times. The end is left out of the span, as it is in every
 * report's window.
 */
export function zoomSpan(first, last, bucket) {
  const iso = (ms) => new Date(ms).toISOString().replace(".000Z", "Z");
  return {
    from: iso(Date.parse(first)),
    to: iso(Date.parse(last) + BUCKET_MS[bucket]),
  };
}

/**
 * placeTip shows a tip right of what spans from..to, or left of it where it
 * would not fit in width. It is measured once filled, as its width follows
 * the labels.
 */
export function placeTip(tip, from, to, gap, width) {
  tip.style.display = "";
  const tw = tip.offsetWidth;
  let left = to + gap;
  if (left + tw > width) left = Math.max(0, from - gap - tw);
  tip.style.left = `${left.toFixed(1)}px`;
}

// The paint functions hand their options on to frame, which takes what it
// shares across charts.
function paintArea(data, W, H, opts) {
  const { value, describe, title } = opts;
  const counts = data.map(value);
  const f = frame(
    data.map((p) => p.at),
    Math.max(...counts),
    W,
    H,
    {
      ...opts,
      describe: (i) =>
        describe(data[i]).map((line) => h("div", { class: "muted" }, line)),
    },
  );
  const { x, innerW, innerH } = f;
  const line = f.path(counts);
  const base = (PAD.top + innerH).toFixed(1);
  const area =
    `${line} L${x(data.length - 1).toFixed(1)},${base} ` +
    `L${x(0).toFixed(1)},${base} Z`;

  // Failures are short bars along the baseline: they are rare enough to
  // vanish on the requests' scale, and matter more.
  const maxErr = Math.max(1, ...data.map((p) => p.failed));
  const barW = Math.max(1.5, Math.min(9, innerW / data.length - 1.5));
  const errBars = data.map((p, i) => {
    if (!(p.failed > 0)) return null;
    const bh = (p.failed / maxErr) * (innerH * 0.28);
    return svg("rect", {
      class: "err-bar",
      x: (x(i) - barW / 2).toFixed(1),
      y: (PAD.top + innerH - bh).toFixed(1),
      width: barW.toFixed(1),
      height: bh.toFixed(1),
      rx: 1,
    });
  });

  return f.chart(
    title,
    svg("path", { class: "area", d: area }),
    svg("path", { class: "line", d: line }),
    errBars,
  );
}

function paintLines(times, lines, W, H, opts) {
  const { value, title } = opts;
  const f = frame(times, Math.max(...lines.flatMap((l) => l.counts)), W, H, {
    ...opts,
    describe: (i) =>
      lines.map((l) =>
        h(
          "div",
          { class: "chart-tip-row" },
          swatch(l),
          h("span", { class: "muted" }, l.label),
          h("span", { class: "v" }, value(l.counts[i])),
        ),
      ),
  });
  // Reversed so the named lines sit on top of the rest.
  const paths = lines
    .map((l) => {
      const path = svg("path", {
        class: "series" + (l.dashed ? " dashed" : ""),
        d: f.path(l.counts),
      });
      // Through the style object: the panel's CSP refuses a style attribute.
      path.style.stroke = l.color;
      return path;
    })
    .reverse();
  return f.chart(title, paths);
}

// axisMoney labels the axis in francs without the currency, which the card's
// title names. The axis is narrow, so it keeps two digits at most.
export function axisMoney(micros) {
  const v = micros / 1e6;
  if (v === 0) return "0";
  if (v < 10) return String(Number(v.toPrecision(2)));
  return compact(Math.round(v));
}

function bucketLabel(iso, bucket, long) {
  const d = new Date(iso);
  if (bucket === "hour") {
    return long
      ? d.toLocaleString(undefined, {
          month: "short",
          day: "numeric",
          hour: "2-digit",
          minute: "2-digit",
        })
      : clockLabel(d);
  }
  return dayLabel(d);
}

function niceCeil(v) {
  const mag = Math.pow(10, Math.floor(Math.log10(v)));
  for (const m of [1, 1.5, 2, 3, 5, 10]) {
    if (v <= m * mag) return m * mag;
  }
  return 10 * mag;
}

/**
 * barList is a ranked list, such as "top models", where the bar is the row,
 * so the label stays readable at any value.
 */
export function barList(
  rows,
  { label, value, cost = false, colorIndex = 0, color: colorFor } = {},
) {
  if (!rows || rows.length === 0) {
    return empty("Nothing recorded yet");
  }
  const max = Math.max(...rows.map((r) => Math.abs(value(r) || 0)), 1);
  return h(
    "div",
    { class: "bars" },
    rows.map((r, i) => {
      const v = value(r) || 0;
      // Position picks the colour. A list such as an outcome split passes
      // `color`, so a row keeps its colour when rows above it drop out.
      const color = colorFor
        ? colorFor(r)
        : `var(--s${((colorIndex + i) % 6) + 1})`;
      return h(
        "div",
        { class: "bar-row" },
        h(
          "div",
          { class: "bar-track" },
          h("div", {
            class: "bar-fill",
            style: {
              width: Math.max(2, (v / max) * 100) + "%",
              background: color,
            },
          }),
          h("div", { class: "bar-label" }, label(r)),
        ),
        h("div", { class: "nowrap muted" }, cost ? money(v) : compact(v)),
      );
    }),
  );
}
