// Control keys: an organisation's keys to the control API, for its own
// applications. Only administrators see this screen.

import { api } from "../api.js";
import {
  h,
  table,
  modal,
  confirm,
  toast,
  date,
  when,
  listHead,
  field,
  secretField,
  formModal,
  timeKey,
  icons,
  iconButton,
} from "../ui.js";
import {
  stateOf,
  statePill,
  renameKey,
  EXPIRIES,
  expirySelect,
} from "./keys.js";

// The wire names each role; the panel says what it may do.
const ROLES = [
  {
    value: "viewer",
    label: "View only",
    about: "Reads what an administrator reads, and changes nothing.",
  },
  {
    value: "member",
    label: "Member",
    about:
      "Does what a member does. It is nobody, so it sees no one's requests.",
  },
  {
    value: "admin",
    label: "Admin",
    about: "Does what an administrator does.",
  },
];

const roleLabel = (role) =>
  (ROLES.find((r) => r.value === role) || { label: role }).label;

export async function controlKeysView(ctx) {
  const res = await api.controlKeys(ctx.orgID);
  const keys = res.data || [];
  const live = keys.filter((k) => stateOf(k) === "active").length;
  ctx.setSubtitle(`${live} active of ${keys.length}`);

  const head = listHead(null, null, {
    label: "Create control key",
    onClick: () => createKey(ctx),
  });

  const rows = table(
    [
      {
        label: "Name",
        sortKey: (k) => k.name,
        cell: (k) =>
          h(
            "div",
            { class: "stack" },
            h("span", {}, k.name),
            h(
              "span",
              { class: "faint mono", style: { fontSize: "11px" } },
              k.prefix + "…",
            ),
          ),
      },
      {
        label: "Role",
        shrink: true,
        sortKey: (k) => roleLabel(k.role),
        cell: (k) => h("span", { class: "nowrap" }, roleLabel(k.role)),
      },
      {
        // Says whether revoking the key would break an application.
        label: "Last used",
        shrink: true,
        sortKey: (k) => timeKey(k.last_used_at),
        sortDir: "desc",
        cell: (k) =>
          k.last_used_at
            ? when(k.last_used_at)
            : h("span", { class: "faint nowrap" }, "Never"),
      },
      {
        label: "Expires",
        shrink: true,
        sortKey: (k) => timeKey(k.expires_at),
        cell: (k) =>
          k.expires_at
            ? when(k.expires_at)
            : h("span", { class: "faint" }, "Never"),
      },
      {
        label: "Created",
        shrink: true,
        sortKey: (k) => timeKey(k.created_at),
        sortDir: "desc",
        cell: (k) =>
          h(
            "span",
            { class: "muted nowrap small", title: k.created_by },
            date(k.created_at),
          ),
      },
      {
        label: "Status",
        shrink: true,
        sortKey: (k) => ({ active: 0, expired: 1, revoked: 2 })[stateOf(k)],
        cell: (k) => statePill(stateOf(k)),
      },
      {
        label: "",
        shrink: true,
        // Revoked keys can be renamed too: the audit log names them.
        cell: (k) => {
          const rename = iconButton(
            icons.pencil,
            "Rename this key",
            () =>
              renameKey(ctx, k, {
                rename: api.renameControlKey,
                done: "Control key renamed",
              }),
            { label: `Rename ${k.name}` },
          );
          if (stateOf(k) === "revoked") {
            return h("div", { class: "row-tight" }, rename);
          }
          return h(
            "div",
            { class: "row-tight" },
            rename,
            h(
              "button",
              {
                class: "btn btn-sm",
                title: "Replace this key with a new one",
                onClick: () => confirmRotate(ctx, k),
              },
              "Rotate",
            ),
            h(
              "button",
              {
                class: "btn btn-sm btn-danger",
                onClick: () => confirmRevoke(ctx, k),
              },
              "Revoke",
            ),
          );
        },
      },
    ],
    keys,
    {
      emptyTitle: "No control keys yet",
      emptyBody:
        "Create one for each application that manages this organisation, " +
        "such as a script that adds people or a tool that reads usage.",
      search: (k) => [k.name, k.prefix, roleLabel(k.role)].join(" "),
      searchLabel: "control keys",
      ctx,
      toggles: [
        { label: "Show revoked", hidden: (k) => stateOf(k) === "revoked" },
      ],
    },
  );

  // As under Filters: what a control key is, out of the way of the list.
  const note = h(
    "div",
    { class: "hint", style: { marginTop: "14px" } },
    "Your own applications send a control key to the control API, as ",
    h("code", {}, "Authorization: Bearer"),
    ". It belongs to the organisation, so it keeps working when whoever " +
      "created it leaves. It is not an API key: it never reaches the models. ",
    h(
      "a",
      {
        href: "https://docs.keera.ch/manage/control-keys/",
        target: "_blank",
        rel: "noopener",
      },
      "How to use one",
    ),
  );

  return h("div", {}, head, rows, note);
}

// Like an API key's: the old key stops at once. The docs say how to switch
// with no outage.
function confirmRotate(ctx, k) {
  confirm({
    title: `Rotate ${k.name}?`,
    body:
      `A new key replaces ${k.name}, with the same name, role and lifetime. ` +
      "The old key stops working at once, so update the application with " +
      "the new one.",
    confirmLabel: "Rotate",
    danger: true,
    onConfirm: async () => {
      const created = await api.rotateControlKey(k.id);
      showSecret(ctx, created, "Control key rotated");
    },
  });
}

function confirmRevoke(ctx, k) {
  confirm({
    title: `Revoke ${k.name}?`,
    body:
      `The application holding ${k.name} is refused from its next call. ` +
      "You cannot undo this." +
      (k.last_used_at ? "" : " This key has never been used."),
    confirmLabel: "Revoke",
    danger: true,
    onConfirm: async () => {
      await api.revokeControlKey(k.id);
      toast("Control key revoked", "good");
      ctx.reload();
    },
  });
}

function createKey(ctx) {
  const name = h("input", {
    class: "input",
    placeholder: "Billing sync",
    autofocus: true,
  });
  const role = h(
    "select",
    { class: "select" },
    ROLES.map((r) => h("option", { value: r.value }, r.label)),
  );
  const roleHint = h("div", { class: "hint" });
  const showRole = () => {
    roleHint.textContent = ROLES.find((r) => r.value === role.value).about;
  };
  role.addEventListener("change", showRole);
  showRole();
  // 90 days is the default, as on the server. "Never" sends never_expires.
  const expiry = expirySelect("2160h", { custom: false });
  formModal({
    title: "Create control key",
    body: h(
      "form",
      {},
      field(
        "Name",
        name,
        "The application that holds it. The audit log names the key by it.",
      ),
      field("Role", role, roleHint),
      field(
        "Expires",
        expiry,
        "A key that never expires works until it is revoked.",
      ),
    ),
    submitLabel: "Create key",
    submit: async (close) => {
      if (!name.value.trim()) {
        name.focus();
        return false;
      }
      const span = EXPIRIES.find((e) => e.value === expiry.value);
      const created = await api.createControlKey({
        org_id: ctx.orgID || ctx.state.me.org_id,
        name: name.value.trim(),
        role: role.value,
        ...(span.hours
          ? { expires_in_seconds: span.hours * 3600 }
          : { never_expires: true }),
      });
      close();
      showSecret(ctx, created);
    },
  });
}

// The only time the secret can be seen.
function showSecret(ctx, created, title = "Control key created") {
  modal({
    title,
    subtitle: "Shown only this once. It is not stored.",
    body: h(
      "div",
      {},
      field("The key", secretField(created.key, "The control key")),
      h(
        "p",
        { class: "muted" },
        "Put it in your application's secrets, and send it as ",
        h("code", {}, "Authorization: Bearer <key>"),
        ".",
      ),
    ),
    actions: (close) => [
      h(
        "button",
        {
          class: "btn btn-primary",
          onClick: () => {
            close();
            ctx.reload();
          },
        },
        "Done",
      ),
    ],
  });
}
