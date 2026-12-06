import { api } from "../api.js";
import {
  h,
  link,
  dotPill,
  chartWindow,
  isAdmin,
  banner,
  windowLabel,
  card,
  listHead,
} from "../ui.js";
import { barList } from "../chart.js";
import { overviewTiles, trafficCard } from "./detail.js";
import { firstRun, firstRunDue, memberRun, memberRunDue } from "./firstrun.js";
import { openFailed } from "./logfilters.js";
import { orgNameOf } from "./orgs.js";

// catalogue is the hosted providers, for the getting-started overview.
function catalogue() {
  return api
    .providers()
    .then((r) => r.data || [])
    .catch(() => []);
}

export async function dashboardView(ctx) {
  const { win, picker, onZoom } = chartWindow(ctx);
  // Asked for beside the checks below when the counts the panel already holds
  // say the dashboard shows. Otherwise it waits for them, as the guide that
  // replaces it can come with plenty of traffic, which is costly to count.
  const early =
    !firstRunDue(ctx, ctx.state.setup) && !memberRunDue(ctx, ctx.state.access);
  const overview = early ? api.overview(ctx.orgID, win) : null;
  overview?.catch(() => {});

  // A dashboard of zeroes helps nobody, so the checklist replaces it at first.
  if (isAdmin(ctx)) {
    const setup = await api.setup(ctx.orgID).catch(() => null);
    // The sidebar names this screen from these counts.
    if (setup) ctx.setSetup(setup);
    if (firstRunDue(ctx, setup)) {
      ctx.setTitle("Getting started");
      const askCredit =
        ctx.state.me.payments && ctx.orgID && !setup.credits && !setup.invoiced;
      const [credit, providers] = await Promise.all([
        askCredit ? api.creditAccount(ctx.orgID).catch(() => null) : null,
        catalogue(),
      ]);
      return firstRun(ctx, setup, credit, providers);
    }
  } else {
    // A member's guide follows their own keys, not the organisation's.
    const access = await api.access().catch(() => null);
    if (access) ctx.setAccess(access);
    if (memberRunDue(ctx, access)) {
      ctx.setTitle("Getting started");
      return memberRun(ctx, access, await catalogue());
    }
  }
  ctx.setTitle("Dashboard");

  const res = await (overview || api.overview(ctx.orgID, win));
  const o = res.overview;
  const names = res.project_names || {};

  ctx.setSubtitle(windowLabel(win));

  const header = listHead(null, [picker]);

  const panels = h(
    "div",
    { class: "grid grid-2", style: { marginTop: "16px" } },
    card(
      "Projects by cost",
      barList(o.top_projects, {
        label: (r) => names[r.group] || (r.group ? r.group : "No project"),
        value: (r) => r.cost_micros,
        cost: true,
      }),
      {
        tools: link(ctx, "/projects", "All projects"),
      },
    ),
    card(
      "Models by tokens",
      barList(o.top_models, {
        // Across organisations, two can have a model of the same alias.
        label: (r) =>
          r.org_id ? `${r.group} · ${orgNameOf(ctx, r.org_id)}` : r.group,
        value: (r) => r.input_tokens + r.output_tokens,
        colorIndex: 1,
      }),
      {
        tools: link(ctx, "/usage", "Usage report"),
      },
    ),
  );

  const wrap = h(
    "div",
    {},
    header,
    overviewTiles(o),
    trafficCard(o, {
      failure: (text) => failureLink(ctx, text),
      onZoom,
    }),
    panels,
  );

  // A quiet span zoomed into is no sign the gateway is unused.
  if (o.requests === 0 && !win.from) {
    wrap.prepend(
      banner(
        "info",
        isAdmin(ctx)
          ? [
              "No traffic in this period yet. Issue a key under ",
              link(ctx, "/keys", "API keys"),
              " and point a client at the gateway to see it here.",
            ]
          : "No traffic in this period yet. Point a client at the gateway " +
              "with your key to see it here.",
      ),
    );
  }
  return wrap;
}

// A member gets a plain pill: their request log holds only their own keys'
// requests, so it would not match the count. A link, so it can open in a new
// tab.
function failureLink(ctx, text) {
  if (!isAdmin(ctx)) return dotPill(text, "bad");
  return dotPill(text, "bad", "a", {
    href: "/requests",
    title: "Show the failed requests",
    onClick: (e) => {
      e.preventDefault();
      openFailed();
      ctx.navigate("/requests");
    },
  });
}
