// Small DOM helpers that keep the views declarative, without a framework.

import { oneLine } from "./status.js";

/** h builds an element. Children may be nodes, strings, arrays, or null. */
export function h(tag, props, ...children) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(props || {})) {
    if (v === null || v === undefined || v === false) continue;
    if (k === "class") el.className = v;
    else if (k === "style" && typeof v === "object") Object.assign(el.style, v);
    else if (k.startsWith("on"))
      el.addEventListener(k.slice(2).toLowerCase(), v);
    else if (k === "dataset") Object.assign(el.dataset, v);
    else if (v === true) el.setAttribute(k, "");
    else el.setAttribute(k, v);
  }
  append(el, children);
  return el;
}

function append(el, children) {
  for (const c of children.flat(4)) {
    if (c === null || c === undefined || c === false) continue;
    el.append(c instanceof Node ? c : document.createTextNode(String(c)));
  }
}

/** svg builds an SVG element, which needs its own namespace. */
export function svg(tag, props, ...children) {
  const el = document.createElementNS("http://www.w3.org/2000/svg", tag);
  for (const [k, v] of Object.entries(props || {})) {
    if (v === null || v === undefined || v === false) continue;
    if (k.startsWith("on")) el.addEventListener(k.slice(2).toLowerCase(), v);
    else el.setAttribute(k, v);
  }
  append(el, children);
  return el;
}

export function replace(el, ...children) {
  el.replaceChildren();
  append(el, children);
  return el;
}

const numberFmt = new Intl.NumberFormat();

export function num(n) {
  return numberFmt.format(Math.round(n || 0));
}

/** compact renders large counts short: 1.2M, not 1,203,344. */
export function compact(n) {
  n = n || 0;
  const abs = Math.abs(n);
  if (abs >= 1e9) return (n / 1e9).toFixed(abs >= 1e10 ? 0 : 1) + "B";
  if (abs >= 1e6) return (n / 1e6).toFixed(abs >= 1e7 ? 0 : 1) + "M";
  if (abs >= 1e4) return (n / 1e3).toFixed(0) + "k";
  if (abs >= 1e3) return (n / 1e3).toFixed(1) + "k";
  return numberFmt.format(n);
}

/** money renders integer micro-units of CHF, with the currency first: CHF 3.00. */
export function money(micros) {
  return `CHF ${amount(micros)}`;
}

/** amount renders integer micro-units without the currency. Small amounts
 *  keep their digits, as in policy.FormatAmount. */
export function amount(micros) {
  const v = (micros || 0) / 1e6;
  let s;
  if (v === 0) s = "0.00";
  else if (Math.abs(v) >= 1) s = v.toFixed(2);
  else s = String(Number(v.toPrecision(2)));
  if (!s.includes(".")) s += ".00";
  else if (s.split(".")[1].length < 2) s += "0";
  return s;
}

/** listPrice renders a price per million tokens exactly: it is what gets
 *  billed, so 0.125 must not read as 0.13. */
export function listPrice(micros) {
  let s = ((micros || 0) / 1e6).toFixed(6).replace(/0+$/, "");
  const decimals = s.length - s.indexOf(".") - 1;
  if (decimals < 2) s += "0".repeat(2 - decimals);
  return s;
}

export function ms(v) {
  if (!v) return "-";
  return v >= 1000
    ? (v / 1000).toFixed(v >= 10000 ? 0 : 1) + " s"
    : Math.round(v) + " ms";
}

/** bytes is a size for a person: 812 B, 4.2 kB, 3.1 MB. */
export function bytes(n) {
  if (n < 1000) return `${num(n)} B`;
  if (n < 1e6) return `${(n / 1e3).toFixed(1)} kB`;
  return `${(n / 1e6).toFixed(1)} MB`;
}

/** plural picks word for one and many for the rest. */
export function plural(n, word, many = word + "s") {
  return n === 1 ? word : many;
}

/** lowerFirst puts a label mid-sentence: "Cost (CHF)" reads "cost (CHF)", "API key" stays. */
function lowerFirst(s) {
  return /^\p{Lu}\p{Ll}/u.test(s) ? s[0].toLowerCase() + s.slice(1) : s;
}

/** personName is someone's name, or their address when they have none. */
export function personName(u) {
  return u.name || u.email;
}

/** initials of a name or an address, for the avatar. */
export function initials(name, email) {
  const words = (name || "").trim().split(/\s+/).filter(Boolean);
  if (words.length >= 2)
    return (words[0][0] + words[words.length - 1][0]).toUpperCase();
  if (words.length === 1) return words[0].slice(0, 2).toUpperCase();
  return (email || "?").slice(0, 2).toUpperCase();
}

export function capitalise(word) {
  return word ? word[0].toUpperCase() + word.slice(1) : "";
}

/** duration is how long a task ran, in minutes and hours rather than
 *  seconds. */
export function duration(msValue) {
  const secs = Math.round((msValue || 0) / 1000);
  if (secs < 60) return secs + " s";
  const mins = Math.floor(secs / 60);
  if (mins < 60)
    return mins + " min" + (secs % 60 ? " " + (secs % 60) + " s" : "");
  const hours = Math.floor(mins / 60);
  return hours + " h" + (mins % 60 ? " " + (mins % 60) + " min" : "");
}

/** tokens writes a request's tokens in and out. */
export function tokens(inTokens, outTokens) {
  if (!inTokens && !outTokens) return "-";
  return `${compact(inTokens)} in · ${compact(outTokens)} out`;
}

export function dateTime(iso) {
  if (!iso) return "-";
  const d = new Date(iso);
  return d.toLocaleString(undefined, {
    year: "numeric",
    month: "short",
    day: "numeric",
    hour: "2-digit",
    minute: "2-digit",
  });
}

export function date(iso) {
  if (!iso) return "-";
  return new Date(iso).toLocaleDateString(undefined, {
    year: "numeric",
    month: "short",
    day: "numeric",
  });
}

/** releaseDay formats a YYYY-MM-DD day. It is read as UTC, so it shows the
 *  same day in every time zone. */
export function releaseDay(day) {
  if (!day) return "-";
  return new Date(day + "T00:00:00Z").toLocaleDateString(undefined, {
    year: "numeric",
    month: "short",
    day: "numeric",
    timeZone: "UTC",
  });
}

export function locationName(loc) {
  const names = {
    ch: "Switzerland",
    eu: "EU",
    usa: "USA",
    cn: "China",
    onprem: "On-prem",
  };
  if (!loc) return "-";
  return names[loc] || loc.toUpperCase();
}

/** ago is a relative time, such as "5m ago", or "in 3d" for one still to
 *  come, such as an expiry. */
export function ago(iso, now = Date.now()) {
  if (!iso) return "-";
  const secs = (now - new Date(iso).getTime()) / 1000;
  const n = Math.abs(secs);
  if (n < 45) return "just now";
  const steps = [
    [60, "s", 1],
    [3600, "m", 60],
    [86400, "h", 3600],
    [2592000, "d", 86400],
    [31536000, "mo", 2592000],
    [Infinity, "y", 31536000],
  ];
  const [, unit, div] = steps.find(([limit]) => n < limit);
  const text = Math.round(n / div) + unit;
  return secs < 0 ? "in " + text : text + " ago";
}

/** blank focuses a required input left empty, so a form's submit can stop
 *  there with `if (blank(name)) return false`. */
export function blank(input) {
  if (input.value.trim()) return false;
  input.focus();
  return true;
}

/** when is how every screen shows a moment: relative, with the full date and
 *  time on hover. note adds to the hover what the moment is, and none is the
 *  words for no moment, such as "Never", in place of a dash. */
export function when(iso, { cls = "muted nowrap", note, none } = {}) {
  if (!iso) return none ? h("span", { class: "faint nowrap" }, none) : dash();
  return h(
    "span",
    { class: cls, title: dateTime(iso) + (note ? " - " + note : "") },
    ago(iso),
  );
}

/** brandMark uses the favicon file, so the two cannot drift apart. */
export function brandMark(size) {
  return h("img", {
    class: "brand-mark",
    src: "/assets/favicon.svg",
    alt: "",
    width: size,
    height: size,
  });
}

/** signinPage fills root with the branded card of the sign-in, sign-up and
 *  passkey set-up screens, and returns the card. */
export function signinPage(root, ...children) {
  const card = h(
    "div",
    { class: "signin-card" },
    h("div", { class: "signin-brand" }, brandMark(28), "Keera Gateway"),
    children,
  );
  root.classList.remove("boot");
  replace(root, h("div", { class: "signin" }, card));
  return card;
}

export function icon(path) {
  return svg(
    "svg",
    {
      viewBox: "0 0 24 24",
      fill: "none",
      stroke: "currentColor",
      "stroke-width": "1.8",
      "stroke-linecap": "round",
      "stroke-linejoin": "round",
      "aria-hidden": "true",
    },
    svg("path", { d: path }),
  );
}

/** docsURL is where the user docs start: managing Keera for an operator or
 *  administrator, using it for a member. */
export function docsURL(ctx) {
  return isAdmin(ctx)
    ? "https://docs.keera.ch/manage"
    : "https://docs.keera.ch/use";
}

/** cliURL says how to install the keera command. The docs pick the archive
 *  for each platform and check it, so the panel need not follow releases. */
export const cliURL = "https://docs.keera.ch/use/sign-in/#in-the-terminal";

/** cliLink points to where the keera command is installed from, for text
 *  that tells the reader to run it. */
export function cliLink() {
  return h(
    "a",
    { href: cliURL, target: "_blank", rel: "noopener" },
    "Get the Keera CLI",
  );
}

export const icons = {
  dashboard: "M3 13h5v8H3zM10 3h5v18h-5zM17 9h4v12h-4z",
  // A rocket, while the first-run checklist stands in for the dashboard.
  start:
    "M4.5 16.5c-1.5 1.26-2 5-2 5s3.74-.5 5-2c.71-.84.7-2.13-.09-2.91a2.18 2.18 0 0 0-2.91-.09z" +
    "M12 15l-3-3a22 22 0 0 1 2-3.95A12.88 12.88 0 0 1 22 2c0 2.72-.78 7.5-6 11a22.35 22.35 0 0 1-4 2z" +
    "M9 12H4s.55-3.03 2-4c1.62-1.08 5 0 5 0M12 15v5s3.03-.55 4-2c1.08-1.62 0-5 0-5",
  // A folder, not people: a project holds keys and their guardrails.
  projects:
    "M22 19a2 2 0 0 1-2 2H4a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h5l2 3h9a2 2 0 0 1 2 2z",
  // A house key: a round head with a hole, and a blade with teeth.
  keys:
    "M10.7 10.47L16.95 4.22h2.83v2.83l-1.06 1.06.35 1.77-1.77-.35.71 2.12" +
    "-2.12-.71.71 2.12-2.13-.71-.94.95A6 6 0 1 1 10.7 10.47zM7.4 16.6h.01",
  // A cog with a keyhole, the key to the settings. Not the house key, so it
  // is not mistaken for API keys in the sidebar. The keyhole is an open ring
  // and a stem: filled or smaller, it blurs at sidebar size.
  controlKeys:
    "M12.22 2h-.44a2 2 0 0 0-2 2v.18a2 2 0 0 1-1 1.73l-.43.25a2 2 0 0 1-2 0" +
    "l-.15-.08a2 2 0 0 0-2.73.73l-.22.38a2 2 0 0 0 .73 2.73l.15.1a2 2 0 0 1 1 1.72" +
    "v.51a2 2 0 0 1-1 1.74l-.15.09a2 2 0 0 0-.73 2.73l.22.38a2 2 0 0 0 2.73.73" +
    "l.15-.08a2 2 0 0 1 2 0l.43.25a2 2 0 0 1 1 1.73V20a2 2 0 0 0 2 2h.44" +
    "a2 2 0 0 0 2-2v-.18a2 2 0 0 1 1-1.73l.43-.25a2 2 0 0 1 2 0l.15.08" +
    "a2 2 0 0 0 2.73-.73l.22-.39a2 2 0 0 0-.73-2.73l-.15-.08a2 2 0 0 1-1-1.74" +
    "v-.5a2 2 0 0 1 1-1.74l.15-.09a2 2 0 0 0 .73-2.73l-.22-.38" +
    "a2 2 0 0 0-2.73-.73l-.15.08a2 2 0 0 1-2 0l-.43-.25a2 2 0 0 1-1-1.73V4" +
    "a2 2 0 0 0-2-2z" +
    "M12 13a2 2 0 1 0 0-4 2 2 0 0 0 0 4zM12 13v2.5",
  models: "M12 2l9 5v10l-9 5-9-5V7zM3.3 7L12 12l8.7-5M12 12v10",
  // Where a model runs: a rack for a self-hosted URL, a cloud for a hosted
  // provider with no logo.
  selfHosted:
    "M3 4.5h18v6H3zM3 13.5h18v6H3zM6.5 7.5h.01M6.5 16.5h.01M10 7.5h7M10 16.5h7",
  cloud: "M18 10h-1.3A6 6 0 1 0 9 19h9a4.5 4.5 0 0 0 0-9z",
  server: "M3 4h18v6H3zM3 14h18v6H3zM7 7h.01M7 17h.01",
  usage: "M3 3v18h18M7 15l4-5 3 3 5-7",
  billing: "M6 2h12v20l-3-2-3 2-3-2-3 2zM9 7h6M9 11h6M9 15h4",
  audit:
    "M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8zM14 2v6h6M9 13h6M9 17h4",
  orgs: "M3 21h18M5 21V7l7-4 7 4v14M9 9h.01M9 13h.01M9 17h.01M15 9h.01M15 13h.01M15 17h.01",
  docs: "M2 3h6a4 4 0 0 1 4 4v14a3 3 0 0 0-3-3H2zM22 3h-6a4 4 0 0 0-4 4v14a3 3 0 0 1 3-3h7z",
  signout: "M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4M16 17l5-5-5-5M21 12H9",
  plus: "M12 5v14M5 12h14",
  passkey:
    "M2.6 17.4A2 2 0 0 0 2 18.8V21a1 1 0 0 0 1 1h3a1 1 0 0 0 1-1v-1a1 1 0 0 1 1-1h1a1 1 0 0 0 1-1v-1a1 1 0 0 1 1-1h.2a2 2 0 0 0 1.4-.6l.8-.8a6.5 6.5 0 1 0-4-4zM16.5 7.5h.01",
  copy: "M20 9h-9a2 2 0 0 0-2 2v9a2 2 0 0 0 2 2h9a2 2 0 0 0 2-2v-9a2 2 0 0 0-2-2zM5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1",
  close: "M18 6L6 18M6 6l12 12",
  menu: "M3 6h18M3 12h18M3 18h18",
  rows: "M8 6h13M8 12h13M8 18h13M3 6h.01M3 12h.01M3 18h.01",
  tiles: "M3 3h7v7H3zM14 3h7v7h-7zM3 14h7v7H3zM14 14h7v7h-7z",
  more: "M5 12h.01M12 12h.01M19 12h.01",
  theme: "M12 3a9 9 0 1 0 9 9 7 7 0 0 1-9-9z",
  check: "M20 6L9 17l-5-5",
  search: "M11 19a8 8 0 1 0 0-16 8 8 0 0 0 0 16zM21 21l-4.3-4.3",
  playground:
    "M21 11.5a8.38 8.38 0 0 1-.9 3.8 8.5 8.5 0 0 1-7.6 4.7 8.38 8.38 0 0 1-3.8-.9L3 21l1.9-5.7a8.38 8.38 0 0 1-.9-3.8 8.5 8.5 0 0 1 4.7-7.6 8.38 8.38 0 0 1 3.8-.9h.5a8.48 8.48 0 0 1 8 8z",
  // Keera Chat: two bubbles, a conversation, apart from the playground's one.
  chat: "M14 9a2 2 0 0 1-2 2H6l-4 4V4a2 2 0 0 1 2-2h8a2 2 0 0 1 2 2zM18 9h2a2 2 0 0 1 2 2v11l-4-4h-6a2 2 0 0 1-2-2v-1",
  // Keera Agents: the robot it and Keera Chat give an agent by default.
  agents:
    "M12 2v3M8 5h8a3 3 0 0 1 3 3v7a3 3 0 0 1-3 3H8a3 3 0 0 1-3-3V8a3 3 0 0 1 3-3zM9.5 10.5h.01M14.5 10.5h.01M9.5 14.5h5M2 10v4M22 10v4M9 18v3M15 18v3",
  send: "M22 2L11 13M22 2l-7 20-4-9-9-4z",
  stop: "M7 7h10v10H7z",
  trash:
    "M3 6h18M8 6V4a1 1 0 0 1 1-1h6a1 1 0 0 1 1 1v2m3 0v14a2 2 0 0 1-2 2H7a2 2 0 0 1-2-2V6",
  // For every edit button. The 'rewrite' mark below is the filter mode.
  pencil: "M12 20h9M16.5 3.5a2.1 2.1 0 0 1 3 3L7 19l-4 1 1-4z",
  sliders:
    "M4 21v-7M4 10V3M12 21v-9M12 8V3M20 21v-5M20 12V3M1 14h6M9 8h6M17 16h6",
  // Guardrails, the same shield Keera Chat shows.
  shield: "M12 22s8-4 8-10V5l-8-3-8 3v7c0 6 8 10 8 10zM9 12l2 2 4-4",
  // A terminal window, with the prompt clear of its frame.
  connect:
    "M4 4h16a2 2 0 0 1 2 2v12a2 2 0 0 1-2 2H4a2 2 0 0 1-2-2V6a2 2 0 0 1 2-2z" +
    "M6.5 9l3 3-3 3M12.5 15h5",
  terminal: "M4 17l6-6-6-6M12 19h8",
  download: "M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4M7 10l5 5 5-5M12 15V3",
  // A plain funnel: with a shield added it blurred at sidebar size.
  filters: "M22 3H2l8 9.46V19l4 2v-8.54z",
  // The three filter modes. Rewriting: a pencil over lines of text.
  rewrite:
    "M4 7h8M4 12h5M4 17h10" +
    "M19.6 4.4a1.5 1.5 0 0 1 0 2.1l-5.8 5.8-2.8.7.7-2.8 5.8-5.8a1.5 1.5 0 0 1 2.1 0z",
  // Scales: a gate weighs the request and changes nothing.
  gate:
    "M12 4v17M7.5 21h9M12 7L5 9m7-2l7 2" +
    "M5 9l-2.5 5.5a2.7 2.7 0 0 0 5 0zM19 9l-2.5 5.5a2.7 2.7 0 0 0 5 0z",
  // Brackets, for a rule. Unlike the two marks above, no model is involved.
  pattern: "M8 5H5v14h3M16 5h3v14h-3M10 9.5h4M10 14.5h4",
  // A scan frame: a service looks through the text.
  endpoint:
    "M3 8V5a2 2 0 0 1 2-2h3M16 3h3a2 2 0 0 1 2 2v3M21 16v3a2 2 0 0 1-2 2h-3" +
    "M8 21H5a2 2 0 0 1-2-2v-3M7 12h10",
  // One request in, one of several models out: a router, and its route steps.
  route:
    "M3 12h4c3.5 0 4.5-7 9-7h5M3 12h4c3.5 0 4.5 7 9 7h5M18 2l3 3-3 3M18 16l3 3-3 3",
  // A plug: the socket an agent's tools come through.
  mcp: "M9 2v5M15 2v5M4 7h16v4a6 6 0 0 1-6 6h-4a6 6 0 0 1-6-6zM12 17v5",
  // The route modes. Instruction: a model reading text, with a spark.
  instruction:
    "M4 6h11M4 11h7M4 16h5" +
    "M17.5 12l1.1 2.4 2.4 1.1-2.4 1.1-1.1 2.4-1.1-2.4-2.4-1.1 2.4-1.1z",
  // Two chevrons: the second takes the request when the first fails.
  fallback: "M5 7l7 6 7-6M5 13l7 6 7-6",
  // A stopwatch: this mode ranks by measured time.
  latency:
    "M9 2h6M12 2v3.5M20 14a8 8 0 1 1-16 0 8 8 0 0 1 16 0M12 10.5V14l2.5 1.5",
  // Columns of different heights: the request goes to the shortest.
  leastBusy: "M3 20h18M7 20v-7M12 20v-12M17 20v-4",
  // A ruler: this mode measures the request and reads nothing in it.
  size: "M2 9h20v6H2zM7 9v2.5M12 9v3.5M17 9v2.5",
  // A tag: the client labels its request, and the label says where it goes.
  header:
    "M20.6 13.4l-7.2 7.2a2 2 0 0 1-2.8 0L3 13V3h10l7.6 7.6a2 2 0 0 1 0 2.8z" +
    "M8 8h.01",
  // A fork: one stream becomes a wide one and a thin one.
  weighted:
    "M3 12h6M9 12c4 0 5-6 12-6M9 12c4 0 5 6 12 6M18 3l3 3-3 3M18 15l3 3-3 3",
  // Two sheets, one behind the other: a copy goes on beside the request.
  mirror: "M8 8h12v12H8zM4 16V4h12",
  collapse: "M11 17l-5-5 5-5M18 17l-5-5 5-5",
  expand: "M13 17l5-5-5-5M6 17l5-5-5-5",
  back: "M19 12H5M12 19l-7-7 7-7",
  up: "M12 19V5M5 12l7-7 7 7",
  down: "M12 5v14M19 12l-7 7-7-7",
  access:
    "M20 21v-2a4 4 0 0 0-4-4H8a4 4 0 0 0-4 4v2M12 3a4 4 0 1 1 0 8 4 4 0 0 1 0-8z",
  // Two people, apart from the one of My access.
  people:
    "M16 21v-2a4 4 0 0 0-4-4H6a4 4 0 0 0-4 4v2M13 7a4 4 0 1 1-8 0 4 4 0 0 1 8 0" +
    "M22 21v-2a4 4 0 0 0-3-3.87M16 3.13a4 4 0 0 1 0 7.75",
  // A request and its response. Not rows, which are the table toggle, and
  // not a warning triangle: most requests on this screen worked.
  requests: "M8 3L4 7l4 4M4 7h16M16 21l4-4-4-4M20 17H4",
  // A calendar with a span: a task is the calls an agent made in one stretch.
  sessions:
    "M8 2v4M16 2v4M5 4h14a2 2 0 0 1 2 2v14a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V6a2 2 0 0 1 2-2z" +
    "M3 10h18M7 16h10M9.5 13.5L7 16l2.5 2.5M14.5 13.5L17 16l-2.5 2.5",
  // Traffic from the left passes through one point to the right.
  map:
    "M3 6a2 2 0 1 0 4 0a2 2 0 1 0-4 0M3 18a2 2 0 1 0 4 0a2 2 0 1 0-4 0" +
    "M10 12a2 2 0 1 0 4 0a2 2 0 1 0-4 0" +
    "M17 6a2 2 0 1 0 4 0a2 2 0 1 0-4 0M17 18a2 2 0 1 0 4 0a2 2 0 1 0-4 0" +
    "M6.6 7.3l3.8 3.4M6.6 16.7l3.8-3.4M17.4 7.3l-3.8 3.4M17.4 16.7l-3.8-3.4",
};

// Google is both a provider of models and of sign-in.
const googleMark = {
  viewBox: "0 0 24 24",
  path: "M6 12a6 6 0 0 0 11.659 2H12v-4h9.805v4H21.8c-.927 4.564-4.962 8-9.8 8c-5.523 0-10-4.477-10-10S6.477 2 12 2a9.99 9.99 0 0 1 8.282 4.393l-3.278 2.295A6 6 0 0 0 6 12",
};

/** providerMarks are the hosted providers' logos as path data, drawn in
 *  currentColor to follow the theme. `wide` draws a mark about twice as wide
 *  as tall smaller. `layers` replaces `path` for a mark with several shades:
 *  paths that do not overlap, each at its own opacity.
 *
 *  Keyed by the provider names in internal/catalog/providers.go. The source
 *  artwork is in internal/webui/marks/, outside assets/ so the binary does not
 *  serve it. Name a new mark in marks/NOTICE too. */
const providerMarks = {
  anthropic: {
    viewBox: "0 0 35 24",
    path: "M 24.547 0 L 19.338 0 L 28.837997 24 L 34.047 24 Z M 9.499 0 L 0 24 L 5.311 24 L 7.254 18.96 L 17.191 18.96 L 19.134 24 L 24.445 24 L 14.946001 0 Z M 8.972 14.503 L 12.222001 6.069 L 15.473999 14.503 Z",
  },
  cscs: {
    viewBox: "0 0 76.502 52.377",
    // Five overlapping colours, each with the overlaps cut out so the
    // opacities do not show through.
    layers: [
      {
        opacity: 0.3,
        path: "M34.364 0 26.182 0 15.953 10.228 24.136 10.228ZM18.411 15.959 10.228 15.959 0.004 26.184 8.182 26.188ZM29.864 36.415 26.182 36.415 23.932 34.165 15.953 42.143 24.136 42.143Z",
      },
      {
        opacity: 0.55,
        path: "M15.953 10.228 23.932 18.209 26.182 15.959 29.865 15.959 24.136 10.228ZM10.228 36.415 18.411 36.415 8.182 26.188 0 26.184ZM26.182 52.375 34.364 52.375 24.136 42.143 15.953 42.143Z",
      },
      {
        opacity: 0.6,
        path: "M50.321 0 42.135 0 31.911 10.228 40.093 10.228ZM26.182 15.959 15.957 26.184 24.136 26.188 34.364 15.959ZM58.095 15.959 47.87 26.184 56.048 26.188 66.276 15.959ZM42.14 31.915 31.911 42.143 40.093 42.143 50.321 31.915Z",
      },
      {
        opacity: 0.8,
        path: "M42.14 20.46 50.321 20.46 40.093 10.228 31.911 10.228ZM26.182 36.415 34.364 36.415 24.136 26.188 15.953 26.184ZM58.095 36.415 66.276 36.415 56.048 26.188 47.866 26.184ZM31.911 42.143 42.14 52.375 50.321 52.375 40.093 42.143Z",
      },
      {
        opacity: 1,
        path: "M50.319 0.004 40.095 10.23 50.322 20.461 60.549 10.231ZM24.136 26.188 34.362 36.413 44.588 26.184 34.363 15.96ZM56.048 26.188 66.275 36.415 76.502 26.188 66.275 15.961ZM40.095 42.145 50.321 52.375 50.318 52.375 50.32 52.377 60.547 42.147 50.317 31.92Z",
      },
    ],
  },
  google: googleMark,
  deepseek: {
    // The whale without the wordmark.
    viewBox: "0 0 56.24 41.36",
    path: "M55.6128,3.4712c-.5953-.2917-.8517.2642-1.1998.5466-.1191.0911-.2198.2095-.3206.3188-.8701.9292-1.8867,1.5398-3.2148,1.4668-1.9417-.1094-3.5995.5012-5.065,1.9863-.3114-1.8313-1.3463-2.9248-2.9217-3.6262-.8242-.3645-1.6577-.729-2.2348-1.5217-.403-.5647-.5129-1.1934-.7144-1.813-.1283-.3735-.2565-.7563-.687-.8201-.4671-.0728-.6503.3188-.8335.647-.7327,1.3394-1.0166,2.8154-.9892,4.3096.0641,3.3621,1.4838,6.0406,4.3047,7.9449.3206.2187.403.4372.3023.7563-.1924.656-.4214,1.2937-.6228,1.9497-.1283.4192-.3207.5103-.7694.3279-1.5479-.6467-2.8852-1.6035-4.0667-2.7605-2.0058-1.9407-3.8193-4.0818-6.0815-5.7583-.5312-.3918-1.0625-.7561-1.6121-1.1025-2.3081-2.2412.3023-4.0818.9068-4.3003.6319-.2278.2198-1.0115-1.8227-1.0022-2.0425.009-3.9109.6924-6.2922,1.6035-.348.1367-.7145.2368-1.09.3188-2.1615-.4099-4.4055-.5012-6.7502-.2368-4.4147.4919-7.9408,2.5784-10.5328,6.1409C.1914,13.1289-.5413,17.9941.3563,23.0691c.9434,5.3481,3.6727,9.7761,7.8676,13.2385,4.3506,3.5896,9.3606,5.3481,15.0758,5.011,3.4713-.2004,7.3364-.665,11.6961-4.355,1.099.5467,2.2531.7652,4.1674.9292,1.4746.1367,2.8943-.0728,3.9933-.3005,1.7219-.3645,1.6029-1.959.9801-2.2505-5.0466-2.3506-3.9385-1.394-4.9459-2.1685,2.5645-3.0339,6.4297-6.1865,7.9409-16.4001.119-.8108.0183-1.3211,0-1.9771-.0092-.4008.0824-.5556.5404-.6013,1.2639-.1458,2.4912-.4919,3.6178-1.1115,3.2698-1.7857,4.5886-4.7195,4.9-8.2364.0459-.5376-.0091-1.0935-.577-1.3757ZM27.119,35.123c-4.8909-3.8447-7.263-5.1113-8.2431-5.0566-.9159.0547-.751,1.1025-.5496,1.7859.2107.6741.4855,1.1389.8701,1.731.2656.3918.4489.9748-.2655,1.4123-1.5754.9749-4.314-.3281-4.4423-.3918-3.1872-1.877-5.8525-4.3553-7.7302-7.7444-1.8135-3.262-2.8667-6.7605-3.0408-10.4961-.0458-.9019.2198-1.221,1.1174-1.3848,1.1815-.2187,2.3997-.2644,3.5812-.0913,4.9918.729,9.2415,2.9612,12.8043,6.4963,2.0333,2.0135,3.572,4.419,5.1566,6.7696,1.6852,2.4963,3.4987,4.8745,5.8068,6.8242.8151.6833,1.4654,1.2026,2.0882,1.5854-1.8775.2095-5.01.2552-7.1532-1.4397ZM29.4637,20.0442c0-.4009.3206-.7197.7237-.7197.0916,0,.174.018.2473.0453.1008.0366.1924.0913.2656.1731.1283.1277.2015.3098.2015.5012,0,.4009-.3205.7197-.7234.7197s-.7145-.3188-.7145-.7197ZM36.7452,23.7798c-.4671.1914-.9342.3552-1.383.3735-.6961.0364-1.4563-.2461-1.8684-.5923-.6411-.5376-1.0991-.8381-1.2914-1.7766-.0825-.4009-.0367-1.0205.0367-1.3757.1648-.7654-.0184-1.2573-.5587-1.7039-.4397-.3645-.9984-.4646-1.6121-.4646-.229,0-.4395-.1003-.5953-.1823-.2565-.1275-.467-.4464-.2656-.8382.0641-.1274.3756-.4373.4489-.4919.8335-.4739,1.7952-.3189,2.6836.0364.8244.3371,1.4472.9567,2.3447,1.8313.9159,1.0568,1.0807,1.3486,1.6028,2.1411.4123.6196.7878,1.2573,1.0442,1.9863.1557.4556-.0458.8291-.5862,1.0569Z",
  },
  mistral: {
    viewBox: "0 0 7 5",
    // The pixel M, one shade per row, lightest on top as in its colours.
    layers: [
      { opacity: 0.4, path: "M1 0h1v1H1zM5 0h1v1H5z" },
      { opacity: 0.55, path: "M1 1h2v1H1zM4 1h2v1H4z" },
      { opacity: 0.7, path: "M1 2h5v1H1z" },
      { opacity: 0.85, path: "M1 3h1v1H1zM3 3h1v1H3zM5 3h1v1H5z" },
      { opacity: 1, path: "M0 4h3v1H0zM4 4h3v1H4z" },
    ],
  },
  hetzner: {
    viewBox: "0 0 24 24",
    // The tile with the H cut out.
    path: "M0 0v24h24V0H0zm4.602 4.025h2.244c.509 0 .716.215.716.717v5.64h8.883v-5.64c0-.509.215-.717.717-.717h2.229c.5 0 .71.23.724.717v14.516c0 .509-.215.717-.717.717h-2.23c-.51 0-.717-.215-.717-.717v-5.735H7.562v5.735c0 .516-.215.717-.716.717H4.602c-.51 0-.717-.208-.717-.717V4.742c0-.509.207-.717.717-.717z",
  },
  peakprivacy: {
    // With a margin: a solid square filling the box looks larger than the
    // other marks.
    viewBox: "-3.5 -3.5 34.88 34.99",
    // The icon without the wordmark: the square lighter, the corner darker,
    // as in its colours.
    layers: [
      {
        opacity: 0.7,
        path: "M17.49 10.5H5.25V22.74H17.49V10.5H22.74V27.99H0L0 5.25H17.49V10.5Z",
      },
      { opacity: 1, path: "M27.88 5.25H22.63V0H27.88V5.25Z" },
    ],
  },
  infomaniak: {
    viewBox: "0 0 24 24",
    // A filled tile with the letter cut out: how the logo looks in one colour.
    path: "M2.4 0A2.395 2.395 0 0 0 0 2.4v19.2C0 22.9296 1.0704 24 2.4 24h19.2c1.3296 0 2.4 -1.0704 2.4 -2.4V2.4C24 1.0704 22.9296 0 21.6 0H10.112v11.7119l3.648 -4.128h6l-4.58 4.3506 4.868 8.1296h-5.52l-2.5938 -5.0211L10.112 16.8v3.264H5.12V0Z",
  },
  openai: {
    viewBox: "0 0 512 512",
    path: "M474.123 209.81c11.525-34.577 7.569-72.423-10.838-103.904-27.696-48.168-83.433-72.94-137.794-61.414a127.14 127.14 0 00-95.475-42.49c-55.564 0-104.936 35.781-122.139 88.593-35.781 7.397-66.574 29.76-84.637 61.414-27.868 48.167-21.503 108.72 15.826 150.007-11.525 34.578-7.569 72.424 10.838 103.733 27.696 48.34 83.433 73.111 137.966 61.585 24.084 27.18 58.833 42.835 95.303 42.663 55.564 0 104.936-35.782 122.139-88.594 35.782-7.397 66.574-29.76 84.465-61.413 28.04-48.168 21.676-108.722-15.654-150.008v-.172zm-39.567-87.218c11.01 19.267 15.139 41.803 11.354 63.65-.688-.516-2.064-1.204-2.924-1.72l-101.152-58.49a16.965 16.965 0 00-16.687 0L206.621 194.5v-50.232l97.883-56.597c45.587-26.32 103.732-10.666 130.052 34.921zm-227.935 104.42l49.888-28.9 49.887 28.9v57.63l-49.887 28.9-49.888-28.9v-57.63zm23.223-191.81c22.364 0 43.867 7.742 61.07 22.02-.688.344-2.064 1.204-3.097 1.72L186.666 117.26c-5.161 2.925-8.258 8.43-8.258 14.45v136.934l-43.523-25.116V130.333c0-52.64 42.491-95.13 95.131-95.302l-.172.172zM52.14 168.697c11.182-19.268 28.557-34.062 49.544-41.803V247.14c0 6.02 3.097 11.354 8.258 14.45l118.354 68.295-43.695 25.288-97.711-56.425c-45.415-26.32-61.07-84.465-34.75-130.052zm26.665 220.71c-11.182-19.095-15.139-41.802-11.354-63.65.688.516 2.064 1.204 2.924 1.72l101.152 58.49a16.965 16.965 0 0016.687 0l118.354-68.467v50.232l-97.883 56.425c-45.587 26.148-103.732 10.665-130.052-34.75h.172zm204.54 87.39c-22.192 0-43.867-7.741-60.898-22.02a62.439 62.439 0 003.097-1.72l101.152-58.317c5.16-2.924 8.429-8.43 8.257-14.45V243.527l43.523 25.116v113.022c0 52.64-42.663 95.303-95.131 95.303v-.172zM461.22 343.303c-11.182 19.267-28.729 34.061-49.544 41.63V264.687c0-6.021-3.097-11.526-8.257-14.45L284.893 181.77l43.523-25.116 97.883 56.424c45.587 26.32 61.07 84.466 34.75 130.053l.172.172z",
  },
  phoeniqs: {
    viewBox: "0 0 222.37407 106.13",
    // The source artwork cuts its holes by the even-odd rule.
    fillRule: "evenodd",
    wide: true,
    path: "m 111.005,0.125 c 0.35,0 0.69,0 1.04,0 6.89,7.14 13.77,14.29 20.66,21.44 -2.71,2.55 -5.43,5.11 -8.14,7.66 -4.33,-4.32 -8.67,-8.64 -13,-12.97 -3.72,2.4 -10.64,12.24 -14,12.95 -2.49,-2.55 -4.98,-5.09 -7.46,-7.64 6.96,-7.15 13.93,-14.3 20.9,-21.44 z m 5.69,105.88 c -3.53,0 -7.06,0 -10.58,0 -0.49,-1.11 -3.22,-1.46 -4.43,-2.09 -2.41,-1.26 -4.79,-3.34 -6.5,-5.45 -5.56,-6.83 -5.86,-17.17 -0.92,-24.37 2.44,-3.54 6.46,-5.94 8.74,-9.53 -12.48,-12.5 -24.96,-24.99 -37.44,-37.49 -16.16,16.27 -32.32,32.55 -48.49,48.82 2.04,4.3 13.52,1.64 16.84,0.21 4.14,-1.79 7.26,-5.84 10.37,-9 5.72,-5.82 11.52,-11.57 17.27,-17.37 1.87,-1.89 3.69,-4.45 6.01,-5.77 2.66,2.53 5.32,5.07 7.97,7.6 -2.88,5.18 -9.15,9.61 -13.3,13.83 -13.05,13.28 -23.53,27.89 -44.65,23.57 -4.62,-0.94 -9.2,-3.79 -12.68,-6.91 -1.38,-1.25 -3.15,-4.65 -4.78,-5.03 0,-0.53 0,-1.06 0,-1.59 21.81,-21.53 43.63,-43.07 65.44,-64.6 15.33,15.08 30.67,30.16 46,45.24 15.33,-15.08 30.67,-30.16 46,-45.24 21.55,21.58 43.1,43.15 64.65,64.73 0.41,2.47 -3.03,5.23 -4.73,6.75 -5.69,5.11 -14.44,8.62 -22.25,7.41 -16.29,-2.52 -24.58,-13.99 -35.5,-25.15 -4.1,-4.19 -9.31,-8.17 -12.62,-13.01 2.81,-2.52 5.63,-5.04 8.45,-7.56 7.33,6.85 14.23,14.27 21.31,21.42 3.61,3.66 7.24,8.54 11.99,10.7 3.39,1.55 15.29,4.04 17.1,-0.56 -16.13,-16.16 -32.27,-32.32 -48.4,-48.48 -12.56,12.43 -25.11,24.87 -37.67,37.31 1.34,3.46 5.79,6 8.05,8.94 5.02,6.54 5.7,16.44 0.93,23.39 -1.96,2.85 -4.69,5.57 -7.8,7.16 -1.2,0.62 -3.91,1.04 -4.38,2.12 z m -5.13,-32.98 c -1.44,0.62 -2.45,2.04 -3.56,3.13 -2.35,2.29 -4.81,4.47 -5.66,7.74 -1.36,5.21 3.81,10.75 8.89,10.89 6.42,0.19 10.92,-6.89 8.63,-12.69 -1.31,-3.34 -5.57,-6.84 -8.3,-9.07 z",
  },
  "stepping-stone": {
    viewBox: "0 0 49.43 56.77",
    // Moved to the origin: the source artwork sat far outside its viewBox.
    path: "m 27.99,10.726574 c 0,0 0.77,0.55 2.08,0.11 1.32,-0.45 3.19,-6.6400002 3.07,-7.6400002 -0.11,-1 -0.33,-2.31999999 -1.97,-2.98999999 -1.65,-0.66 -2.75,0.67 -3.07,1.10999999 -0.33,0.44 -1.21,5.09 -1.65,6.64 -0.44,1.55 1.54,2.7700002 1.54,2.7700002 z m 2.03,-7.7500002 c 0.16,-0.28 0.49,-0.5 0.49,-0.5 0,0 0.5,1.38 0.28,2.38 -0.22,1 -1.65,3.43 -1.65,3.43 0,0 0.71,-5.04 0.88,-5.31 z m 18.71,53.7700002 c -0.44,0.17 -2.42,-0.72 -4.17,-1 -1.75,-0.27 -3.95,0 -3.95,0 l -0.99,-0.77 c 0,0 -0.11,-11.62 -3.35,-20.36 -3.24,-8.74 -7.52,-11.84 -7.52,-11.84 l -0.99,-0.11 c 0,0 -1.1,4.26 -2.52,5.09 -1.43,0.83 -2.75,2.32 -8.45,2.54 -5.71,0.22 -10.1,-1.22 -10.7,-0.94 -0.6,0.28 -2.64,9.57 -3.24,9.79 -0.6,0.22 -1.81,0 -2.08,-0.22 -0.27,-0.22 -0.77,-1.11 -0.77,-1.66 0,-0.55 2.52,-8.07 2.42,-8.85 -0.11,-0.77 -0.22,-1.05 0,-1.33 0.22,-0.28 1.43,-0.33 1.43,-0.33 0,0 7.03,2.32 12.84,1.66 1.92,-0.17 5.49,-0.33 7.13,-2.43 1.65,-2.1 1.87,-4.31 1.87,-4.31 0,0 -0.55,-0.33 -0.77,-0.89 -0.22,-0.55 -0.27,-3.32 -0.33,-4.54 -0.06,-1.21 0.88,-3.87 0.88,-3.87 0,0 -1.32,-1.16 -2.85,-1.11 -1.54,0.06 -4.56,0.33 -7.69,1.99 -3.13,1.66 -3.18,2.55 -3.62,2.77 -0.44,0.22 -2.14,-0.17 -2.31,-0.55 -0.17,-0.39 2.03,-2.66 4.17,-3.43 2.14,-0.78 4.72,-1.66 7.96,-2.0500002 3.24,-0.38 6.15,1.5000002 6.75,1.7100002 0.61,0.22 0.93,0 1.87,0.22 0.93,0.22 1.87,2.6 1.76,3.49 -0.11,0.89 -1.43,5.7 -1.43,5.7 0,0 6.53,7.52 8.56,14.22 2.03,6.69 3.3,17.65 3.3,17.65 0,0 6.97,-0.27 7.35,-0.11 0.38,0.17 -0.11,3.71 -0.55,3.87 z",
  },
};

/** providerMark is a provider's logo at text size, or null if there is none. */
export function providerMark(name) {
  return drawMark(providerMarks[String(name || "").toLowerCase()]);
}

function drawMark(mark) {
  if (!mark) return null;
  return svg(
    "svg",
    {
      class: "provider-mark" + (mark.wide ? " provider-mark-wide" : ""),
      viewBox: mark.viewBox,
      fill: "currentColor",
      "aria-hidden": "true",
    },
    mark.layers
      ? mark.layers.map((l) =>
          svg("path", { d: l.path, "fill-opacity": l.opacity }),
        )
      : svg("path", { d: mark.path, "fill-rule": mark.fillRule || null }),
  );
}

/** idpMarks are the identity providers' logos, like providerMarks, keyed by
 *  the names an operator picks in KEERA_OIDC_PROVIDERS. idpAliases maps other
 *  obvious spellings of each vendor to them. */
const idpMarks = {
  google: googleMark,
  microsoft: {
    viewBox: "0 0 23 23",
    path: "M0 0h11v11H0zM12 0h11v11H12zM0 12h11v11H0zM12 12h11v11H12z",
  },
  github: {
    viewBox: "0 0 24 24",
    path: "M12 .297c-6.63 0-12 5.373-12 12 0 5.303 3.438 9.8 8.205 11.385.6.113.82-.258.82-.577 0-.285-.01-1.04-.015-2.04-3.338.724-4.042-1.61-4.042-1.61C4.422 18.07 3.633 17.7 3.633 17.7c-1.087-.744.084-.729.084-.729 1.205.084 1.838 1.236 1.838 1.236 1.07 1.835 2.809 1.305 3.495.998.108-.776.417-1.305.76-1.605-2.665-.3-5.466-1.332-5.466-5.93 0-1.31.465-2.38 1.235-3.22-.135-.303-.54-1.523.105-3.176 0 0 1.005-.322 3.3 1.23.96-.267 1.98-.399 3-.405 1.02.006 2.04.138 3 .405 2.28-1.552 3.285-1.23 3.285-1.23.645 1.653.24 2.873.12 3.176.765.84 1.23 1.91 1.23 3.22 0 4.61-2.805 5.625-5.475 5.92.42.36.81 1.096.81 2.22 0 1.606-.015 2.896-.015 3.286 0 .315.21.69.825.57C20.565 22.092 24 17.592 24 12.297c0-6.627-5.373-12-12-12",
  },
};

const idpAliases = {
  workspace: "google",
  gsuite: "google",
  entra: "microsoft",
  entraid: "microsoft",
  azure: "microsoft",
  azuread: "microsoft",
  m365: "microsoft",
};

/** idpMark is an identity provider's logo at text size, or null. */
export function idpMark(name) {
  const key = String(name || "").toLowerCase();
  return drawMark(idpMarks[idpAliases[key] || key]);
}

/** clientMarks are the logos of clients that are not a provider's own, like
 *  providerMarks. Keyed by the client keys in internal/connect. */
const clientMarks = {
  opencode: {
    // Without the artwork's dark tile; its grey block becomes an opacity.
    viewBox: "80 80 352 352",
    layers: [
      { opacity: 1, path: "M384 416H128V96H384ZM320 160H192V352H320Z" },
      { opacity: 0.3, path: "M320 224V352H192V224Z" },
    ],
  },
  pi: {
    // The three blocks in one shade. The margin stops this solid mark looking
    // bigger than the outlined ones beside it.
    viewBox: "100 100 600 600",
    path:
      "M165.29 165.29H517.36V400H400V517.36H282.65V634.72H165.29Z" +
      "M282.65 282.65V400H400V282.65Z" +
      "M517.36 400H634.72V634.72H517.36Z",
  },
  python: {
    // The artwork's two snakes, blue and yellow, as two shades.
    viewBox: "0.21 -0.077 110 110",
    layers: [
      {
        opacity: 1,
        path: "M55.023-0.077c-25.971,0-26.25,10.081-26.25,12.156c0,3.148,0,12.594,0,12.594h26.75v3.781 c0,0-27.852,0-37.375,0c-7.949,0-17.938,4.833-17.938,26.25c0,19.673,7.792,27.281,15.656,27.281c2.335,0,9.344,0,9.344,0 s0-9.765,0-13.125c0-5.491,2.721-15.656,15.406-15.656c15.91,0,19.971,0,26.531,0c3.902,0,14.906-1.696,14.906-14.406 c0-13.452,0-17.89,0-24.219C82.054,11.426,81.515-0.077,55.023-0.077z M40.273,8.392c2.662,0,4.813,2.15,4.813,4.813 c0,2.661-2.151,4.813-4.813,4.813s-4.813-2.151-4.813-4.813C35.46,10.542,37.611,8.392,40.273,8.392z",
      },
      {
        opacity: 0.55,
        path: "M55.397,109.923c25.959,0,26.282-10.271,26.282-12.156c0-3.148,0-12.594,0-12.594H54.897v-3.781 c0,0,28.032,0,37.375,0c8.009,0,17.938-4.954,17.938-26.25c0-23.322-10.538-27.281-15.656-27.281c-2.336,0-9.344,0-9.344,0 s0,10.216,0,13.125c0,5.491-2.631,15.656-15.406,15.656c-15.91,0-19.476,0-26.532,0c-3.892,0-14.906,1.896-14.906,14.406 c0,14.475,0,18.265,0,24.219C28.366,100.497,31.562,109.923,55.397,109.923z M70.148,101.454c-2.662,0-4.813-2.151-4.813-4.813 s2.15-4.813,4.813-4.813c2.661,0,4.813,2.151,4.813,4.813S72.809,101.454,70.148,101.454z",
      },
    ],
  },
};

export function clientMark(key) {
  return drawMark(clientMarks[key]);
}

/** The reporting windows. All screens share one remembered choice, so readers
 *  can compare them over the same time. */
export const RANGES = [
  { label: "24h", since: "24h", long: "Last 24 hours" },
  { label: "7d", since: "168h", long: "Last 7 days" },
  { label: "30d", since: "720h", long: "Last 30 days" },
];

/** rangeOf returns fallback when no entry matches. */
export function rangeOf(since, fallback) {
  return RANGES.find((r) => r.since === since) || fallback;
}

/** remembered is a setting kept for this tab, or with lasting for every visit,
 *  or null. */
export function remembered(key, { lasting } = {}) {
  try {
    return (lasting ? localStorage : sessionStorage).getItem(key);
  } catch {
    return null;
  }
}

/** remember keeps a setting, or forgets it when value is null. */
export function remember(key, value, { lasting } = {}) {
  try {
    const store = lasting ? localStorage : sessionStorage;
    if (value === null) store.removeItem(key);
    else store.setItem(key, value);
  } catch {
    // Nothing to do: the setting holds until the page reloads.
  }
}

const DEFAULT_RANGE = "168h";

/** currentRange is the chosen window. Screens use it, not a default of
 *  their own. A screen with its own ranges, like Usage, passes its own
 *  session key and default. */
export function currentRange({
  key = "keera.range",
  fallback = DEFAULT_RANGE,
} = {}) {
  return remembered(key) || fallback;
}

/** zoomed is the span a chart was zoomed to, or null. It is kept in the
 *  address, not in storage, so a zoomed screen can be linked and Back undoes
 *  the zoom. */
export function zoomed(search = location.search) {
  const q = new URLSearchParams(search);
  const from = q.get("from");
  const to = q.get("to");
  if (!from || !to || !(Date.parse(from) < Date.parse(to))) return null;
  return { from, to };
}

/** chartWindow is what a screen with a chart needs: the window to ask for,
 *  which is the span the chart was zoomed to or else the chosen range, the
 *  picker for it, and the chart's onZoom. A screen with its own ranges, like
 *  Usage, passes them with its own session key and default. */
export function chartWindow(
  ctx,
  { ranges = RANGES, key = "keera.range", fallback = DEFAULT_RANGE } = {},
) {
  const win = zoomed() || { since: currentRange({ key, fallback }) };
  return {
    win,
    picker: rangePicker(ctx, win, { ranges, key }),
    onZoom: (from, to) => ctx.navigate(zoomPath({ from, to })),
  };
}

/** windowLabel says what a window covers, for a screen's subtitle. */
export function windowLabel(win) {
  if (win.from) return spanLabel(win.from, win.to);
  return rangeOf(win.since)?.long || "";
}

// zoomPath is this screen's address with a span, or with null without one.
// Each is its own history entry, so Back undoes a zoom.
function zoomPath(span) {
  const q = new URLSearchParams(location.search);
  for (const k of ["from", "to"]) {
    if (span) q.set(k, span[k]);
    else q.delete(k);
  }
  const rest = q.toString();
  return location.pathname + (rest ? `?${rest}` : "");
}

const DAY = { month: "short", day: "numeric" };
const CLOCK = { hour: "2-digit", minute: "2-digit" };

/** dayLabel and clockLabel are how the panel names a day and a time of
 *  day, on a chart's axis as in a span. */
export const dayLabel = (d, timeZone) =>
  d.toLocaleDateString(undefined, { ...DAY, timeZone });
export const clockLabel = (d) => d.toLocaleTimeString(undefined, CLOCK);

/** spanLabel names from..to as briefly as it can: whole days by their dates,
 *  anything else with its times. The end is left out of the span, so a span
 *  that ends at midnight ends on the day before.
 *
 *  A chart by the day counts UTC days, so those are whole days too, named
 *  as UTC dates. */
export function spanLabel(from, to) {
  const a = new Date(from);
  const b = new Date(to);
  const midnight = (d, utc) =>
    utc
      ? d.getUTCHours() === 0 && d.getUTCMinutes() === 0
      : d.getHours() === 0 && d.getMinutes() === 0;
  for (const timeZone of ["UTC", undefined]) {
    if (midnight(a, timeZone) && midnight(b, timeZone)) {
      const first = dayLabel(a, timeZone);
      const last = dayLabel(new Date(b.getTime() - 1), timeZone);
      return first === last ? first : `${first} – ${last}`;
    }
  }
  const sameDay = a.toDateString() === b.toDateString();
  const end = sameDay ? clockLabel(b) : `${dayLabel(b)}, ${clockLabel(b)}`;
  return `${dayLabel(a)}, ${clockLabel(a)} – ${end}`;
}

/** rangePicker sets the window and reloads the screen. A screen with its own
 *  window, like Usage, passes its own ranges and session key. When a chart
 *  was zoomed, no range is pressed, and a button with the span undoes the
 *  zoom. */
export function rangePicker(
  ctx,
  win,
  { ranges = RANGES, key = "keera.range" } = {},
) {
  const span = win.from ? spanLabel(win.from, win.to) : "";
  const unzoom = () => ctx.navigate(zoomPath(null));
  return h(
    "div",
    { class: "seg" },
    span
      ? h(
          "button",
          {
            class: "seg-zoom",
            title: "Zoom out to the chosen period",
            "aria-label": `Zoomed to ${span}. Zoom out`,
            onClick: unzoom,
          },
          span,
          h("span", { "aria-hidden": "true", class: "seg-zoom-x" }, "×"),
        )
      : null,
    ranges.map((r) =>
      h(
        "button",
        {
          "aria-pressed": String(r.since === win.since),
          title: r.long,
          onClick: () => {
            remember(key, r.since);
            unzoom();
          },
        },
        r.label,
      ),
    ),
  );
}

/** liveControl is the Live switch on a screen that follows the request log.
 *  Its dot shows watching, reconnecting, paused or stopped, since a screen
 *  that quietly stopped looks like one with no traffic.
 *
 *  key remembers the choice for the session, label is for screen readers,
 *  titles explain each state, and words change the button text per state. */
export function liveControl({ key, label, titles, words = {} }) {
  const on = remembered(key) !== "off";
  const blip = h("span", { class: "blip" });
  const text = h("span", {}, "Live");
  const button = h(
    "button",
    {
      class: "btn btn-live",
      type: "button",
      "aria-pressed": String(on),
      "aria-label": label,
    },
    blip,
    text,
  );
  let listener = null;

  const control = {
    on,
    el: button,
    state(what) {
      blip.dataset.state = what;
      button.title = titles[what];
      text.textContent = words[what] || "Live";
    },
    onChange(fn) {
      listener = fn;
    },
  };
  button.addEventListener("click", () => {
    control.on = !control.on;
    remember(key, control.on ? "on" : "off");
    button.setAttribute("aria-pressed", String(control.on));
    if (listener) listener(control.on);
  });
  // A hidden tab drops its stream: each open stream costs a query per request.
  const onVisibility = () => {
    if (!button.isConnected) {
      document.removeEventListener("visibilitychange", onVisibility);
      return;
    }
    if (control.on && listener) listener(!document.hidden);
  };
  document.addEventListener("visibilitychange", onVisibility);
  return control;
}

/** followRequests keeps the request stream open while a liveControl is on.
 *
 *  stream opens the EventSource and is called again on every reconnect, so it
 *  can carry the newest position. onResume runs when requests may have been
 *  missed: when the control is turned back on or a dropped stream returns. */
export function followRequests(ctx, control, stream, { onRequests, onResume }) {
  let source = null;
  const close = () => {
    if (source) source.close();
    source = null;
  };
  ctx.onTeardown(close);

  const open = () => {
    close();
    control.state("connecting");
    let first = true;
    source = stream();
    source.addEventListener("open", () => {
      control.state("live");
      if (!first && onResume) onResume();
      first = false;
    });
    source.addEventListener("requests", (e) => {
      control.state("live");
      onRequests(JSON.parse(e.data));
    });
    // An EventSource retries a dropped connection by itself and gives up only
    // when refused, as for an expired session.
    source.addEventListener("error", () => {
      control.state(
        source && source.readyState === EventSource.CLOSED
          ? "stopped"
          : "connecting",
      );
    });
  };

  control.onChange((on) => {
    if (!on) {
      close();
      control.state("paused");
      return;
    }
    open();
    if (onResume) onResume();
  });
  if (control.on) open();
  else control.state("paused");
}

/** throttled runs fn at most once every ms. A call while it waits runs once
 *  after the wait. A failure is swallowed, so the screen keeps what it shows
 *  and the next call tries again. */
export function throttled(fn, ms) {
  let busy = false;
  let again = false;
  let stopped = false;
  async function run() {
    if (stopped) return;
    if (busy) {
      again = true;
      return;
    }
    busy = true;
    try {
      await fn();
    } catch {
      // The next call tries again.
    }
    setTimeout(() => {
      busy = false;
      if (again) {
        again = false;
        run();
      }
    }, ms);
  }
  run.stop = () => (stopped = true);
  return run;
}

export function pill(text, tone) {
  return h("span", { class: "pill" + (tone ? " pill-" + tone : "") }, text);
}

/** dotPill is a pill led by a dot, as a chart's failure count is. tag and
 *  props make it a link or a button. */
export function dotPill(text, tone, tag = "span", props = {}) {
  return h(
    tag,
    { ...props, class: "pill" + (tone ? " pill-" + tone : "") },
    h("span", { class: "dot" }),
    text,
  );
}

/** rowNote is the line under a row's name, such as its description. It is
 *  cut short so every row keeps its height; the title holds all of it. */
export function rowNote(text) {
  if (!text) return null;
  return h("span", { class: "sub", title: text }, oneLine(text, 80));
}

/** rowLink is a row's name as a link to its screen. A table with `open` also
 *  opens the row on any click in it; the link stays for the keyboard and for
 *  new tabs. */
export function rowLink(ctx, path, text, title) {
  return h(
    "a",
    {
      class: "row-link",
      href: path,
      title: title || null,
      onClick: go(ctx, path),
    },
    text,
  );
}

/** link is a plain link to a screen of the panel. */
export function link(ctx, path, text, title) {
  return h("a", { href: path, title, onClick: go(ctx, path) }, text);
}

/** go routes inside the panel instead of reloading it. The href stays the
 *  real path, so the link still opens in a new tab. */
export function go(ctx, path) {
  return (e) => {
    e.preventDefault();
    ctx.navigate(path);
  };
}

/** isAdmin reports whether the signed-in person may change the organisation:
 *  an operator, or one of its administrators. */
export function isAdmin(ctx) {
  return !!ctx.state.me.can_admin_org;
}

/** emptyState is empty() on a card of its own, as for a detail screen of
 *  something that is not there. */
export function emptyState(title, body, style) {
  return h("div", { class: "card", style }, empty(title, body));
}

/** agentsPill marks a key Keera Agents issued. */
export function agentsPill() {
  return h(
    "span",
    {
      title:
        "Issued by Keera Agents for an agent, which holds the only copy. " +
        "Revoking it fails the agent's model calls; stop the agent in Keera Agents instead.",
    },
    pill("Keera Agents"),
  );
}

/** agentsLink opens the agent that holds a key Keera Agents issued, or is
 *  null when the gateway does not know where Keera Agents is. Where it is
 *  null, agentsPill marks the key instead. */
export function agentsLink(ctx, keyID) {
  const base = ctx.state.me.agents_url;
  if (!base || !keyID) return null;
  return h(
    "a",
    {
      class: "pill",
      href: `${base}/keys/${encodeURIComponent(keyID)}`,
      target: "_blank",
      rel: "noopener",
      title: "Open the agent that holds this key in Keera Agents",
    },
    "Keera Agents",
  );
}

/** chatLink opens Keera Chat, with the model picked if one is given, or is
 *  null when the gateway has no Keera Chat connected. */
export function chatLink(ctx, label, title, model) {
  const url = ctx.state.me.chat_url;
  if (!url) return null;
  return h(
    "a",
    {
      class: "btn",
      href: model ? `${url}/?model=${encodeURIComponent(model)}` : url,
      target: "_blank",
      rel: "noopener",
      title,
    },
    icon(icons.chat),
    label,
  );
}

/** busyButton is disabled while run works. A failure is toasted. */
export function busyButton(props, label, run) {
  const button = h(
    "button",
    {
      class: "btn",
      ...props,
      onClick: async () => {
        button.disabled = true;
        try {
          await run();
        } catch (ex) {
          toast(ex.message, "bad");
        } finally {
          button.disabled = false;
        }
      },
    },
    label,
  );
  return button;
}

/** iconButton shows only an icon. title is its tooltip and, unless label is
 *  given, what a screen reader reads.
 *
 *  A row's edit, delete, download, copy and move buttons are icons alone:
 *  they scan well down a column, and everyone knows these icons. Every other
 *  action is a word. Above a list or on a detail screen, actions are words
 *  too; only a button that creates something has an icon, the plus, and
 *  Guardrails its shield, as it opens a feature of its own. */
export function iconButton(
  glyph,
  title,
  onClick,
  { quiet, danger, cls, label = title, ...attrs } = {},
) {
  return h(
    "button",
    {
      class: [
        "btn",
        quiet && "btn-quiet",
        "btn-sm",
        danger && "btn-danger",
        cls,
      ]
        .filter(Boolean)
        .join(" "),
      title,
      "aria-label": label,
      onClick,
      ...attrs,
    },
    icon(glyph),
  );
}

/** csvButton saves what a screen lists as a CSV file. */
export function csvButton(title, download) {
  return h(
    "button",
    { class: "btn", title, onClick: download },
    icon(icons.download),
    "CSV",
  );
}

/** listHead is the strip above a list. add is { label, onClick }, or null
 *  when the reader cannot add. */
export function listHead(intro, controls, add) {
  return h(
    "div",
    { class: "detail-head" },
    intro ? h("div", { class: "muted" }, intro) : null,
    h(
      "div",
      { class: "row list-actions", style: { flexWrap: "wrap" } },
      h("div", { class: "spacer" }),
      controls,
      add
        ? h(
            "button",
            { class: "btn btn-primary", onClick: add.onClick },
            icon(icons.plus),
            add.label,
          )
        : null,
    ),
  );
}

/** sectionHead is a heading between tables. A text note shows faint on the
 *  right; anything else, such as buttons, goes there as is. */
export function sectionHead(title, note, style) {
  return h(
    "div",
    { class: "section-head", style },
    h("h2", {}, title),
    h("div", { class: "spacer" }),
    typeof note === "string" ? h("span", { class: "faint" }, note) : note,
  );
}

/** card is a panel with a heading. tools, such as a link or a pill, sit at the
 *  right of the heading. */
export function card(title, body, { tools, style } = {}) {
  return h(
    "div",
    { class: "card", style },
    h(
      "div",
      { class: "card-head" },
      h("h2", {}, title),
      tools ? [h("div", { class: "spacer" }), tools] : null,
    ),
    h("div", { class: "card-body" }, body),
  );
}

/** pct keeps three decimals for tiny shares, so they do not round to zero. */
export function pct(part, whole) {
  if (!whole) return "-";
  const frac = (part || 0) / whole;
  return `${(frac * 100).toFixed(frac > 0 && frac < 0.001 ? 3 : 1)}%`;
}

/** stat is a figure with its label. value may be an array, to add a unit. */
export function stat(label, value, note) {
  return statCard(label, [value], note);
}

export function moneyStat(label, micros, note) {
  return statCard(
    label,
    [h("span", { class: "unit unit-first" }, "CHF"), amount(micros)],
    note,
  );
}

function statCard(label, value, note) {
  return h(
    "div",
    { class: "card stat" },
    h("div", { class: "stat-label" }, label),
    h("div", { class: "stat-value" }, ...value),
    note ? h("div", { class: "stat-note" }, note) : null,
  );
}

/** loadMore adds the next page to the same table, so the reader keeps their
 *  place. next returns how many rows came; fewer than size shows end. */
function loadMore(size, next, end) {
  const label = `Load ${size} more`;
  const wrap = h("div", { style: { marginTop: "12px", textAlign: "center" } });
  const more = h(
    "button",
    {
      class: "btn",
      onClick: async () => {
        more.disabled = true;
        more.textContent = "Loading…";
        try {
          if ((await next()) < size) {
            wrap.replaceChildren(h("div", { class: "hint" }, end));
            return;
          }
        } catch (ex) {
          wrap.append(banner("bad", ex.message));
        } finally {
          more.disabled = false;
          more.textContent = label;
        }
      },
    },
    label,
  );
  wrap.append(more);
  return wrap;
}

/** pageMore is loadMore for a list the control plane pages in time order.
 *  fetch(before) answers the page before the cursor. Its rows go on the end
 *  of rows, list redraws, and its next_before is the next cursor. */
export function pageMore(size, before, fetch, rows, list, end) {
  return loadMore(
    size,
    async () => {
      const next = await fetch(before);
      const page = next.data || [];
      rows.push(...page);
      list.redraw();
      before = next.next_before;
      return page.length;
    },
    end,
  );
}

/** trafficSummary is a row's traffic in two lines: a count, with a pill when
 *  something needs a look, then a faint note. */
export function trafficSummary(count, noun, flag, note) {
  if (!count) return h("span", { class: "faint nowrap" }, "No traffic");
  return h(
    "div",
    { class: "stack" },
    h(
      "div",
      { class: "row-tight" },
      h("span", { class: "nowrap" }, compact(count), " ", noun),
      flag,
    ),
    h("div", { class: "sub nowrap" }, note),
  );
}

export function dash() {
  return h("span", { class: "faint" }, "-");
}

export function empty(title, body) {
  return h("div", { class: "empty" }, h("strong", {}, title), body || null);
}

function toggleBox(t, checked, onChange) {
  return h(
    "label",
    { class: "row-tight" },
    h("input", {
      type: "checkbox",
      checked,
      onChange: (e) => onChange(e.target.checked),
    }),
    t.label,
  );
}

/** table renders rows in a card, with search, filters and sorting.
 *
 *  opts:
 *    search       (row) => string - the text the search box matches. Passing
 *                 it adds the box.
 *    searchLabel  what is being searched, for the placeholder
 *    toggles      [{ label, hidden }] - a checkbox, unchecked at first, that
 *                 shows the rows hidden() drops while it is unchecked.
 *    choices      [{ label, options: [{ value, label }], test }] - a dropdown
 *                 that keeps the rows test(row, value) accepts. Its first
 *                 option is "All".
 *    sortBy       the label of the column to sort by at first
 *    sortDir      "asc" (the default) or "desc"
 *    onSort       (label, dir) => void - told when the reader sorts, so a
 *                 screen can keep the order. The table's sortBy(label, dir)
 *                 sorts it from outside.
 *    rank         { by, set } - for a list the control plane ranks, because
 *                 only part of it is here. A column with a `rank` gets a
 *                 header that calls set(rank). Rows keep the order given.
 *    rowClass     (row) => string - a class for that row's <tr>
 *    open         (row) => path - the row's screen, opened by a click anywhere
 *                 on the row. Needs `ctx`. Null leaves that row closed.
 *    pick         (row) => void - what a click or Enter on the row does when
 *                 it has no screen of its own.
 *    pickTitle    what pick does, for the tooltip, or a function of the row
 *    pickable     (row) => bool - false leaves that row without pick
 *    emptyTitle / emptyBody
 *    tile         (row) => node - the row as a tile. Passing it adds a switch
 *                 between the table and a grid of tiles. Tiles show until
 *                 someone chooses the table. Not with `rank`.
 *
 *  A column with a sortKey gets a header that sorts by it. Sorting happens
 *  here, as most screens hold their whole list. A paged list passes `rank`
 *  instead and its sortKeys are ignored: sorting one page would rank the
 *  wrong rows.
 *
 *  A column with a `width` keeps it, so the table does not shift on redraw.
 */
export function table(columns, rows, opts = {}) {
  const toggles = opts.toggles || [];
  const choices = opts.choices || [];

  if (!rows.length)
    return emptyState(opts.emptyTitle || "Nothing here yet", opts.emptyBody);

  // columnFor is the sortable column with label, or null.
  const columnFor = (label) =>
    columns.find((c) => c.sortKey && c.label === label) || null;
  const view = {
    q: "",
    on: toggles.map(() => false),
    picked: choices.map(() => ""),
    sort: opts.rank ? null : columnFor(opts.sortBy),
    dir: opts.sortDir === "desc" ? -1 : 1,
    tiles: !!opts.tile,
  };

  const body = h("tbody");
  const grid = opts.tile ? h("div", { class: "table-tiles" }) : null;
  const count = h("span", { class: "faint nowrap small" });
  const sortable = new Map();

  const heads = columns.map((c) => {
    const attrs = {
      class: cellClass(c),
      style: c.width ? { width: c.width } : null,
    };
    if (opts.rank) return rankHead(c, attrs, opts.rank);
    if (!c.sortKey) return h("th", attrs, c.label);
    const arrow = h("span", { class: "sort-arrow", "aria-hidden": "true" });
    const th = h(
      "th",
      attrs,
      h(
        "button",
        {
          class: "th-sort",
          title: `Sort by ${lowerFirst(c.label)}`,
          onClick: () => {
            if (view.sort === c) view.dir = -view.dir;
            else {
              view.sort = c;
              view.dir = c.sortDir === "desc" ? -1 : 1;
            }
            sorted();
          },
        },
        c.label,
        arrow,
      ),
    );
    sortable.set(c, { th, arrow });
    return th;
  });

  // sorted draws a sort the reader chose, and tells the screen.
  function sorted() {
    draw();
    if (opts.onSort && view.sort)
      opts.onSort(view.sort.label, view.dir === 1 ? "asc" : "desc");
  }

  function visible() {
    let out = rows;
    const q = view.q.trim().toLowerCase();
    if (q && opts.search) {
      out = out.filter((r) =>
        String(opts.search(r) ?? "")
          .toLowerCase()
          .includes(q),
      );
    }
    toggles.forEach((t, i) => {
      if (!view.on[i]) out = out.filter((r) => !t.hidden(r));
    });
    choices.forEach((c, i) => {
      const v = view.picked[i];
      if (v) out = out.filter((r) => c.test(r, v));
    });
    if (view.sort) out = out.slice().sort(order(view.sort.sortKey, view.dir));
    return out;
  }

  const none = "Nothing matches. Clear the search, or turn a filter off.";

  function clickable(el, row) {
    const path = opts.open ? opts.open(row) : null;
    if (path) openRow(el, opts.ctx, path);
    else if (opts.pick && (!opts.pickable || opts.pickable(row))) {
      const title =
        typeof opts.pickTitle === "function"
          ? opts.pickTitle(row)
          : opts.pickTitle;
      pickRow(el, () => opts.pick(row), title);
    }
    return el;
  }

  function setLayout(tiles) {
    view.tiles = tiles;
    card.hidden = tiles;
    grid.hidden = !tiles;
    tileControls.hidden = !tiles;
    tableButton.setAttribute("aria-pressed", String(!tiles));
    tilesButton.setAttribute("aria-pressed", String(tiles));
    draw();
  }

  function draw() {
    const shown = visible();
    count.textContent =
      shown.length === rows.length ? "" : `${shown.length} of ${rows.length}`;
    if (sortSelect) {
      sortSelect.value = String(sortCols.indexOf(view.sort));
      sortDir.textContent = view.dir === 1 ? "↑" : "↓";
      sortDir.disabled = !view.sort;
    }
    if (view.tiles) {
      replace(
        grid,
        shown.length
          ? shown.map((row) => clickable(opts.tile(row), row))
          : h("div", { class: "card table-none" }, none),
      );
      return;
    }
    replace(
      body,
      shown.length
        ? shown.map((row) =>
            clickable(
              h(
                "tr",
                { class: (opts.rowClass && opts.rowClass(row)) || null },
                columns.map((c) =>
                  h("td", { class: cellClass(c) }, c.cell(row)),
                ),
              ),
              row,
            ),
          )
        : h(
            "tr",
            {},
            h(
              "td",
              { colspan: String(columns.length), class: "table-none" },
              none,
            ),
          ),
    );
    for (const [c, { th, arrow }] of sortable) {
      const active = view.sort === c;
      arrow.textContent = active ? (view.dir === 1 ? "↑" : "↓") : "";
      if (active)
        th.setAttribute(
          "aria-sort",
          view.dir === 1 ? "ascending" : "descending",
        );
      else th.removeAttribute("aria-sort");
    }
  }

  // Tiles have no headers, so they sort with a dropdown. Both change the same
  // sort, so switching keeps the order.
  const sortCols = columns.filter((c) => c.sortKey);
  const sortSelect =
    grid && sortCols.length
      ? h(
          "select",
          {
            class: "select toolbar-select",
            "aria-label": "Sort by",
            onChange: (e) => {
              const c = sortCols[Number(e.target.value)] || null;
              view.sort = c;
              if (c) view.dir = c.sortDir === "desc" ? -1 : 1;
              sorted();
            },
          },
          view.sort ? null : h("option", { value: "-1" }, "As listed"),
          sortCols.map((c, i) =>
            h("option", { value: String(i) }, `Sort by ${lowerFirst(c.label)}`),
          ),
        )
      : null;
  const sortDir = sortSelect
    ? h("button", {
        class: "btn btn-sort",
        type: "button",
        title: "Reverse the order",
        "aria-label": "Reverse the order",
        onClick: () => {
          view.dir = -view.dir;
          sorted();
        },
      })
    : null;
  const tileControls = grid
    ? h("div", { class: "row-tight" }, sortSelect, sortDir)
    : null;
  const layoutButton = (tiles, path, label) =>
    h(
      "button",
      {
        type: "button",
        title: label,
        "aria-label": label,
        onClick: () => setLayout(tiles),
      },
      icon(path),
    );
  const tableButton = grid ? layoutButton(false, icons.rows, "Table") : null;
  const tilesButton = grid ? layoutButton(true, icons.tiles, "Tiles") : null;

  let toolbar = null;
  if (opts.search || toggles.length || choices.length || grid) {
    const label = opts.searchLabel ? `Search ${opts.searchLabel}` : "Search";
    toolbar = h(
      "div",
      { class: "toolbar" },
      opts.search
        ? h("input", {
            class: "input toolbar-search",
            type: "search",
            placeholder: label,
            "aria-label": label,
            autocomplete: "off",
            spellcheck: "false",
            onInput: (e) => {
              view.q = e.target.value;
              draw();
            },
          })
        : null,
      choices.map((c, i) =>
        h(
          "select",
          {
            class: "select toolbar-select",
            "aria-label": c.label,
            onChange: (e) => {
              view.picked[i] = e.target.value;
              draw();
            },
          },
          h("option", { value: "" }, `All ${lowerFirst(c.label)}`),
          c.options.map((o) => h("option", { value: o.value }, o.label)),
        ),
      ),
      toggles.map((t, i) =>
        toggleBox(t, view.on[i], (v) => {
          view.on[i] = v;
          draw();
        }),
      ),
      // One group, so a narrow screen wraps it whole, still on the right.
      h(
        "div",
        { class: "row toolbar-end" },
        count,
        tileControls,
        grid
          ? h(
              "div",
              { class: "seg seg-icons", role: "group", "aria-label": "Layout" },
              tableButton,
              tilesButton,
            )
          : null,
      ),
    );
  }

  const card = h(
    "div",
    { class: "card" },
    h(
      "div",
      { class: "table-wrap" },
      h("table", {}, h("thead", {}, h("tr", {}, heads)), body),
    ),
  );
  if (grid) setLayout(view.tiles);
  else draw();
  const el = toolbar ? h("div", {}, toolbar, card, grid) : card;
  // The request log pushes rows and calls this. Calling table() again would
  // lose the reader's search and sort.
  el.redraw = draw;
  el.sortBy = (label, dir) => {
    view.sort = columnFor(label);
    view.dir = dir === "desc" ? -1 : 1;
    draw();
  };
  return el;
}

/** ownClick reports whether a click in a row is not the row's to handle. */
function ownClick(e) {
  // A link, button or field in the row does its own thing.
  if (e.target.closest("a, button, input, select, textarea, label"))
    return true;
  // Selecting text to copy it, such as an id, is not a click.
  return !!getSelection().toString();
}

/** openRow opens a row's screen on a click anywhere in it, and in a new tab
 *  on a middle or modified click, like a link. */
function openRow(el, ctx, path) {
  const open = (e) => {
    if (ownClick(e)) return;
    if (e.type === "auxclick" && e.button !== 1) return;
    if (e.button === 1 || e.ctrlKey || e.metaKey || e.shiftKey)
      window.open(path, "_blank");
    else ctx.navigate(path);
  };
  el.classList.add("row-opens");
  el.addEventListener("click", open);
  el.addEventListener("auxclick", open);
}

/** pickRow runs pick on a click in the row, or on Enter or Space. The row
 *  takes focus, as it has no link to tab to. */
function pickRow(el, pick, title) {
  el.classList.add("row-opens");
  el.tabIndex = 0;
  if (title) el.title = title;
  el.addEventListener("click", (e) => {
    if (!ownClick(e)) pick();
  });
  el.addEventListener("keydown", (e) => {
    if (e.target !== el || (e.key !== "Enter" && e.key !== " ")) return;
    e.preventDefault();
    pick();
  });
}

/** rankHead is a header for a list the control plane ranks. Every ranking is
 *  largest first, so a second click does not reverse it. */
function rankHead(c, attrs, rank) {
  if (c.rank === undefined) return h("th", attrs, c.label);
  const active = c.rank === rank.by;
  return h(
    "th",
    { ...attrs, "aria-sort": active ? "descending" : null },
    h(
      "button",
      {
        class: "th-sort",
        title:
          c.rank === ""
            ? "Newest first"
            : `Sort by ${lowerFirst(c.label)}, highest first`,
        onClick: () => {
          if (!active) rank.set(c.rank);
        },
      },
      c.label,
      h(
        "span",
        { class: "sort-arrow", "aria-hidden": "true" },
        active ? "↓" : "",
      ),
    ),
  );
}

function cellClass(c) {
  return (
    [
      c.num && "num",
      c.shrink && "shrink",
      // A column without a heading holds the row's buttons.
      c.label === "" && "actions",
    ]
      .filter(Boolean)
      .join(" ") || null
  );
}

/** timeKey sorts a timestamp by its time, not its text, whose fraction of a
 *  second varies in length. A missing one stays missing, for order(). */
export function timeKey(iso) {
  return iso ? Date.parse(iso) : null;
}

/** order keeps rows with no value at the bottom in either direction: a key
 *  never used is not the oldest. */
function order(key, dir) {
  const missing = (v) => v === null || v === undefined || v === "";
  return (a, b) => {
    const x = key(a);
    const y = key(b);
    if (missing(x) || missing(y))
      return missing(x) && missing(y) ? 0 : missing(x) ? 1 : -1;
    if (typeof x === "number" && typeof y === "number") return (x - y) * dir;
    return (
      String(x).localeCompare(String(y), undefined, {
        numeric: true,
        sensitivity: "base",
      }) * dir
    );
  };
}

let openMenu = null;

/** menu opens a list of actions next to anchor. Each item is
 *  { label, icon, onClick, hint }, { label, icon, href } for a link in a new
 *  tab, { separator: true }, { heading }, or a node shown as it is. Items of
 *  one choice, such as organisations, each have checked, true on the one
 *  chosen. It looks the same as Keera Chat's; change them together. */
export function menu(anchor, items, { up = false, wide = false } = {}) {
  // A second click on the anchor closes its menu.
  if (anchor.getAttribute("aria-expanded") === "true") return closeMenu();
  closeMenu();
  const list = h("div", {
    class: "menu" + (wide ? " menu-wide" : ""),
    role: "menu",
  });
  for (const item of items) {
    if (!item) continue;
    if (item instanceof Node) {
      list.append(item);
      continue;
    }
    if (item.separator) {
      list.append(h("div", { class: "menu-sep", role: "separator" }));
      continue;
    }
    if (item.heading) {
      list.append(h("div", { class: "menu-heading" }, item.heading));
      continue;
    }
    list.append(
      h(
        item.href ? "a" : "button",
        {
          class: "menu-item",
          role: item.checked === undefined ? "menuitem" : "menuitemradio",
          "aria-checked":
            item.checked === undefined ? null : String(item.checked),
          type: item.href ? null : "button",
          href: item.href || null,
          target: item.href ? "_blank" : null,
          rel: item.href ? "noopener" : null,
          onClick: (e) => {
            closeMenu();
            if (item.onClick) item.onClick(e);
          },
        },
        item.icon ? icon(item.icon) : h("span", { class: "menu-icon-space" }),
        h(
          "span",
          { class: "menu-label" },
          h("span", {}, item.label),
          item.hint ? h("span", { class: "menu-hint" }, item.hint) : null,
        ),
        item.checked
          ? h("span", { class: "menu-check" }, icon(icons.check))
          : null,
      ),
    );
  }
  document.body.append(list);
  place(list, anchor, up);
  anchor.setAttribute("aria-expanded", "true");

  const onDown = (e) => {
    if (!list.contains(e.target) && !anchor.contains(e.target)) closeMenu();
  };
  const onKey = (e) => {
    if (e.key === "Escape") {
      closeMenu();
      anchor.focus();
    }
    if (e.key === "ArrowDown" || e.key === "ArrowUp") {
      e.preventDefault();
      const items = [...list.querySelectorAll(".menu-item")];
      const i = items.indexOf(document.activeElement);
      const next = e.key === "ArrowDown" ? i + 1 : i - 1;
      items[(next + items.length) % items.length]?.focus();
    }
  };
  setTimeout(() => document.addEventListener("mousedown", onDown), 0);
  document.addEventListener("keydown", onKey);
  window.addEventListener("resize", closeMenu);
  openMenu = () => {
    list.remove();
    anchor.setAttribute("aria-expanded", "false");
    document.removeEventListener("mousedown", onDown);
    document.removeEventListener("keydown", onKey);
    window.removeEventListener("resize", closeMenu);
  };
  list.querySelector(".menu-item")?.focus({ preventScroll: true });
  return list;
}

function closeMenu() {
  if (openMenu) {
    const close = openMenu;
    openMenu = null;
    close();
  }
}

/** place puts a floating element beside its anchor, on screen. */
function place(el, anchor, up) {
  const a = anchor.getBoundingClientRect();
  const m = el.getBoundingClientRect();
  const gap = 6;
  let top = up ? a.top - m.height - gap : a.bottom + gap;
  if (!up && top + m.height > window.innerHeight - 8)
    top = a.top - m.height - gap;
  if (top < 8) top = 8;
  const left = Math.max(8, Math.min(a.left, window.innerWidth - m.width - 8));
  el.style.top = top + "px";
  el.style.left = left + "px";
}

// Every open dialog's close function. A dialog belongs to the screen it was
// opened on, so going to another closes it, and a link in it needs nothing
// of its own.
const dialogs = new Set();

/** closeDialogs closes every open dialog. */
export function closeDialogs() {
  for (const close of [...dialogs]) close();
}

/** modal opens a dialog and returns a close function. */
export function modal({ title, subtitle, body, actions, wide }) {
  const overlay = h("div", { class: "overlay" });
  // Focus returns here on close, so a keyboard user keeps their place.
  const opener = document.activeElement;
  let open = true;
  const close = () => {
    if (!open) return;
    open = false;
    dialogs.delete(close);
    overlay.remove();
    document.removeEventListener("keydown", onKey, true);
    if (opener && opener.isConnected) opener.focus();
  };
  const onKey = (e) => {
    if (e.key === "Escape") return close();
    if (e.key === "Tab") trapTab(card, e);
  };
  document.addEventListener("keydown", onKey, true);
  overlay.addEventListener("mousedown", (e) => {
    if (e.target === overlay) close();
  });
  dialogs.add(close);

  const titleID = "modal-title-" + Math.random().toString(36).slice(2, 8);
  const card = h(
    "div",
    {
      class: "modal" + (wide ? " modal-wide" : ""),
      role: "dialog",
      "aria-modal": "true",
      "aria-labelledby": titleID,
    },
    h(
      "div",
      { class: "modal-head" },
      h(
        "div",
        { class: "stack" },
        h("h2", { id: titleID }, title),
        subtitle ? h("div", { class: "page-sub" }, subtitle) : null,
      ),
      h("div", { class: "spacer" }),
      h(
        "button",
        {
          class: "btn btn-quiet btn-sm",
          "aria-label": "Close",
          onClick: close,
        },
        icon(icons.close),
      ),
    ),
    h("div", { class: "modal-body" }, body),
    h(
      "div",
      { class: "modal-foot" },
      actions
        ? actions(close)
        : h("button", { class: "btn", onClick: close }, "Close"),
    ),
  );
  overlay.append(card);
  document.body.append(overlay);

  // The actions are outside the body's form, so Enter is wired to the primary
  // action here.
  const form = card.querySelector("form");
  const primary = card.querySelector(
    ".modal-foot .btn-primary, .modal-foot .btn-danger",
  );
  if (form && primary) {
    // A browser submits on Enter only if the form has a submit button or a
    // single text field. This hidden one comes first, as the default.
    if (!form.querySelector("[type=submit]")) {
      form.prepend(
        h("button", {
          type: "submit",
          class: "submit-proxy",
          tabindex: "-1",
          "aria-hidden": "true",
        }),
      );
    }
    form.addEventListener("submit", (e) => {
      e.preventDefault();
      if (!primary.disabled) primary.click();
    });
  }

  const first = [
    ...card.querySelectorAll(
      "input:not([type=hidden]), select, textarea, button.btn-primary",
    ),
  ].find((el) => !el.disabled && el.offsetParent !== null);
  if (first) first.focus();
  return close;
}

/** trapTab keeps Tab inside the dialog. */
function trapTab(card, e) {
  const items = [
    ...card.querySelectorAll(
      "a[href], button:not([disabled]), input:not([disabled]), select:not([disabled]), " +
        "textarea:not([disabled]), [tabindex]:not([tabindex='-1'])",
    ),
  ].filter(
    (el) =>
      el.tabIndex >= 0 &&
      (el.offsetParent !== null || el === document.activeElement),
  );
  if (!items.length) return;
  const firstEl = items[0];
  const lastEl = items[items.length - 1];
  if (e.shiftKey && document.activeElement === firstEl) {
    e.preventDefault();
    lastEl.focus();
  } else if (!e.shiftKey && document.activeElement === lastEl) {
    e.preventDefault();
    firstEl.focus();
  }
}

/** formModal is a dialog that does one thing with its primary button.
 *  submit(close) returns false to keep the dialog open, as after focusing an
 *  empty field. A failure, or a thrown { message } of text or nodes, shows in
 *  the dialog. On success it closes, toasts done (text, or a function of
 *  submit's result) and reloads ctx, each if given. */
export function formModal({
  title,
  subtitle,
  wide,
  body,
  submitLabel = "Save",
  danger,
  submit,
  done,
  ctx,
}) {
  const err = h("div");
  body.prepend(err);
  let button;
  const close = modal({
    title,
    subtitle,
    wide,
    body,
    actions: (close) => [
      h("button", { class: "btn", onClick: close }, "Cancel"),
      (button = h(
        "button",
        {
          class: "btn " + (danger ? "btn-danger" : "btn-primary"),
          onClick: async () => {
            button.disabled = true;
            showError(err, "");
            try {
              const result = await submit(close);
              if (result === false) {
                button.disabled = false;
                return;
              }
              close();
              const said = typeof done === "function" ? done(result) : done;
              if (said) toast(said, "good");
              if (ctx) ctx.reload();
            } catch (ex) {
              showError(err, (ex && ex.message) || "That did not work.");
              button.disabled = false;
            }
          },
        },
        submitLabel,
      )),
    ],
  });
  return { close, button };
}

/** confirm asks before something irreversible. A failure shows in the
 *  dialog. done and ctx work as in formModal. */
export function confirm({
  title,
  body,
  confirmLabel = "Confirm",
  danger,
  onConfirm,
  done,
  ctx,
}) {
  formModal({
    title,
    body: h("div", {}, h("div", { class: "muted" }, body)),
    submitLabel: confirmLabel,
    danger,
    submit: onConfirm,
    done,
    ctx,
  });
}

/** rowActions is a row's edit and delete buttons. Delete asks first, then
 *  runs remove, toasts removed and reloads the page. body may be a function,
 *  for a warning looked up only when pressed. */
export function rowActions(
  ctx,
  name,
  { editTitle, onEdit, deleteTitle, body, confirmLabel, remove },
) {
  return h(
    "div",
    { class: "row-tight" },
    iconButton(icons.pencil, editTitle, () => onEdit(), {
      label: `Edit ${name}`,
    }),
    iconButton(
      icons.trash,
      deleteTitle,
      () =>
        confirmDelete(name, {
          body,
          confirmLabel,
          remove,
          done: () => ctx.reload(),
        }),
      { danger: true, label: `Delete ${name}` },
    ),
  );
}

/** deleteButton is a detail screen's Delete. Once it is done, the screen
 *  goes back to the list at back. */
export function deleteButton(
  ctx,
  name,
  back,
  { title, body, confirmLabel, remove },
) {
  return h(
    "button",
    {
      class: "btn btn-danger",
      title,
      onClick: () =>
        confirmDelete(name, {
          body,
          confirmLabel,
          remove,
          done: () => ctx.navigate(back),
        }),
    },
    "Delete",
  );
}

export async function confirmDelete(
  name,
  { body, confirmLabel, remove, done },
) {
  confirm({
    title: `Delete ${name}?`,
    body: typeof body === "function" ? await body() : body,
    confirmLabel,
    danger: true,
    onConfirm: async () => {
      await remove();
      toast(`${name} deleted`, "good");
      done();
    },
  });
}

let toastHost;

export function toast(message, tone = "") {
  if (!toastHost) {
    // A live region, so screen readers announce toasts.
    toastHost = h("div", {
      class: "toasts",
      role: "status",
      "aria-live": "polite",
    });
    document.body.append(toastHost);
  }
  const el = h("div", { class: "toast " + tone }, message);
  toastHost.append(el);
  // Bad news and warnings stay longer: they say what to do next.
  setTimeout(
    () => el.remove(),
    tone === "bad" || tone === "warn" ? 7000 : 3500,
  );
}

export async function copyText(text) {
  try {
    await navigator.clipboard.writeText(text);
    toast("Copied to the clipboard", "good");
  } catch {
    // Clipboard access needs a secure context, which a plain-http demo is not.
    toast("Could not copy. Select the text and copy it by hand.", "bad");
  }
}

// code renders a block meant for a file, with a Copy button.
export function code(text) {
  return h(
    "div",
    { class: "code" },
    iconButton(icons.copy, "Copy", () => copyText(text), { cls: "code-copy" }),
    h("pre", {}, h("code", {}, text)),
  );
}

/** storedSecret is a write-only field for a credential the server keeps.
 *  The stored value is never sent back, so an empty field keeps it and the
 *  remove box clears it. read() gives "" to clear, the typed value, or
 *  undefined to keep what is stored. remove is null when nothing is stored. */
export function storedSecret(stored, placeholder, what) {
  const input = h("input", {
    class: "input",
    type: "password",
    autocomplete: "off",
    placeholder: stored ? "•••••••• stored - type to replace" : placeholder,
  });
  const box = stored ? h("input", { type: "checkbox" }) : null;
  const remove = box
    ? h(
        "label",
        { class: "row-tight", style: { marginTop: "6px" } },
        box,
        `Remove the stored ${what}`,
      )
    : null;
  const read = () => {
    if (box && box.checked) return "";
    return input.value || undefined;
  };
  return { input, remove, read };
}

/** secretField shows a value that is handed over once, with a Copy button. */
export function secretField(value, ariaLabel) {
  return h(
    "div",
    { class: "row-tight" },
    h("input", {
      class: "input key-value mono",
      readonly: true,
      value,
      "aria-label": ariaLabel,
      // Selecting on focus helps copy by hand: plain http on anything but
      // localhost has no clipboard.
      onFocus: (e) => e.target.select(),
      onClick: (e) => e.target.select(),
    }),
    h(
      "button",
      { class: "btn", onClick: () => copyText(value) },
      icon(icons.copy),
      "Copy",
    ),
  );
}

/** banner is a coloured note. tone is bad, warn, info or good. Attributes,
 *  such as a style, may come before the children as a plain object. */
export function banner(tone, ...children) {
  const first = children[0];
  const props =
    first && Object.getPrototypeOf(first) === Object.prototype
      ? children.shift()
      : {};
  return h("div", { ...props, class: `banner banner-${tone}` }, ...children);
}

/** showError shows a failure in a dialog's error host and scrolls to it, as
 *  it is out of sight in a tall dialog. No message clears the host. */
export function showError(host, message) {
  if (!message) {
    replace(host);
    return;
  }
  replace(host, banner("bad", message));
  // "nearest" so a dialog already showing it does not jump. jsdom and very
  // old browsers lack scrollIntoView.
  if (host.scrollIntoView) {
    host.scrollIntoView({ block: "nearest" });
  }
}

/** aliasProblem mirrors policy.validName, or returns "". It must catch an
 *  empty alias: as a path segment, it sends the write to the collection route,
 *  which answers 405 with no message. */
export function aliasProblem(alias) {
  if (!alias) return "An alias is required. It is the name clients use.";
  return nameProblem(alias, 64, "An alias");
}

/** modelAliasProblem mirrors policy.ValidModelAlias: a model alias may carry
 *  its provider's name, as in "anthropic/claude-sonnet-4-5". */
export function modelAliasProblem(alias) {
  if (!alias) return "An alias is required. It is the name clients use.";
  if (alias.length > 64) return "An alias is at most 64 characters.";
  if (alias.split("/").some((part) => nameProblem(part, 64, "An alias"))) {
    return (
      "Use only lowercase letters, digits, hyphens and slashes, as in " +
      "anthropic/claude-sonnet-4-5. A part cannot start or end with a hyphen."
    );
  }
  return "";
}

/** takenProblem refuses an alias already in use. Saving is a PUT, so "add"
 *  would otherwise overwrite it. */
export function takenProblem(entries, alias, noun) {
  return (entries || []).some((e) => e.alias === alias)
    ? `The ${noun} ${alias} already exists. Change it from its row instead.`
    : "";
}

function nameProblem(name, max, what) {
  if (name.length > max) return `${what} is at most ${max} characters.`;
  if (!/^[a-z0-9](?:[a-z0-9-]*[a-z0-9])?$/.test(name)) {
    return (
      "Use only lowercase letters, digits and hyphens. It cannot start or " +
      "end with a hyphen."
    );
  }
  return "";
}

/** modeTiles asks for a mode as tiles with a sentence each, since a long
 *  option list goes unread. Once chosen, the tiles fold into one row with a
 *  Change button.
 *
 *  modes is a list of { value, icon, name, what }, with an optional mark()
 *  that draws a logo in place of the icon. chosen is the starting value, or
 *  null. onChoose runs after each choice; the caller moves focus.
 *  choose(value) picks a mode from code. */
export function modeTiles(modes, chosen, onChoose) {
  const tiles = h(
    "div",
    { class: "tiles" },
    modes.map((m) =>
      h(
        "button",
        {
          class: "tile",
          type: "button",
          "aria-pressed": String(m.value === chosen),
          onClick: () => choose(m.value),
        },
        h("span", { class: "tile-mark" }, markOf(m)),
        h("span", { class: "tile-name" }, m.name),
        h("span", { class: "tile-what" }, m.what),
      ),
    ),
  );
  const chosenRow = h("div", { class: "tile-chosen", hidden: true });
  const change = h(
    "button",
    {
      class: "btn btn-sm",
      type: "button",
      onClick: () => {
        tiles.hidden = false;
        chosenRow.hidden = true;
        tiles.firstChild.focus();
      },
    },
    "Change",
  );
  const choose = (value) => {
    const m = modes.find((x) => x.value === value) || modes[0];
    tiles.childNodes.forEach((tile, i) => {
      tile.setAttribute("aria-pressed", String(modes[i].value === value));
    });
    chosenRow.replaceChildren(
      markOf(m),
      h(
        "div",
        { class: "stack", style: { gap: "1px" } },
        h("span", { class: "tile-name" }, m.name),
        h("span", { class: "tile-what" }, m.what),
      ),
      h("div", { class: "spacer" }),
      change,
    );
    tiles.hidden = true;
    chosenRow.hidden = false;
    onChoose(value);
  };
  return { tiles, chosenRow, change, choose };
}

function markOf(m) {
  return (m.mark && m.mark()) || icon(m.icon);
}

let controls = 0;

/** controlID returns the control's id, giving it one if needed, so its label
 *  focuses it and screen readers name it. el may wrap a single control. */
export function controlID(el) {
  if (!(el instanceof Element)) return null;
  const control = el.matches("input, select, textarea")
    ? el
    : el.querySelectorAll("input, select, textarea").length === 1
      ? el.querySelector("input, select, textarea")
      : null;
  if (!control) return null;
  if (!control.id) control.id = "field-" + ++controls;
  return control.id;
}

/** field renders a labelled control. hint may be a .hint element the caller
 *  changes later; extra goes below it. */
export function field(label, input, hint, ...extra) {
  return h(
    "div",
    { class: "field" },
    h("label", { for: controlID(input) }, label),
    input,
    hint instanceof Element && hint.classList.contains("hint")
      ? hint
      : hint
        ? h("div", { class: "hint" }, hint)
        : null,
    extra,
  );
}

// readRow is a field that shows a value rather than asking for one.
export function readRow(label, value, hint) {
  return h(
    "div",
    { class: "field" },
    h("label", {}, label),
    h("div", {}, value),
    hint ? h("div", { class: "hint" }, hint) : null,
  );
}

export function meter(fraction, tone) {
  const pct = Math.max(0, Math.min(1, fraction || 0)) * 100;
  return h(
    "div",
    { class: "meter" },
    h("div", {
      class: "meter-fill " + (tone || ""),
      style: { width: pct + "%" },
    }),
  );
}
