// The Keera Gateway control panel: boot, shell and routing.

import { api, setCsrf, ApiError } from "./api.js";
import {
  h,
  icon,
  icons,
  iconButton,
  brandMark,
  replace,
  toast,
  isAdmin,
  remembered,
  remember,
  banner,
  capitalise,
  personName,
  initials,
  menu,
  cliURL,
  docsURL,
  closeDialogs,
  num,
  signinPage,
} from "./ui.js";
import {
  signIn,
  passkeySignInFlow,
  passwordSignInFlow,
  takeSignInError,
} from "./views/signin.js";
import { signUp, signUpFlow } from "./views/signup.js";
import { passkeySetupView, managePasskeys } from "./views/passkeys.js";
import { dashboardView } from "./views/dashboard.js";
import { firstRunDue, memberRunDue } from "./views/firstrun.js";
import { projectsView } from "./views/projects.js";
import { keysView } from "./views/keys.js";
import { controlKeysView } from "./views/controlkeys.js";
import { modelsView, catalogueView } from "./views/models.js";
import { providersView } from "./views/providers.js";
import { filtersView, filterDetailView } from "./views/filters.js";
import { routersView, routerDetailView } from "./views/routers.js";
import { mcpView, mcpDetailView } from "./views/mcp.js";
import { playgroundView } from "./views/playground.js";
import { accessView } from "./views/access.js";
import { usageView } from "./views/usage.js";
import { auditView } from "./views/audit.js";
import { requestsView } from "./views/requests.js";
import { mapView } from "./views/map.js";
import { sessionsView, sessionDetailView } from "./views/sessions.js";
import { peopleView } from "./views/people.js";
import { orgsView, chooseOrg, orgNameOf } from "./views/orgs.js";
import { billingView } from "./views/billing.js";
import { settingsView } from "./views/settings.js";
import {
  orgChoices,
  menuOrgs,
  orgCount,
  recentOrgs,
  noteRecent,
  pickOrg,
} from "./orgpicker.js";
import {
  projectDetailView,
  keyDetailView,
  modelDetailView,
  userDetailView,
} from "./views/detail.js";

const root = document.getElementById("root");

const state = {
  me: null,
  orgs: [],
  /** setup holds the organisation's counts, which drive the first-run
   *  checklist and which optional screens show. */
  setup: {},
  /** access is a member's own keys, for their guide. Null for an admin. */
  access: null,
  orgID: "",
};

/** routes is the whole panel in sidebar order. It stays flat so routing walks
 *  one array; `group` splits it for the sidebar. `perOrg` names a screen's
 *  contents when an operator must pick an organisation first. A `detail` is
 *  one row opened up, such as /projects/project_1, visible to whoever sees
 *  its list. */
const routes = [
  { path: "/", label: "Dashboard", icon: "dashboard", view: dashboardView },

  // A developer's screens come first: they are all a member needs.
  {
    path: "/access",
    group: "You",
    label: "My access",
    icon: "access",
    view: accessView,
  },
  // The playground tests the path an editor takes.
  {
    path: "/playground",
    group: "You",
    label: "Playground",
    icon: "playground",
    view: playgroundView,
  },

  {
    path: "/models",
    group: "Organisation",
    label: "Models",
    icon: "models",
    view: modelsView,
    perOrg: "Models",
    detail: { label: "Model", view: modelDetailView, perOrg: "Models" },
  },
  // Every model the hosted providers offer. It opens from Models, so `under`
  // lights up Models.
  {
    path: "/catalogue",
    group: "Organisation",
    label: "Model catalogue",
    icon: "models",
    view: catalogueView,
    under: "/models",
  },
  // Keys belong to projects, so projects come first.
  {
    path: "/projects",
    group: "Organisation",
    label: "Projects",
    icon: "projects",
    view: projectsView,
    perOrg: "Projects",
    detail: { label: "Project", view: projectDetailView },
  },
  {
    path: "/keys",
    group: "Organisation",
    label: "API keys",
    icon: "keys",
    view: keysView,
    perOrg: "API keys",
    detail: { label: "API key", view: keyDetailView },
  },
  // Filters are among a router's building blocks, so they come after it.
  {
    path: "/routers",
    group: "Organisation",
    label: "Routers",
    icon: "route",
    view: routersView,
    perOrg: "Routers",
    advanced: "routers",
    about: "What clients call: filters, route steps and limits in order.",
    // Its own screen: the editor does not fit in a dialog.
    detail: {
      label: "Router",
      view: routerDetailView,
      perOrg: "Routers",
    },
  },
  // Where models can come from: the built-in providers and the
  // organisation's own.
  {
    path: "/providers",
    group: "Organisation",
    label: "Providers",
    icon: "server",
    view: providersView,
    perOrg: "Providers",
  },
  {
    path: "/filters",
    group: "Organisation",
    label: "Filters",
    icon: "filters",
    view: filtersView,
    perOrg: "Filters",
    // Hidden until this deployment has one. See advancedShown.
    advanced: "filters",
    about: "Checks requests. Guardrails and routers use them.",
    detail: { label: "Filter", view: filterDetailView, perOrg: "Filters" },
  },
  {
    path: "/mcp",
    group: "Organisation",
    label: "MCP servers",
    icon: "mcp",
    view: mcpView,
    perOrg: "MCP servers",
    advanced: "mcp_servers",
    about: "Tools for agents, behind the same keys and guardrails.",
    detail: { label: "MCP server", view: mcpDetailView, perOrg: "MCP servers" },
  },

  // What the requests cost, summed for the organisation, whoever reads it.
  {
    path: "/usage",
    group: "Activity",
    label: "Usage",
    icon: "usage",
    view: usageView,
  },
  // The event log, read three ways. An admin sees the organisation's traffic,
  // a member only their own keys'.
  {
    path: "/map",
    group: "Activity",
    label: "Live map",
    icon: "map",
    view: mapView,
    perOrg: "Live maps",
  },
  {
    path: "/sessions",
    group: "Activity",
    label: "Sessions",
    icon: "sessions",
    view: sessionsView,
    detail: { label: "Session", view: sessionDetailView },
  },
  {
    path: "/requests",
    group: "Activity",
    label: "Requests",
    icon: "requests",
    view: requestsView,
  },

  {
    path: "/users",
    group: "Administration",
    label: "Users",
    icon: "people",
    view: peopleView,
    perOrg: "Users",
    admin: true,
    detail: { label: "User", view: userDetailView },
  },
  // Keys the organisation's own applications use on the control API.
  {
    path: "/control-keys",
    group: "Administration",
    label: "Control keys",
    icon: "controlKeys",
    view: controlKeysView,
    perOrg: "Control keys",
    admin: true,
  },
  {
    path: "/audit",
    group: "Administration",
    label: "Audit log",
    icon: "audit",
    view: auditView,
    admin: true,
  },
  // The bill for the deployment's own provider keys, if it has any.
  {
    path: "/billing",
    group: "Administration",
    label: "Billing",
    icon: "billing",
    view: billingView,
    admin: true,
    needs: "billing",
  },
  // The organisation itself and its guardrails, which cap every project.
  {
    path: "/settings",
    group: "Administration",
    label: "Settings",
    // Not a cog: the control keys have one.
    icon: "sliders",
    view: settingsView,
    perOrg: "Settings",
    admin: true,
  },

  {
    path: "/organisations",
    group: "Operator",
    label: "Organisations",
    icon: "orgs",
    view: orgsView,
    operator: true,
  },
];

/** navGroups leaves out a group with nothing visible, so it has no empty
 *  heading. */
function navGroups(items) {
  const groups = [];
  for (const r of items) {
    const last = groups[groups.length - 1];
    if (last && last.group === (r.group || "")) last.items.push(r);
    else groups.push({ group: r.group || "", items: [r] });
  }
  return groups;
}

/** advancedShown is whether the reader asked to see unused screens. It is
 *  remembered: whoever opened them once is setting one up. */
function advancedShown() {
  return remembered("keera.nav.more", { lasting: true }) === "shown";
}

/** inUse reports whether the deployment has any of what a route is for. Such
 *  a screen is never hidden. */
function inUse(route) {
  return (state.setup[route.advanced] || 0) > 0;
}

/** offered reports whether this deployment has the feature at all. If not,
 *  the route is never shown, not even by moreItem. */
function offered(route) {
  return !route.needs || Boolean(state.me[route.needs]);
}

function visibleRoutes() {
  return routes.filter((r) => {
    if (!offered(r)) return false;
    if (r.operator && !state.me.unrestricted) return false;
    if (r.admin && !state.me.can_admin_org) return false;
    // A link still opens a hidden screen. Otherwise matchRoute would fall back
    // to Dashboard and rewrite the URL.
    if (
      r.advanced &&
      !advancedShown() &&
      !inUse(r) &&
      location.pathname !== r.path &&
      !location.pathname.startsWith(r.path + "/")
    )
      return false;
    return true;
  });
}

/** foldedAway is the screens the sidebar hides, which moreItem names. */
function foldedAway() {
  if (advancedShown()) return [];
  return routes.filter((r) => r.advanced && offered(r) && !inUse(r));
}

/** matchRoute finds the screen for a path, or the first one the reader may
 *  see. A detail path is the list path plus one segment, decoded here so it
 *  cannot be read as more of the path. */
function matchRoute(available, pathname) {
  const exact = available.find((r) => r.path === pathname);
  if (exact) return { route: exact, param: "" };

  for (const r of available) {
    if (!r.detail || !pathname.startsWith(r.path + "/")) continue;
    const raw = pathname.slice(r.path.length + 1);
    if (!raw || raw.includes("/")) continue;
    return {
      route: { ...r, label: r.detail.label, view: r.detail.view, parent: r },
      param: decode(raw),
    };
  }
  return { route: available[0], param: "" };
}

function decode(segment) {
  try {
    return decodeURIComponent(segment);
  } catch {
    // A path the browser will not decode is not an id anything here issued.
    return segment;
  }
}

function navigate(path) {
  closeDrawer();
  closeDialogs();
  // The query counts too: a zoomed chart differs from the same screen unzoomed.
  if (location.pathname + location.search !== path) {
    history.pushState({}, "", path);
  }
  renderRoute();
}

window.addEventListener("popstate", () => {
  closeDialogs();
  renderRoute();
});

function currentTheme() {
  return remembered("keera.theme", { lasting: true }) || "system";
}

function applyTheme(theme) {
  if (theme === "system")
    document.documentElement.removeAttribute("data-theme");
  else document.documentElement.setAttribute("data-theme", theme);
}

function cycleTheme() {
  const order = ["system", "light", "dark"];
  const next = order[(order.indexOf(currentTheme()) + 1) % order.length];
  remember("keera.theme", next, { lasting: true });
  applyTheme(next);
  toast(`Theme: ${capitalise(next)}`);
}

let outlet;
let topbarHost;
let shell;
let collapseButton;

function navCollapsed() {
  return remembered("keera.nav", { lasting: true }) === "collapsed";
}

function applyNavCollapsed(collapsed) {
  shell.classList.toggle("nav-collapsed", collapsed);
  const label = collapsed ? "Expand sidebar" : "Collapse sidebar";
  collapseButton.setAttribute("aria-expanded", String(!collapsed));
  collapseButton.setAttribute("aria-label", label);
  collapseButton.title = label;
}

function toggleNav() {
  const collapsed = !navCollapsed();
  remember("keera.nav", collapsed ? "collapsed" : "expanded", {
    lasting: true,
  });
  applyNavCollapsed(collapsed);
}

/* On a narrow screen the sidebar is a drawer. Navigating, the scrim, Escape
 * and a wide enough window all close it. */
let drawerOpen = false;

function setDrawer(open) {
  drawerOpen = open;
  if (shell) shell.classList.toggle("nav-open", open);
  // The button is rebuilt with the topbar on every route, so look it up.
  const toggle = document.querySelector(".nav-toggle");
  if (toggle) applyDrawerButton(toggle);
}

function applyDrawerButton(toggle) {
  const label = drawerOpen ? "Close menu" : "Menu";
  toggle.setAttribute("aria-expanded", String(drawerOpen));
  toggle.setAttribute("aria-label", label);
  toggle.title = label;
}

function closeDrawer() {
  if (drawerOpen) setDrawer(false);
}

document.addEventListener("keydown", (e) => {
  if (e.key === "Escape") closeDrawer();
});

// Same breakpoint as the stylesheet, so the drawer is not left open behind a
// sidebar that shows anyway.
const wide = matchMedia("(min-width: 991px)");
wide.addEventListener("change", (e) => {
  if (e.matches) closeDrawer();
  placeListActions();
});

/* On a wide screen a list's buttons sit in the topbar, beside the title. A
 * comment keeps their place in the screen for when the window narrows. */
let listActions = null;

function adoptListActions() {
  const node = outlet.querySelector(".list-actions");
  if (!node) return;
  const home = document.createComment("list actions");
  node.before(home);
  listActions = { node, home };
  placeListActions();
}

function placeListActions() {
  const slot = document.getElementById("page-actions");
  if (!listActions || !slot) return;
  if (wide.matches) slot.append(listActions.node);
  else listActions.home.after(listActions.node);
}

/** moreItem shows or hides the screens this deployment does not use yet. It
 *  names them rather than saying "More", so someone new can tell whether they
 *  want one. */
function moreItem() {
  if (routes.filter((r) => r.advanced && offered(r)).every(inUse)) return null;

  const hidden = foldedAway();
  if (!hidden.length && !advancedShown()) return null;

  const label = hidden.length
    ? hidden.map((r) => r.label).join(", ")
    : "Fewer screens";
  const title = hidden.length
    ? hidden.map((r) => `${r.label} - ${r.about}`).join("\n")
    : "Hide unused screens";

  return h(
    "button",
    {
      class: "nav-item nav-more",
      title,
      onClick: () => {
        remember("keera.nav.more", advancedShown() ? "hidden" : "shown", {
          lasting: true,
        });
        renderShell();
        renderRoute();
      },
    },
    icon(advancedShown() ? icons.collapse : icons.expand),
    h("span", { class: "nav-text" }, label),
  );
}

function navItem(r) {
  return h(
    "a",
    {
      class: "nav-item" + (r.highlight ? " nav-highlight" : ""),
      href: r.path,
      // The only label once the sidebar is collapsed.
      title: r.about ? `${r.label} - ${r.about}` : r.label,
      dataset: { path: r.path },
      onClick: (e) => {
        e.preventDefault();
        navigate(r.path);
      },
    },
    icon(icons[r.icon]),
    h("span", { class: "nav-text" }, r.label),
  );
}

/** markHome names the first screen: the first-run checklist until the
 *  organisation is set up, then the dashboard. */
function markHome() {
  const home = routes[0];
  const ctx = { state, orgID: state.orgID };
  const due = firstRunDue(ctx, state.setup) || memberRunDue(ctx, state.access);
  home.label = due ? "Getting started" : "Dashboard";
  home.icon = due ? "start" : "dashboard";
  home.highlight = due;
  const el = document.querySelector('.nav-item[data-path="/"]');
  if (!el) return;
  const next = navItem(home);
  if (el.hasAttribute("aria-current"))
    next.setAttribute("aria-current", "page");
  el.replaceWith(next);
}

function renderShell() {
  outlet = h("div", { class: "content" });
  topbarHost = h("div", { class: "topbar-host" });

  collapseButton = h(
    "button",
    { class: "nav-item nav-collapse", onClick: toggleNav },
    icon(icons.collapse),
    h("span", { class: "nav-text" }, "Collapse"),
  );

  const nav = h(
    "nav",
    { class: "sidebar", id: "sidebar" },
    h(
      "a",
      {
        class: "brand",
        href: "/",
        title: "Dashboard",
        onClick: (e) => {
          e.preventDefault();
          navigate("/");
        },
      },
      brandMark(22),
      h("span", { class: "nav-text" }, "Keera Gateway"),
    ),
    navGroups(visibleRoutes().filter((r) => !r.under)).map(({ group, items }) =>
      h(
        "div",
        { class: "nav-group" },
        group ? h("div", { class: "nav-label" }, group) : null,
        items.map(navItem),
        group === "Organisation" ? moreItem() : null,
      ),
    ),
    h(
      "div",
      { class: "sidebar-foot" },
      collapseButton,
      h("hr", { class: "sidebar-rule" }),
      h(
        "button",
        {
          class: "account",
          type: "button",
          title: state.me.email || "Operator key",
          "aria-haspopup": "menu",
          onClick: (e) => accountMenu(e.currentTarget),
        },
        h(
          "span",
          { class: "avatar", "aria-hidden": "true" },
          state.me.email
            ? initials(state.me.name, state.me.email)
            : icon(icons.keys),
        ),
        h(
          "span",
          { class: "account-id nav-text" },
          h(
            "span",
            { class: "account-name" },
            state.me.email ? personName(state.me) : "Operator key",
          ),
          h("span", { class: "account-org" }, accountOrg()),
        ),
        h("span", { class: "nav-text account-more" }, icon(icons.more)),
      ),
    ),
  );

  shell = h(
    "div",
    { class: "shell" },
    nav,
    h("main", { class: "main" }, topbarHost, outlet),
    // Shown only with the drawer, to catch a tap outside it.
    h("div", {
      class: "nav-scrim",
      "aria-hidden": "true",
      onClick: closeDrawer,
    }),
  );
  replace(root, shell);
  drawerOpen = false;
  applyNavCollapsed(navCollapsed());
  root.classList.remove("boot");
}

// Rebuilt on every route, so a screen starts with no actions of the last one.
function renderTopbar() {
  replace(topbarHost, topbar());
}

function topbar() {
  const toggle = iconButton(icons.menu, "Menu", () => setDrawer(!drawerOpen), {
    quiet: true,
    cls: "nav-toggle",
    "aria-controls": "sidebar",
  });
  applyDrawerButton(toggle);

  return h(
    "header",
    { class: "topbar" },
    toggle,
    h(
      "div",
      { class: "stack" },
      h("h1", { id: "page-title" }, ""),
      h("div", { class: "page-sub", id: "page-sub" }, ""),
    ),
    h("div", { class: "spacer" }),
    h("div", { class: "topbar-actions", id: "page-actions" }),
  );
}

/** accountOrg names the organisation in view, under the reader's name. */
function accountOrg() {
  if (!state.orgID && state.me.unrestricted) return "All organisations";
  return orgNameOf({ state, orgID: state.orgID }, state.orgID, { start: true });
}

/** chip, if given, is a pill after the title, such as a model's state. */
function setTitle(title, sub, chip) {
  const t = document.getElementById("page-title");
  const s = document.getElementById("page-sub");
  if (t) {
    t.textContent = title;
    if (chip) {
      chip.classList.add("title-chip");
      t.append(chip);
    }
  }
  if (s) s.textContent = sub || "";
}

/** teardowns are what the current screen must undo before the next, such as
 *  closing a live stream: a browser allows very few per origin. */
let teardowns = [];

/** rendering counts renderRoute calls. A screen that finishes loading after
 *  the reader moved on is dropped and torn down at once. */
let rendering = 0;

function tearDown() {
  const pending = teardowns;
  teardowns = [];
  for (const fn of pending) {
    try {
      fn();
    } catch {
      // A failed teardown must not stop the next screen.
    }
  }
}

/** limitedNotice tells a self-signed-up organisation which features are not
 *  open yet, before a refusal does. While the first run asks for credit, its
 *  credit step says it instead. Granted credit does not lift the limit, so
 *  the banner then returns. */
function limitedNotice() {
  if (!state.me.org_limited || state.orgID !== state.me.org_id) return null;
  const asksCredit =
    state.me.payments &&
    state.me.can_admin_org &&
    !state.setup.credits &&
    !state.setup.invoiced;
  if (asksCredit) return null;
  return banner(
    "info",
    "This organisation is new. " +
      // With payments on, such a model is paid from credit, so it is open.
      (state.me.provider_keys && !state.me.payments
        ? "Models on this deployment's provider keys, and models and MCP " +
          "servers inside the network, such as Keera Engine,"
        : "Models and MCP servers inside the network, such as Keera Engine,") +
      " are not open to it yet. " +
      (state.me.payments
        ? "Its first card payment opens them."
        : "An operator can lift this."),
  );
}

/** chargeNotice says, on every screen, that a recurring charge no saved card
 *  can pay stops every call, or will when it falls due. */
function chargeNotice() {
  const due = state.setup.charge_due_at;
  if (!due || !state.orgID) return null;
  const day = new Date(due).toLocaleDateString(undefined, { timeZone: "UTC" });
  const started = new Date(due) <= new Date();
  // Before it is due, only someone who can pay needs to know.
  if (!started && !state.me.can_admin_org) return null;
  const pay = state.me.can_admin_org
    ? h(
        "button",
        {
          class: "btn btn-sm",
          style: { marginLeft: "8px" },
          onClick: () => navigate("/billing"),
        },
        "Pay under Billing",
      )
    : " An administrator can pay it under Billing.";
  return banner(
    started ? "bad" : "warn",
    started
      ? `Every call is refused: a recurring charge has been due since ${day}, and no saved card can pay it.`
      : `A recurring charge is due on ${day}, and there is no saved card to pay it. Pay it before then, or every call is refused.`,
    pay,
  );
}

async function renderRoute() {
  tearDown();
  const gen = ++rendering;
  const available = visibleRoutes();
  const { route, param } = matchRoute(available, location.pathname);

  // A detail screen lights up its list in the sidebar.
  const current = route.under || (route.parent || route).path;
  for (const el of document.querySelectorAll(".nav-item")) {
    if (el.dataset.path === current) el.setAttribute("aria-current", "page");
    else el.removeAttribute("aria-current");
  }
  if (!route.parent && location.pathname !== route.path) {
    history.replaceState({}, "", route.path);
  }
  listActions = null;
  renderTopbar();
  setTitle(route.label, "");
  replace(
    outlet,
    h(
      "div",
      { class: "boot", style: { minHeight: "240px" } },
      h("div", { class: "boot-mark" }),
    ),
  );

  let title = route.label;
  let chip = null;
  const ctx = {
    state,
    orgID: state.orgID,
    reload: renderRoute,
    /** setSetup takes fresh counts, so the sidebar follows steps done since
     *  the panel loaded. */
    setSetup: (setup) => {
      state.setup = setup;
      markHome();
    },
    /** setAccess does the same for a member's guide. */
    setAccess: (access) => {
      state.access = access;
      markHome();
    },
    navigate,
    setOrg,
    /** param is a detail screen's path segment, such as a project id. */
    param,
    setSubtitle: (s) => setTitle(title, s, chip),
    onTeardown: (fn) => (gen === rendering ? teardowns.push(fn) : fn()),
    /** setTitle heads a screen with what it shows, such as a project's
     *  name, and a pill after it if one is given. */
    setTitle: (t, s, c) => {
      title = t;
      chip = c;
      setTitle(t, s, c);
    },
  };
  // These screens belong to one organisation, so an operator picks one first.
  const perOrg = route.parent ? route.detail.perOrg : route.perOrg;
  try {
    const view =
      perOrg && !state.orgID && state.me.unrestricted
        ? chooseOrg(ctx, perOrg)
        : await route.view(ctx);
    if (gen !== rendering) return;
    replace(outlet, chargeNotice(), limitedNotice(), view);
    adoptListActions();
  } catch (err) {
    if (gen !== rendering) return;
    if (err instanceof ApiError && err.status === 401) {
      return boot(); // the session expired underneath us
    }
    replace(
      outlet,
      banner("bad", err.message || "Something went wrong loading this page."),
    );
  }
}

function accountMenu(anchor) {
  const me = state.me;
  menu(
    anchor,
    [
      me.email
        ? h(
            "div",
            { class: "menu-who" },
            h("strong", {}, personName(me)),
            me.name ? h("span", {}, me.email) : null,
          )
        : null,
      me.email ? { separator: true } : null,
      ...orgItems(),
      me.passkey_account
        ? {
            label: "Your passkeys",
            icon: icons.passkey,
            onClick: managePasskeys,
          }
        : null,
      {
        label: "Theme",
        icon: icons.theme,
        hint: { system: "Follows your system", light: "Light", dark: "Dark" }[
          currentTheme()
        ],
        onClick: cycleTheme,
      },
      me.chat_url
        ? { label: "Keera Chat", icon: icons.chat, href: me.chat_url }
        : null,
      me.agents_url
        ? { label: "Keera Agents", icon: icons.agents, href: me.agents_url }
        : null,
      {
        label: "Keera CLI",
        icon: icons.terminal,
        href: cliURL,
      },
      { label: "Documentation", icon: icons.docs, href: docsURL({ state }) },
      { separator: true },
      { label: "Sign out", icon: icons.signout, onClick: signOut },
    ],
    { up: true, wide: true },
  );
}

/** orgItems is the account menu's organisation section. It is empty when
 *  there is no other organisation to switch to. */
function orgItems() {
  const choices = orgChoices(state);
  if (!choices.length) return [];
  const { shown, more } = menuOrgs(choices, recentOrgs());
  return [
    { heading: "Organisation" },
    ...shown.map((o) => ({
      label: o.name,
      hint: o.invited ? "Invitation" : null,
      icon: icons.orgs,
      checked: o.current,
      onClick: () => {
        if (!o.current) changeOrg(o.id);
      },
    })),
    more
      ? {
          label: "Search organisations",
          hint: `${num(orgCount(choices))} in all`,
          icon: icons.search,
          onClick: () => pickOrg(choices, changeOrg),
        }
      : null,
    { separator: true },
  ];
}

async function signOut() {
  try {
    const res = await api.signOut();
    if (res && res.provider_logout_url) {
      location.href = res.provider_logout_url;
      return;
    }
  } catch {
    // Signing out locally is what matters, even if the provider refuses.
  }
  location.href = "/";
}

async function boot() {
  applyTheme(currentTheme());
  root.replaceChildren();
  root.classList.add("boot");
  root.append(h("div", { class: "boot-mark" }));

  // A set-up link, or a sign-in for `keera login`, comes first: each is for
  // whoever holds the link, even in a browser that is signed in.
  const setup = location.hash.match(/^#passkey-setup=([A-Za-z0-9_-]+)$/);
  if (setup) return passkeySetupView(root, setup[1], boot);
  if (passkeySignInFlow() || passwordSignInFlow()) return signIn(root, boot);
  if (signUpFlow()) return signUp(root, boot);

  let me;
  try {
    me = await api.me();
  } catch (err) {
    if (err instanceof ApiError && err.status === 401) {
      return signIn(root, boot);
    }
    signinPage(
      root,
      banner("bad", err.message || "The control plane is unreachable."),
      h("button", { class: "btn", onClick: boot }, "Try again"),
    );
    return;
  }

  state.me = me;
  setCsrf(me.csrf, me.user_id);
  state.orgID = me.org_id || "";

  if (me.unrestricted) {
    try {
      state.orgs = (await api.orgs()).data || [];
    } catch {
      state.orgs = [];
    }
    const last = remembered("keera.org", { lasting: true }) || "";
    if (last && state.orgs.some((o) => o.id === last)) state.orgID = last;
    else if (!state.orgID && state.orgs.length === 1)
      state.orgID = state.orgs[0].id;
  }

  // Read before the shell is drawn, so the sidebar does not grow entries a
  // moment after it appears.
  await loadSetup();
  renderShell();
  await renderRoute();

  // A sign-in for Keera Chat, Keera Agents or `keera login` can fail in a
  // browser that is signed in here, which never shows the sign-in screen.
  if (new URLSearchParams(location.search).has("sign_in_error")) {
    toast("Sign-in failed: " + takeSignInError(), "bad");
    history.replaceState({}, "", location.pathname + location.hash);
  }
}

/** loadSetup reads the organisation's counts. A failure leaves them at zero,
 *  which hides the optional screens rather than breaking the panel. */
async function loadSetup() {
  try {
    state.setup = await api.setup(state.orgID);
  } catch {
    state.setup = {};
  }
  state.access = isAdmin({ state })
    ? null
    : await api.access().catch(() => null);
  markHome();
}

/** changeOrg shows another organisation. An operator only changes the view.
 *  Someone in several moves their session, and as their role changes with
 *  it, the whole panel starts again. */
let changing = false;
async function changeOrg(id) {
  if (changing) return;
  changing = true;
  try {
    if (state.me.unrestricted) {
      noteRecent(id);
      leaveDetail();
      await setOrg(id);
      await renderRoute();
    } else {
      await api.switchOrg(id);
      noteRecent(id);
      leaveDetail();
      await boot();
    }
  } catch (err) {
    toast(err.message || "Could not switch the organisation.", "bad");
  } finally {
    changing = false;
  }
}

/** leaveDetail goes back to the list before the organisation changes, as the
 *  detail belongs to the old one. */
function leaveDetail() {
  const { route } = matchRoute(visibleRoutes(), location.pathname);
  if (route.parent) history.replaceState({}, "", route.parent.path);
}

/** setOrg changes the organisation and redraws the sidebar. The caller then
 *  draws the screen. */
async function setOrg(id) {
  state.orgID = id;
  remember("keera.org", id || null, { lasting: true });
  await loadSetup();
  renderShell();
}

boot();
