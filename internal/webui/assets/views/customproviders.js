// Custom providers: backends of the organisation's own, such as a vLLM
// server, beside the providers Keera Gateway knows. Its models name it as
// their provider, custom-<name>. With discovery on, it reads the backend's
// /models every minute, adds a model for each new entry, and turns off those
// no longer listed. Custom providers are listed, added and opened on the
// Providers screen.

import { api, path } from "../api.js";
import {
  h,
  icon,
  icons,
  pill,
  field,
  storedSecret,
  aliasProblem,
  plural,
  when,
  toast,
  formModal,
  link,
  locationName,
  capitalise,
} from "../ui.js";

// PREFIX starts every model's provider that names a custom provider.
const PREFIX = "custom-";

// names are the display names of the custom providers loaded last, so a
// provider column can name them without loading them again.
const names = new Map();

/** customProviders reads the organisation's custom providers. Like the
 *  built-in providers, they only name and fill in, so a screen works
 *  without them. */
export async function customProviders(orgID) {
  if (!orgID) return [];
  try {
    const list = (await api.customProviders(orgID)).data || [];
    for (const c of list) names.set(PREFIX + c.name, c.display_name || c.name);
    return list;
  } catch {
    return [];
  }
}

/** customName is the name people see for a model's provider when it is a
 *  custom one, or "" when it is not. */
export function customName(provider) {
  if (!isCustom(provider)) return "";
  return names.get(provider) || provider.slice(PREFIX.length);
}

/** providerOf is what a custom provider's models hold as their provider. */
export function providerOf(c) {
  return PREFIX + c.name;
}

export function isCustom(provider) {
  return String(provider || "").startsWith(PREFIX);
}

/** customMark is a custom provider's mark: a server, as it has no logo. It
 *  is sized as a provider's logo is. */
export function customMark() {
  const mark = icon(icons.server);
  mark.setAttribute("class", "provider-mark");
  return mark;
}

// fields are a custom provider's inputs. kind and location copy the model
// form's selects, so both offer the same choices.
function fields(c, { kind, location }) {
  const input = (value, props = {}) =>
    h("input", { class: "input", value: value || "", ...props });
  const f = {
    name: input(c.name, {
      class: "input mono",
      placeholder: "homelab",
      disabled: !!c.name,
    }),
    displayName: input(c.display_name, { placeholder: "Homelab" }),
    backend: input(c.backend, {
      class: "input mono",
      placeholder: "http://vllm.internal:8000/v1",
    }),
    kind: kind.cloneNode(true),
    location: location.cloneNode(true),
    apiKey: storedSecret(c.has_api_key, "sk-…", "key"),
    discover: h("input", { type: "checkbox", checked: !!c.discover }),
  };
  f.kind.value = c.kind || "chat";
  // A location the choices lack, such as one set with the CLI, is kept as an
  // option, so saving does not clear it.
  if (
    c.location &&
    ![...f.location.options].some((o) => o.value === c.location)
  )
    f.location.append(
      h("option", { value: c.location }, locationName(c.location)),
    );
  f.location.value = c.location || "";
  const kindField = field(
    "Kind",
    f.kind,
    "For a discovered model whose entry does not say which API it serves.",
  );
  const paintKind = () => (kindField.hidden = !f.discover.checked);
  f.discover.addEventListener("change", paintKind);
  paintKind();
  f.body = h(
    "div",
    {},
    h(
      "div",
      { class: "field-row" },
      field(
        "Name",
        f.name,
        `Its models' provider is ${PREFIX}<name>. It cannot be changed.`,
      ),
      field("Display name", f.displayName, "What people see, such as Homelab."),
    ),
    field(
      "Backend URL",
      f.backend,
      "The OpenAI-compatible URL its models are sent to.",
    ),
    field(
      "API key",
      f.apiKey.input,
      h(
        "span",
        {},
        "Sent to the backend, and given to each of its models. Stored " +
          "encrypted.",
        f.apiKey.remove,
      ),
    ),
    h(
      "div",
      { class: "field" },
      h("label", { class: "row-tight" }, f.discover, "Discover models"),
      h(
        "div",
        { class: "hint" },
        "Reads the backend's /models every minute. Each model it lists is " +
          "added and enabled, and turned off when it is no longer listed.",
      ),
    ),
    h(
      "div",
      { class: "field-row" },
      kindField,
      field("Location", f.location, "Where its models run. Clients see it."),
    ),
  );
  return f;
}

// put saves the custom provider the fields describe. With discovery on,
// saving reads the list, so its models exist once it answers.
async function put(orgID, f, existing) {
  const name = f.name.value.trim();
  const problem = existing ? "" : aliasProblem(name);
  if (problem) {
    f.name.focus();
    throw new Error(problem);
  }
  if (!f.backend.value.trim()) {
    f.backend.focus();
    throw new Error("Enter the backend URL.");
  }
  if (!existing) {
    const all = (await api.customProviders(orgID)).data || [];
    if (all.some((c) => c.name === name))
      throw new Error(
        `The custom provider ${name} already exists. Open it from its row ` +
          "instead.",
      );
  }
  const credential = f.apiKey.read();
  return api.putCustomProvider(orgID, name, {
    display_name: f.displayName.value.trim(),
    backend: f.backend.value.trim(),
    kind: f.kind.value,
    location: f.location.value,
    discover: f.discover.checked,
    ...(credential === undefined ? {} : { api_key: credential }),
  });
}

// said is what saving or reading found, for the toast.
function said(c) {
  if (!c.discover) return "Custom provider saved";
  if (c.error) return `The list could not be read: ${c.error}`;
  const skipped = (c.skipped || []).length;
  return skipped
    ? `List read. ${skipped} ${plural(skipped, "model was", "models were")} ` +
        "not added; open the custom provider to see why."
    : "List read";
}

/** addCustomProvider opens the form for a new custom provider. selects
 *  holds the kind and location selects whose choices it offers. */
export function addCustomProvider(ctx, orgID, selects) {
  const f = fields({ discover: true }, selects);
  formModal({
    wide: true,
    title: "Add provider",
    subtitle:
      "A backend of your own, such as a vLLM server, beside the built-in " +
      "providers",
    body: h("form", {}, f.body),
    submitLabel: "Add provider",
    done: said,
    ctx,
    submit: () => put(orgID, f, false),
  });
}

/** editCustomProvider opens a custom provider's form, with what discovery
 *  last found and its models. selects holds the kind and location selects
 *  whose choices it offers; models are the organisation's. */
export function editCustomProvider(ctx, orgID, c, selects, models) {
  const f = fields(c, selects);
  const status = h("div", { style: { marginBottom: "8px" } });
  const paint = (x) => {
    const skipped = x.skipped || [];
    // replaceChildren would show a null as text.
    status.replaceChildren(
      ...[
        h(
          "div",
          { class: "row-tight" },
          // A pill only when something is wrong or off; a read that worked
          // says enough with its time.
          !x.discover
            ? pill("Discovery off")
            : x.error
              ? pill("Read failed", "bad")
              : null,
          h("span", { class: "muted" }, "Updated:"),
          when(x.read_at, { none: "never", note: "last read" }),
          readNow,
        ),
        x.error ? h("div", { class: "hint" }, x.error) : null,
        skipped.length
          ? h(
              "details",
              {},
              h(
                "summary",
                {},
                `${skipped.length} ${plural(skipped.length, "model")} not added`,
              ),
              h(
                "div",
                { class: "hint" },
                "Add one by hand under an alias of your own.",
              ),
              h("ul", {}, ...skipped.map((s) => h("li", { class: "mono" }, s))),
            )
          : null,
      ].filter(Boolean),
    );
  };

  const readNow = h(
    "button",
    {
      class: "btn btn-sm",
      type: "button",
      title: c.discover
        ? "Update the list now, rather than within the minute"
        : "Turn on Discover models and save first",
      disabled: !c.discover,
      onClick: async () => {
        readNow.disabled = true;
        try {
          const x = await api.readCustomProvider(orgID, c.name);
          paint(x);
          toast(said(x), x.error ? "bad" : "good");
        } catch (err) {
          toast(err.message, "bad");
        }
        readNow.disabled = false;
      },
    },
    "Update now",
  );
  paint(c);

  // Its models as they were when the screen loaded; each opens its own page.
  // Discovery never deletes a model: one its backend stops listing is turned
  // off, so the status says which are in use now.
  const own = models.filter((m) => m.provider === providerOf(c));
  const modelStatus = (m) =>
    m.enabled
      ? pill("Enabled", "good")
      : m.unlisted_at
        ? h(
            "span",
            {
              title:
                "Its backend no longer lists it, so discovery turned it off. " +
                "It is turned on again when the backend lists it.",
            },
            pill("Unlisted", "warn"),
          )
        : pill("Disabled", "warn");
  // What the last read found sits under the heading, above what it added.
  const modelList = field(
    "Discovered models",
    h(
      "div",
      {},
      status,
      own.length
        ? h(
            "div",
            {
              class: "table-wrap",
              style: { border: "1px solid var(--border)", borderRadius: "8px" },
            },
            h(
              "table",
              {},
              h(
                "thead",
                {},
                h(
                  "tr",
                  {},
                  h("th", {}, "Model"),
                  h("th", {}, "Kind"),
                  h("th", {}, "Status"),
                ),
              ),
              h(
                "tbody",
                {},
                own.map((m) =>
                  h(
                    "tr",
                    {},
                    h(
                      "td",
                      {},
                      link(
                        ctx,
                        path`/models/${m.alias}`,
                        m.alias,
                        "This model's page",
                      ),
                    ),
                    h("td", {}, capitalise(m.kind || "chat")),
                    h("td", {}, modelStatus(m)),
                  ),
                ),
              ),
            ),
          )
        : h("span", { class: "muted" }, "None yet"),
    ),
  );

  formModal({
    wide: true,
    title: `Edit ${c.name}`,
    body: h("form", {}, f.body, modelList),
    submitLabel: "Save",
    done: said,
    ctx,
    submit: () => put(orgID, f, true),
  });
}

/** deleteWarning is what a custom provider's Delete says before it asks. */
export const deleteWarning =
  "Its models stay, as self-hosted models added by hand, and are no longer " +
  "turned off and on. To keep it but stop reading the list, turn Discover " +
  "models off instead.";
