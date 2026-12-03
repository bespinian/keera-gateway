package cli

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/bespinian/keera-gateway/internal/authn"
	"github.com/bespinian/keera-gateway/internal/id"
	"github.com/bespinian/keera-gateway/internal/store"
)

type controlKeyRun struct {
	*cmdRun
	role    string
	expires string
	name    string
	all     bool
}

func controlKeyCmd(ctx context.Context, args []string) error {
	r := &controlKeyRun{cmdRun: newCmdRun("control-key", args)}
	fs := r.fs
	fs.StringVar(&r.role, "role", "",
		"what the key may do: admin, member or viewer, which only reads (required)")
	fs.StringVar(&r.expires, "expires", "",
		"how long the key lasts, such as 30d, its last day, such as 2026-12-31, or never "+
			"(default: 90 days)")
	r.reword("rotate", "expires", "how long the new key lasts, such as 30d, its last day, "+
		"such as 2026-12-31, or never (default: as long as the old key was given)")
	fs.StringVar(&r.name, "name", "", "the key's new name, saying which application holds it")
	r.reword("rotate", "name", "a new name for the new key (default: the old key's)")
	fs.BoolVar(&r.all, "all", false, "include revoked keys")
	if done, err := r.parse(); done {
		return err
	}
	switch r.verb {
	case "create":
		return r.create(ctx)
	case "revoke":
		return r.revoke(ctx)
	case "set":
		return r.set(ctx)
	case "rotate":
		return r.rotate(ctx)
	default:
		return r.list(ctx)
	}
}

func (r *controlKeyRun) create(ctx context.Context) error {
	name := strings.TrimSpace(r.fs.Arg(0))
	if name == "" {
		return errors.New("name the key after the application that holds it, such as: " +
			"keera control-key create \"billing sync\" --role viewer")
	}
	// Asked for, not defaulted: the role is what the key can do to the
	// organisation.
	switch {
	case r.role == "":
		return errors.New("--role is required: admin, member or viewer " +
			"(see: keera help control-key create)")
	case !authn.KeyRole(r.role).Valid():
		return fmt.Errorf("--role takes admin, member or viewer, not %q "+
			"(see: keera help control-key create)", r.role)
	}
	orgID, err := resolveOrg(ctx, r.c, r.org)
	if err != nil {
		return err
	}
	// The control API gives a key with no lifetime its default.
	req, err := r.lifetime()
	if err != nil {
		return err
	}
	req["org_id"], req["name"], req["role"] = orgID, name, r.role
	var created struct {
		store.ControlKey
		Key string `json:"key"`
	}
	if err := r.c.do(ctx, "POST", "/v1/control-keys", req, &created); err != nil {
		return err
	}
	if r.asJSON {
		return out(true, created, nil)
	}
	handOver(created.Key, fmt.Sprintf("control key %s (%s) created for %s, %s.",
		created.ID, created.Role, orgID, lastsUntil(created.ExpiresAt)),
		"Your application sends it as 'Authorization: Bearer <key>' to the control API.")
	return nil
}

func lastsUntil(t *time.Time) string {
	return dayOr(t, "with no expiry", "until ")
}

// dayOr is the day t falls on after said, or none when there is no t.
func dayOr(t *time.Time, none, said string) string {
	if t == nil {
		return none
	}
	return said + t.Local().Format(time.DateOnly)
}

func (r *controlKeyRun) list(ctx context.Context) error {
	orgID, err := resolveOrg(ctx, r.c, r.org)
	if err != nil {
		return err
	}
	keys, err := list[store.ControlKey](ctx, r.c, inOrg("/v1/control-keys", orgID))
	if err != nil {
		return err
	}
	if !r.all {
		keys = slices.DeleteFunc(keys, func(k store.ControlKey) bool { return k.RevokedAt != nil })
	}
	return out(r.asJSON, keys, func(w *table) {
		if len(keys) == 0 {
			printNone(w, "control keys", "keera control-key create <name> --role <role>")
			return
		}
		w.header("ID\tNAME\tPREFIX\tROLE\tSTATE\tEXPIRES\tLAST USED\tCREATED BY")
		now := time.Now()
		for _, k := range keys {
			_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
				k.ID, k.Name, k.Prefix+"…", k.Role, statusWord(k.State(now)),
				statusWord(dayOr(k.ExpiresAt, "never", "")),
				statusWord(dayOr(k.LastUsedAt, "never", "")), k.CreatedBy)
		}
	})
}

func (r *controlKeyRun) set(ctx context.Context) error {
	name := strings.TrimSpace(r.name)
	if name == "" {
		return errors.New("--name is empty; a control key's name says which application holds it")
	}
	// Revoked keys can be renamed too, so every key is a candidate.
	k, err := findNamed(ctx, r.c, r.org, r.fs.Arg(0), "/v1/control-keys", "control key",
		"control-key", func(k store.ControlKey) (string, string) { return k.ID, k.Name })
	if err != nil {
		return err
	}
	return doOut(ctx, r.c, "PATCH", "/v1/control-keys/"+url.PathEscape(k.ID),
		map[string]string{"name": name}, r.asJSON, func(w *table, renamed keyRef) {
			_, _ = fmt.Fprintf(w, "%s\t%s\n", renamed.ID, renamed.Name)
		})
}

// lifetime is --expires as the control API takes it, or an empty body for
// its default.
func (r *controlKeyRun) lifetime() (map[string]any, error) {
	switch r.expires {
	case "":
		return map[string]any{}, nil
	case "never":
		return map[string]any{"never_expires": true}, nil
	}
	field, v, err := expiryField(r.expires)
	if err != nil {
		return nil, err
	}
	return map[string]any{field: v}, nil
}

func (r *controlKeyRun) rotate(ctx context.Context) error {
	// Checked before the prompt.
	req, err := r.lifetime()
	if err != nil {
		return err
	}
	if name := strings.TrimSpace(r.name); name != "" {
		req["name"] = name
	}
	old, err := r.findLive(ctx)
	if err != nil {
		return err
	}
	if !r.yes {
		// What the new key keeps, once --name and --expires have had their say.
		_, renamed := req["name"]
		same := "role"
		switch {
		case !renamed && r.expires == "":
			same = "name, role and lifetime"
		case !renamed:
			same = "name and role"
		case r.expires == "":
			same = "role and lifetime"
		}
		if err := confirm(fmt.Sprintf("Rotating %s (%s):", old.Name, old.ID), []string{
			"  a new key with the same " + same + " is printed once",
			"  the old key is revoked at once: the application holding it is refused " +
				"from its next call",
			"To switch with no outage instead, create a new key, put it in the " +
				"application, then revoke the old one.",
		}, "name", old.Name, "nothing was rotated"); err != nil {
			return err
		}
	}
	var created struct {
		store.ControlKey
		Key           string `json:"key"`
		ReplacedKeyID string `json:"replaced_key_id"`
	}
	if err := r.c.do(ctx, "POST", "/v1/control-keys/"+url.PathEscape(old.ID)+"/rotate",
		req, &created); err != nil {
		return err
	}
	if r.asJSON {
		return out(true, created, nil)
	}
	handOver(created.Key, fmt.Sprintf("control key %s replaces %s (%s), %s.",
		created.ID, old.ID, created.Name, lastsUntil(created.ExpiresAt)), nextReplace)
	return nil
}

// findLive finds a working key by its id or name.
func (r *controlKeyRun) findLive(ctx context.Context) (store.ControlKey, error) {
	orgID, err := resolveOrg(ctx, r.c, r.org)
	if err != nil {
		return store.ControlKey{}, err
	}
	keys, err := list[store.ControlKey](ctx, r.c, inOrg("/v1/control-keys", orgID))
	if err != nil {
		return store.ControlKey{}, err
	}
	// Only working keys are matched, as for API keys: rotation leaves the old
	// key revoked under the same name.
	live := slices.DeleteFunc(keys, func(k store.ControlKey) bool { return k.RevokedAt != nil })
	k, err := pickOne(live, r.fs.Arg(0), "control key", "control-key list",
		func(k store.ControlKey) (string, string) { return k.ID, k.Name })
	if errors.Is(err, errNotFound) {
		return k, notFound("working control key", r.fs.Arg(0), orgID, "control-key")
	}
	return k, err
}

func (r *controlKeyRun) revoke(ctx context.Context) error {
	// --yes with an id needs no lookup, as for 'keera key revoke'.
	target := r.fs.Arg(0)
	if !r.yes || !id.HasPrefix(target, "ckey") {
		k, err := r.findLive(ctx)
		if err != nil {
			return err
		}
		target = k.ID
		if !r.yes {
			if err := confirm(fmt.Sprintf("Revoking %s (%s):", k.Name, k.ID), []string{
				"  the application holding it is refused from its next call",
				"  nothing can print it again, so it cannot be put back",
				dayOr(k.LastUsedAt, "  it has never been used", "  it was last used "),
			}, "name", k.Name, "nothing was revoked"); err != nil {
				return err
			}
		}
	}
	return doOut(ctx, r.c, "DELETE", "/v1/control-keys/"+url.PathEscape(target), nil, r.asJSON,
		func(w *table, gone keyRef) {
			_, _ = fmt.Fprintf(w, "revoked\t%s\n", gone.ID)
		})
}
