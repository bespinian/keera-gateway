// Unit tests for the organisation switcher's choices, run with
// `make check-js`.

import { test } from "node:test";
import assert from "node:assert/strict";

import {
  MENU_MAX,
  orgChoices,
  menuOrgs,
  matchOrgs,
} from "../assets/orgpicker.js";

function operator(names, orgID = "") {
  return {
    me: { unrestricted: true },
    orgs: names.map((name, i) => ({ id: `org_${i}`, name })),
    orgID,
  };
}

test("an operator chooses from all organisations, by name, after the view of all", () => {
  const choices = orgChoices(operator(["Zeta", "alpha", "Beta"], "org_2"));
  assert.deepEqual(
    choices.map((o) => [o.name, o.current]),
    [
      ["All organisations", false],
      ["alpha", false],
      ["Beta", true],
      ["Zeta", false],
    ],
  );
});

test("an operator with no organisation has nothing to choose", () => {
  assert.deepEqual(orgChoices(operator([])), []);
});

test("someone in several organisations sees invitations last", () => {
  const choices = orgChoices({
    me: {
      org_id: "org_b",
      orgs: [
        { org_id: "org_a", org_name: "Acme", invited: true },
        { org_id: "org_b", org_name: "Bern" },
        { org_id: "org_c", org_name: "Chur" },
      ],
    },
  });
  assert.deepEqual(
    choices.map((o) => [o.id, o.current, o.invited]),
    [
      ["org_b", true, false],
      ["org_c", false, false],
      ["org_a", false, true],
    ],
  );
});

test("someone in one organisation has nothing to choose", () => {
  const me = { org_id: "org_a", orgs: [{ org_id: "org_a", org_name: "A" }] };
  assert.deepEqual(orgChoices({ me }), []);
  assert.deepEqual(orgChoices({ me: { org_id: "org_a" } }), []);
});

test("a few organisations all fit in the menu", () => {
  const choices = orgChoices(operator(["A", "B", "C"]));
  assert.deepEqual(menuOrgs(choices, ["org_2"]), {
    shown: choices,
    more: false,
  });
});

test("many organisations show the current one, all of them, and three used last", () => {
  const names = Array.from({ length: 200 }, (_, i) => `Org ${i}`);
  const choices = orgChoices(operator(names, "org_5"));
  assert.ok(choices.length > MENU_MAX);
  const { shown, more } = menuOrgs(choices, [
    "org_5", // current, already first
    "org_gone", // left since
    "org_9",
    "org_1",
    "org_7",
    "org_3",
  ]);
  assert.equal(more, true);
  assert.deepEqual(
    shown.map((o) => o.id),
    ["org_5", "", "org_9", "org_1", "org_7"],
  );

  // Viewing all of them, the three used last follow.
  const atAll = orgChoices(operator(names, ""));
  assert.deepEqual(
    menuOrgs(atAll, ["org_9", "org_1", "org_7", "org_3"]).shown.map(
      (o) => o.id,
    ),
    ["", "org_9", "org_1", "org_7"],
  );
});

test("the search ignores case and accents", () => {
  const choices = orgChoices(operator(["Stadt Zürich", "Bern", "ZUG AG"]));
  assert.deepEqual(
    matchOrgs(choices, " zu").map((o) => o.name),
    ["Stadt Zürich", "ZUG AG"],
  );
  assert.equal(matchOrgs(choices, "").length, choices.length);
  assert.deepEqual(matchOrgs(choices, "nothing"), []);
});
