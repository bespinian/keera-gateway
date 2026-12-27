// The sign-up screen, after a sign-in that matched no organisation. The
// person creates one, or joins one that added their address. Nothing is
// joined without asking: anyone who runs an organisation can add any address.

import { api, ApiError } from "../api.js";
import { h, replace, signinPage, showError, field, banner } from "../ui.js";
import { addressFields } from "../address.js";

export function signUpFlow() {
  return new URLSearchParams(location.search).get("sign_up") === "1";
}

export async function signUp(root, onSignedIn) {
  const card = signinPage(root);

  let info;
  try {
    info = await api.signupInfo();
  } catch (err) {
    card.append(
      banner(
        "bad",
        err instanceof ApiError ? err.message : "This sign-up cannot be read.",
      ),
      h(
        "a",
        {
          class: "btn",
          href: "/",
        },
        "Go to sign-in",
      ),
    );
    return;
  }

  const message = h("div");
  const fail = (err) =>
    showError(
      message,
      err instanceof ApiError ? err.message : "Something went wrong.",
    );
  const finish = async (body, button) => {
    replace(message);
    button.disabled = true;
    try {
      const res = await api.completeSignup(body);
      history.replaceState({}, "", res.redirect || "/");
      await onSignedIn();
    } catch (err) {
      fail(err);
      button.disabled = false;
    }
  };

  const invited = info.invited_org_name;
  const nameInput = h("input", {
    class: "input",
    id: "org-name",
    maxlength: 100,
    placeholder: "Your company or team",
    autocomplete: "organization",
  });
  // With payments on, receipts can carry the organisation's address.
  const address = info.payments ? addressFields() : null;
  const create = h(
    "button",
    {
      class: "btn" + (invited ? "" : " btn-primary"),
      type: "submit",
    },
    "Create organisation",
  );
  const createForm = h(
    "form",
    {
      onSubmit: (e) => {
        e.preventDefault();
        const name = nameInput.value.trim();
        if (!name) {
          showError(message, "Enter a name for your organisation.");
          nameInput.focus();
          return;
        }
        const body = { name };
        if (address) {
          try {
            body.billing_address = address.value();
          } catch (err) {
            showError(message, err.message);
            return;
          }
        }
        finish(body, create);
      },
    },
    field(
      "Name of your organisation",
      nameInput,
      "You become its administrator.",
    ),
    address
      ? h(
          "details",
          { class: "fold" },
          h("summary", {}, "Billing address"),
          h(
            "p",
            { class: "hint" },
            "Optional. Receipts for credit you buy are made out to it. " +
              "You can add it later under Settings.",
          ),
          address.el,
        )
      : null,
    h(
      "p",
      { class: "hint" },
      "By creating an organisation, you agree to the ",
      h(
        "a",
        {
          href: "https://keera.ch/en/terms",
          target: "_blank",
          rel: "noopener",
        },
        "terms of service",
      ),
      ".",
    ),
    create,
  );

  card.append(
    h("p", {}, "You signed in as ", h("strong", {}, info.email), "."),
    message,
  );
  if (invited) {
    const join = h(
      "button",
      {
        class: "btn btn-primary",
        onClick: () => finish({ join: true }, join),
      },
      "Join " + invited,
    );
    card.append(
      h("p", {}, invited + " has added your address."),
      h("div", { class: "signin-providers" }, join),
      h("div", { class: "divider" }, "or create your own"),
      createForm,
    );
  } else {
    card.append(
      h("p", {}, "There is no organisation for this address yet."),
      createForm,
      h(
        "div",
        { class: "signin-note" },
        "If your company already uses Keera, ask its administrator to add " +
          "you instead.",
      ),
    );
    nameInput.focus();
  }
}
