// Requests: the log of every request, not only the failures, because "my
// agent's calls never arrived" is answered by the rows that worked.
//
// The screen is only the shared log section, so its counts match a project's
// or key's page. An admin reads the whole organisation's log, a member only
// their own keys'.

import { h, currentRange, rangePicker, rangeOf } from "../ui.js";
import { requestLog } from "./requestlog.js";
import { readNarrowing } from "./logfilters.js";

export async function requestsView(ctx) {
  // A link such as Keera Chat's, /requests?request_id=<id>, opens one request.
  const asked = new URLSearchParams(location.search).get("request_id");
  if (asked) history.replaceState({}, "", location.pathname);
  const since = currentRange();
  ctx.setSubtitle(rangeOf(since)?.long || "");

  const log = await requestLog(ctx, {
    win: { since },
    filters: true,
    // People open this screen to see what is happening now.
    live: true,
    title: "",
    trail: rangePicker(ctx, { since }),
    open: asked,
  });
  // The section is made to sit under a chart. Here it is the screen.
  log.style.marginTop = "0";

  const tip = advice(readNarrowing(ctx).status);
  return h(
    "div",
    {},
    log,
    tip && h("div", { class: "hint", style: { marginTop: "16px" } }, tip),
  );
}

// advice says what to do next, by the class of the status filtered to.
function advice(status) {
  switch ((status || "").charAt(0)) {
    case "2":
      return (
        "Forwarded and answered. Look for slow first tokens, or keys that " +
        "spend more than expected. An Interrupted row stopped mid-stream, " +
        "usually because the client ended it. That needs no action."
      );
    case "5":
      return (
        "The backend did not answer, or no backend was available. Each row " +
        "shows the message. If only one model fails, check its backends."
      );
    case "4":
      return (
        "Usually a guardrail refused it: raise the budget or rate limit on " +
        "the project or key, or tell the developer which model to use. For " +
        "a 400 or 413, each row says what was wrong."
      );
    default:
      return null;
  }
}
