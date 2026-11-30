// Connect client: how to set up a coding agent with one of the reader's keys.
// It fills in the key's models, so what is copied works as is.

import { api, chatTargets } from "../api.js";
import {
  h,
  cliLink,
  icons,
  empty,
  emptyState,
  link,
  compact,
  isAdmin,
  toast,
  modeTiles,
  modal,
  clientMark,
  providerMark,
  code,
  remembered,
  remember,
  field,
} from "../ui.js";

// The control plane fills in the config blocks with the same code `keera
// connect` runs, so the panel and the CLI agree. See internal/connect.

// One fetch per page load.
let catalogue;

function loadClients() {
  if (!catalogue) {
    catalogue = api.connect().then(
      (res) =>
        (res.data || []).map((c) => ({
          ...c,
          path: c.path || null,
          holdsKey: String(c.template || "").includes("{{key}}"),
        })),
      (err) => {
        // Not cached, so a reload can try again.
        catalogue = null;
        throw err;
      },
    );
  }
  return catalogue;
}

/** The first of models becomes the default in every block. */
function renderFor(models) {
  return api.renderConnect(
    models.map((m) => ({
      alias: m.alias,
      name: m.display_name,
      max_context_tokens: m.max_context_tokens,
      backend_model: m.backend_model,
      provider: m.provider,
    })),
  );
}

/** A key from /v1/access carries its allowed models resolved. */
export function keyModels(targets, allowed) {
  return targets.filter((m) => (allowed || []).includes(m.alias));
}

/** usableKeys drops subscription keys: they work only from Claude Code
 *  signed in to a Claude plan. */
export function usableKeys(a) {
  return (a.keys || []).filter(
    (k) => k.state === "active" && k.kind !== "subscription",
  );
}

/** openConnectClient opens Connect client. Without a key to offer, it goes to
 *  My access, which says why. created is a
 *  key whose secret was just shown. It resolves to whether the dialog
 *  opened. */
export async function openConnectClient(ctx, button, created = null) {
  button.disabled = true;
  let catalogue, a;
  try {
    [catalogue, a] = await Promise.all([loadClients(), api.access()]);
  } catch (err) {
    toast(err.message, "bad");
    return false;
  } finally {
    button.disabled = false;
  }
  let keys = usableKeys(a);
  if (created) keys = keys.filter((k) => k.id === created.id);
  if (!keys.length || !catalogue.length) {
    // The secret dialog stays open: leaving it would lose the secret.
    if (created) {
      toast("This key can set up no client here.", "bad");
      return false;
    }
    if (!keys.length) ctx.navigate("/access");
    else toast("No client can be set up here.", "bad");
    return false;
  }
  return addClient(ctx, catalogue, keys, button, created && created.key);
}

/** addClient asks which client to set up, then shows its setup for one of
 *  the reader's keys. secret replaces the placeholder. It resolves to whether
 *  the dialog opened. */
async function addClient(ctx, catalogue, keys, button, secret = null) {
  // Every key is in the reader's organisation, so one read covers them all.
  button.disabled = true;
  let targets;
  try {
    targets = await chatTargets(keys[0].org_id);
  } catch (err) {
    toast(err.message, "bad");
    return false;
  } finally {
    button.disabled = false;
  }

  const last = remembered("keera.connect.key", { lasting: true });
  const state = {
    key: keys.find((k) => k.id === last) || keys[0],
    client: null,
    secret,
  };

  // Only what depends on the key or client is rebuilt, so the select keeps
  // its focus.
  const models = h("div", { class: "hint" });
  const steps = h("div");
  // Each key's blocks are read once. A slower, earlier answer does not
  // overwrite a later choice.
  const rendered = new Map();
  let drawing = 0;
  const redraw = async () => {
    const usable = keyModels(targets, state.key.allowed_models);
    models.replaceChildren(...modelList(usable));
    if (!usable.length) {
      steps.replaceChildren(noModel());
      return;
    }
    const turn = ++drawing;
    const id = state.key.id;
    if (!rendered.has(id)) rendered.set(id, renderFor(usable));
    let res;
    try {
      res = await rendered.get(id);
    } catch (err) {
      rendered.delete(id);
      if (turn === drawing) toast(err.message, "bad");
      return;
    }
    if (turn !== drawing) return;
    const block = (res.data || []).find(
      (b) => b.client === state.client.client,
    );
    steps.replaceChildren(
      block ? instructions(ctx, state, block, res.placeholder) : "",
    );
  };

  const keySelect = h(
    "select",
    {
      class: "select",
      onChange: (e) => {
        state.key = keys.find((k) => k.id === e.target.value) || keys[0];
        remember("keera.connect.key", state.key.id, { lasting: true });
        redraw();
      },
    },
    keys.map((k) =>
      h(
        "option",
        { value: k.id, selected: k.id === state.key.id },
        k.name || k.prefix,
      ),
    ),
  );

  // The key is the only choice after the client: the models follow from it.
  const setup = h(
    "div",
    { hidden: true },
    field("API key", keySelect, null, models),
    steps,
  );

  const picker = modeTiles(
    catalogue.map((c) => ({
      value: c.client,
      icon: icons.terminal,
      mark: clientMarks[c.client],
      name: c.label,
      what: c.about,
    })),
    null,
    (value) => {
      state.client = catalogue.find((c) => c.client === value);
      setup.hidden = false;
      redraw();
      picker.change.focus();
    },
  );

  modal({
    wide: true,
    title: "Connect client",
    subtitle:
      "Choose a client, then copy its setup. It sets up every model " +
      "your key can use.",
    body: h(
      "div",
      {},
      h(
        "div",
        { class: "field" },
        h("label", {}, "Client"),
        picker.tiles,
        picker.chosenRow,
      ),
      setup,
    ),
  });
  picker.tiles.firstChild.focus();
  return true;
}

const clientMarks = {
  "claude-code": () => providerMark("anthropic"),
  codex: () => providerMark("openai"),
  opencode: () => clientMark("opencode"),
  pi: () => clientMark("pi"),
  python: () => clientMark("python"),
};

function modelList(models) {
  if (!models.length) return [];
  return [
    "This key can use ",
    ...models.flatMap((m, i) => [
      i ? ", " : "",
      h("code", {}, m.alias),
      m.router
        ? " (router)"
        : m.max_context_tokens
          ? ` (${compact(m.max_context_tokens)} context)`
          : "",
    ]),
    ". The first is the default.",
  ];
}

export function noKey(ctx, a) {
  if (a.anonymous || (a.operator_key && !(a.keys || []).length)) {
    return emptyState(
      "You signed in with the operator key",
      "It is not a person, so it has no API keys, project or budget. Sign " +
        "in with your identity provider to see yours.",
    );
  }
  // A key without a user works, but nothing links it to the reader.
  const unlinked =
    "A key you already have may not be linked to you. It still works, but " +
    "it does not show here.";
  return emptyState(
    "You have no active API key",
    isAdmin(ctx)
      ? h(
          "span",
          {},
          "Issue one on ",
          link(ctx, "/keys", "API keys"),
          ". " + unlinked,
        )
      : "Ask an administrator for a key in your name. " + unlinked,
  );
}

export function noModel() {
  return empty(
    "This key can use no chat model",
    "Its guardrails allow no model that serves chat. Choose another key, or " +
      "ask an administrator.",
  );
}

function instructions(ctx, state, block, placeholder) {
  const { client, key, secret } = state;
  // Once the secret is gone, a block shows the key's prefix. It sits in a
  // JSON or TOML string.
  const shown = JSON.stringify(secret || `${key.prefix}…`).slice(1, -1);
  const config = block.config.replaceAll(placeholder, shown);
  const rotate = [
    "It was shown only once, when it was activated. If you no longer have it, " +
      "rotate it under ",
    link(ctx, "/keys", "API keys"),
    ".",
  ];

  return h(
    "div",
    { class: "steps" },
    step(
      1,
      "Set your key",
      client.holdsKey
        ? h(
            "p",
            { class: "muted" },
            "The settings below hold the key ",
            h("strong", {}, key.name),
            ". ",
            secret
              ? "It is filled in, and this is the only time it is shown."
              : [
                  "Put it in place of ",
                  h("code", {}, `${key.prefix}…`),
                  ". ",
                  ...rotate,
                ],
          )
        : secret
          ? h(
              "div",
              {},
              h(
                "p",
                { class: "muted" },
                "Add the key ",
                h("strong", {}, key.name),
                " to your shell profile. This is the only time it is shown.",
              ),
              code(`export KEERA_API_KEY=${secret}`),
            )
          : h(
              "div",
              {},
              h(
                "p",
                { class: "muted" },
                "Add the key ",
                h("strong", {}, key.name),
                " to your shell profile. ",
                ...rotate,
              ),
              code(`export KEERA_API_KEY=${key.prefix}…`),
            ),
    ),

    step(
      2,
      client.path ? "Configure " + client.label : "Point it at the gateway",
      h(
        "div",
        {},
        h(
          "p",
          { class: "muted" },
          client.path
            ? [
                "Save this as ",
                h("code", {}, client.path),
                // A path outside the home directory is a new file, with
                // nothing to merge into.
                client.path.startsWith("~/")
                  ? ". If the file exists, merge these settings into it " +
                    "instead of replacing it."
                  : ".",
              ]
            : "Run this in a shell.",
        ),
        code(config),
        client.note
          ? h(
              "p",
              { class: "muted" },
              prose(client.note),
              // `keera connect` prints the same note, so the link to install
              // the command is added here and not to the note.
              client.note.includes("`keera ") ? [" ", cliLink(), "."] : null,
            )
          : null,
      ),
    ),

    step(3, "Run it", h("p", { class: "muted" }, prose(block.run))),
  );
}

function step(n, title, body) {
  return h(
    "div",
    { class: "step" },
    h("div", { class: "step-n" }, String(n)),
    h(
      "div",
      { class: "step-body" },
      h("h2", { style: { marginBottom: "6px" } }, title),
      body,
    ),
  );
}

// A span in backticks is shown as code.
function prose(text) {
  return String(text || "")
    .split("`")
    .map((part, i) => (i % 2 ? h("code", {}, part) : part));
}
