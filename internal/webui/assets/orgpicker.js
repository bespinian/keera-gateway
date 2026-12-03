// The organisation switcher in the account menu. An operator views any
// organisation from one session. Someone in several moves their session
// instead, as their role differs in each. Both pick from the same list.

import {
  h,
  icon,
  icons,
  modal,
  num,
  plural,
  remember,
  remembered,
} from "./ui.js";

/** MENU_MAX is how many organisations the account menu lists in full. With
 *  more, it lists the ones used last and opens a searchable list for the
 *  rest. */
export const MENU_MAX = 6;
const RECENT_MAX = 3;
const RECENT_KEY = "keera.recent-orgs";

/** orgChoices is every organisation the reader can switch to, with the one
 *  in view marked current. It is empty when there is nothing to switch
 *  between. */
export function orgChoices(state) {
  const me = state.me || {};
  if (me.unrestricted) {
    const orgs = state.orgs || [];
    if (!orgs.length) return [];
    const current = state.orgID || "";
    return [
      { id: "", name: "All organisations", all: true },
      ...[...orgs]
        .sort((a, b) => a.name.localeCompare(b.name))
        .map((o) => ({ id: o.id, name: o.name })),
    ].map((o) => ({ ...o, current: o.id === current }));
  }
  const orgs = me.orgs || [];
  if (orgs.length < 2) return [];
  // The control plane sorts them by name. Invitations go last: they are a
  // choice to make, not a place to work.
  return [
    ...orgs.filter((o) => !o.invited),
    ...orgs.filter((o) => o.invited),
  ].map((o) => ({
    id: o.org_id,
    name: o.org_name,
    invited: !!o.invited,
    current: o.org_id === me.org_id,
  }));
}

/** orgCount is how many organisations choices hold, without the view of
 *  all of them. */
export function orgCount(choices) {
  return choices.filter((o) => !o.all).length;
}

/** menuOrgs is what the account menu shows of choices: all of them when
 *  they fit, or else the current one and the ones used last, with more set
 *  to say the rest are a search away. */
export function menuOrgs(choices, recent = []) {
  if (choices.length <= MENU_MAX) return { shown: choices, more: false };
  const byID = new Map(choices.map((o) => [o.id, o]));
  const current = choices.find((o) => o.current);
  const shown = current ? [current] : [];
  // An operator can always go back to all of them.
  const all = choices.find((o) => o.all);
  if (all && !all.current) shown.push(all);
  const fixed = shown.length;
  for (const id of recent) {
    if (shown.length - fixed >= RECENT_MAX) break;
    const o = byID.get(id);
    if (o && !shown.includes(o)) shown.push(o);
  }
  return { shown, more: true };
}

/** fold makes a name searchable: "zürich" is found by "zurich". */
function fold(s) {
  return String(s).normalize("NFD").replace(/\p{M}/gu, "").toLowerCase();
}

/** matchOrgs is the choices whose name holds q, in their order. */
export function matchOrgs(choices, q) {
  const want = fold(q.trim());
  if (!want) return choices;
  return choices.filter((o) => fold(o.name).includes(want));
}

/** recentOrgs is the organisations picked last, newest first. */
export function recentOrgs() {
  try {
    const ids = JSON.parse(remembered(RECENT_KEY, { lasting: true }) || "[]");
    return Array.isArray(ids) ? ids.filter((id) => typeof id === "string") : [];
  } catch {
    return [];
  }
}

/** noteRecent puts id first among the organisations picked last. "All
 *  organisations" is always in the menu, so it is not kept. */
export function noteRecent(id) {
  if (!id) return;
  const ids = [id, ...recentOrgs().filter((x) => x !== id)].slice(0, 10);
  remember(RECENT_KEY, JSON.stringify(ids), { lasting: true });
}

/** pickOrg opens a searchable list of choices and calls onPick with the id
 *  of the one picked. Typing filters, the arrow keys move, Enter picks. */
export function pickOrg(choices, onPick) {
  let shown = choices;
  let active = Math.max(
    0,
    choices.findIndex((o) => o.current),
  );
  let close = () => {};

  const listID = "org-list-" + Math.random().toString(36).slice(2, 8);
  const list = h("div", {
    class: "org-list",
    id: listID,
    role: "listbox",
    "aria-label": "Organisations",
  });
  const input = h("input", {
    class: "input",
    type: "search",
    placeholder: "Search organisations",
    "aria-label": "Search organisations",
    "aria-controls": listID,
    autocomplete: "off",
    spellcheck: "false",
    onInput: () => {
      shown = matchOrgs(choices, input.value);
      active = 0;
      draw();
    },
    onKeydown: (e) => {
      if (e.key === "ArrowDown" || e.key === "ArrowUp") {
        e.preventDefault();
        if (!shown.length) return;
        const step = e.key === "ArrowDown" ? 1 : -1;
        active = (active + step + shown.length) % shown.length;
        mark();
      } else if (e.key === "Enter") {
        e.preventDefault();
        if (shown[active]) pick(shown[active]);
      }
    },
  });

  function pick(o) {
    close();
    if (!o.current) onPick(o.id);
  }

  function draw() {
    if (!shown.length) {
      list.replaceChildren(
        h("div", { class: "org-list-none" }, "No organisation matches."),
      );
      input.removeAttribute("aria-activedescendant");
      return;
    }
    list.replaceChildren(
      ...shown.map((o, i) =>
        h(
          "div",
          {
            class: "org-option" + (o.all ? " org-option-all" : ""),
            id: `${listID}-${i}`,
            role: "option",
            "aria-selected": String(o.current),
            // A press would move focus out of the search box.
            onMousedown: (e) => e.preventDefault(),
            onClick: () => pick(o),
            onMousemove: () => {
              if (active !== i) {
                active = i;
                mark({ scroll: false });
              }
            },
          },
          // Laid out as the account menu's items, so the two lists match.
          icon(icons.orgs),
          h(
            "span",
            { class: "menu-label" },
            h("span", { class: "org-option-name" }, o.name),
            o.invited ? h("span", { class: "menu-hint" }, "Invitation") : null,
          ),
          o.current
            ? h("span", { class: "menu-check" }, icon(icons.check))
            : null,
        ),
      ),
    );
    mark();
  }

  // mark shows the active option, which the screen reader follows through
  // aria-activedescendant while focus stays in the search box.
  function mark({ scroll = true } = {}) {
    list.querySelectorAll(".org-option").forEach((el, i) => {
      el.classList.toggle("active", i === active);
      if (i === active) {
        input.setAttribute("aria-activedescendant", el.id);
        if (scroll) el.scrollIntoView({ block: "nearest" });
      }
    });
  }

  const count = orgCount(choices);
  close = modal({
    title: "Switch organisation",
    subtitle: `${num(count)} ${plural(count, "organisation")}`,
    body: h("div", { class: "org-picker" }, input, list),
  });
  draw();
  input.focus();
}
