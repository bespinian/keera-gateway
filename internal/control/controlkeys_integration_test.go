package control

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bespinian/keera-gateway/internal/authn"
	"github.com/bespinian/keera-gateway/internal/store"
)

type createdControlKey struct {
	store.ControlKey
	Key string `json:"key"`
}

// controlKeyGateway is twoTenants behind a whole control server, with a
// command-line token for Carol, org_a's administrator, and Alice, a member.
type controlKeyGateway struct {
	agentsGateway
	carol, alice string
}

func newControlKeyGateway(t *testing.T) controlKeyGateway {
	t.Helper()
	tn := twoTenants(t)
	srv := New(tn.srv.st, tn.srv.reg, nil, nil, Options{OperatorKey: testOperatorKey},
		slog.New(slog.DiscardHandler))
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	g := controlKeyGateway{agentsGateway: agentsGateway{t: t, st: tn.srv.st, ctx: tn.ctx, url: ts.URL}}
	token := func(userID string) string {
		tok, hash := authn.NewCLIToken()
		if err := g.st.CreateCLIToken(g.ctx, hash, userID, time.Now().Add(time.Hour), nil); err != nil {
			t.Fatal(err)
		}
		return tok
	}
	g.carol, g.alice = token("user_carol"), token("user_alice")
	return g
}

// create has Carol create a key, and fails the test unless it is created.
func (g controlKeyGateway) create(body string) createdControlKey {
	g.t.Helper()
	var k createdControlKey
	if code, raw := g.send(g.carol, "POST", "/v1/control-keys", body, &k); code != http.StatusCreated {
		g.t.Fatalf("creating a control key with %s = %d %s", body, code, raw)
	}
	return k
}

func TestAControlKeyActsForItsOrganisation(t *testing.T) {
	g := newControlKeyGateway(t)
	k := g.create(`{"name":"billing sync","role":"admin"}`)
	if !strings.HasPrefix(k.Key, authn.ControlKeyPrefix) || !strings.HasPrefix(k.Key, k.Prefix) {
		t.Fatalf("key %q with prefix %q", k.Key, k.Prefix)
	}
	if k.OrgID != "org_a" || k.CreatedBy != "carol@example.ch" {
		t.Errorf("key in %s created by %q, want org_a and carol", k.OrgID, k.CreatedBy)
	}
	// Nobody chose a lifetime, so it gets the default.
	if k.ExpiresAt == nil || time.Until(*k.ExpiresAt) < authn.ControlKeyLife-time.Minute {
		t.Errorf("expires_at = %v, want about %v from now", k.ExpiresAt, authn.ControlKeyLife)
	}

	var me map[string]any
	if code, raw := g.send(k.Key, "GET", "/v1/me", "", &me); code != http.StatusOK {
		t.Fatalf("/v1/me with the key = %d %s", code, raw)
	}
	if me["via"] != "control_key" || me["role"] != "admin" || me["org_id"] != "org_a" ||
		me["can_admin_org"] != true {
		t.Errorf("/v1/me = %v", me)
	}

	if code, raw := g.send(k.Key, "POST", "/v1/projects", `{"name":"synced"}`, nil); code != http.StatusCreated {
		t.Errorf("an admin key creating a project = %d %s", code, raw)
	}
	// It is the organisation's key: it stays out of other organisations.
	if code, raw := g.send(k.Key, "GET", "/v1/projects?org_id=org_b", "", nil); code != http.StatusForbidden {
		t.Errorf("listing org_b's projects = %d %s, want 403", code, raw)
	}

	var audit struct {
		Data []store.AuditEntry `json:"data"`
	}
	if code, raw := g.send(k.Key, "GET", "/v1/audit", "", &audit); code != http.StatusOK {
		t.Fatalf("reading the audit log = %d %s", code, raw)
	}
	want := "control key billing sync (" + k.ID + ")"
	found := false
	for _, e := range audit.Data {
		found = found || (e.Action == "project.create" && e.Actor == want)
	}
	if !found {
		t.Errorf("no project.create by %q in %+v", want, audit.Data)
	}

	// Control keys are managed by people, so a leaked key cannot make more.
	if code, raw := g.send(k.Key, "POST", "/v1/control-keys",
		`{"name":"another","role":"admin"}`, nil); code != http.StatusForbidden {
		t.Errorf("a key creating a key = %d %s, want 403", code, raw)
	}
	if code, raw := g.send(k.Key, "DELETE", "/v1/control-keys/"+k.ID, "", nil); code != http.StatusForbidden {
		t.Errorf("a key revoking a key = %d %s, want 403", code, raw)
	}
	// Nor rename itself, which would change how the audit log names it.
	if code, raw := g.send(k.Key, "PATCH", "/v1/control-keys/"+k.ID,
		`{"name":"someone else"}`, nil); code != http.StatusForbidden {
		t.Errorf("a key renaming itself = %d %s, want 403", code, raw)
	}

	if code, raw := g.send(g.carol, "PATCH", "/v1/control-keys/"+k.ID, `{"name":" "}`, nil); code != http.StatusBadRequest {
		t.Errorf("renaming to nothing = %d %s, want 400", code, raw)
	}
	if code, raw := g.send(g.carol, "PATCH", "/v1/control-keys/"+k.ID,
		`{"name":"ledger sync"}`, nil); code != http.StatusOK {
		t.Fatalf("renaming = %d %s", code, raw)
	}
	if code, raw := g.send(k.Key, "POST", "/v1/projects", `{"name":"renamed"}`, nil); code != http.StatusCreated {
		t.Fatalf("an admin key creating a project after its rename = %d %s", code, raw)
	}
	audit.Data = nil
	if code, raw := g.send(k.Key, "GET", "/v1/audit", "", &audit); code != http.StatusOK {
		t.Fatalf("reading the audit log = %d %s", code, raw)
	}
	renamed := "control key ledger sync (" + k.ID + ")"
	seen := map[string]bool{}
	for _, e := range audit.Data {
		if e.Action == "project.create" {
			seen[e.Actor] = true
		}
	}
	if !seen[want] || !seen[renamed] {
		t.Errorf("project.create actors = %v, want both %q and %q", seen, want, renamed)
	}

	var listed struct {
		Data []store.ControlKey `json:"data"`
	}
	if code, raw := g.send(g.carol, "GET", "/v1/control-keys", "", &listed); code != http.StatusOK {
		t.Fatalf("listing control keys = %d %s", code, raw)
	}
	if len(listed.Data) != 1 || listed.Data[0].LastUsedAt == nil {
		t.Errorf("listed %+v, want the one key with its last use", listed.Data)
	}
	if strings.Contains(mustJSON(t, listed), k.Key) {
		t.Error("the list shows the secret")
	}

	if code, raw := g.send(g.carol, "DELETE", "/v1/control-keys/"+k.ID, "", nil); code != http.StatusOK {
		t.Fatalf("revoking = %d %s", code, raw)
	}
	if code, _ := g.send(k.Key, "GET", "/v1/me", "", nil); code != http.StatusUnauthorized {
		t.Errorf("/v1/me with a revoked key = %d, want 401", code)
	}
	if code, _ := g.send(g.carol, "DELETE", "/v1/control-keys/"+k.ID, "", nil); code != http.StatusConflict {
		t.Errorf("revoking twice = %d, want 409", code)
	}
}

func TestAViewOnlyControlKeyOnlyReads(t *testing.T) {
	g := newControlKeyGateway(t)
	k := g.create(`{"name":"dashboard","role":"viewer"}`)

	var me map[string]any
	if code, raw := g.send(k.Key, "GET", "/v1/me", "", &me); code != http.StatusOK {
		t.Fatalf("/v1/me = %d %s", code, raw)
	}
	if me["role"] != "viewer" || me["can_admin_org"] != false {
		t.Errorf("/v1/me = %v, want a viewer that cannot administer", me)
	}
	// What an administrator reads.
	for _, path := range []string{"/v1/audit", "/v1/users", "/v1/requests", "/v1/control-keys"} {
		if code, raw := g.send(k.Key, "GET", path, "", nil); code != http.StatusOK {
			t.Errorf("GET %s = %d %s", path, code, raw)
		}
	}
	// And no change at all, even one an administrator may make.
	for _, c := range []struct{ method, path, body string }{
		{"POST", "/v1/projects", `{"name":"x"}`},
		{"POST", "/v1/keys", `{"name":"x"}`},
		{"PATCH", "/v1/keys/key_alice", `{"name":"x"}`},
		{"DELETE", "/v1/keys/key_alice", ""},
	} {
		code, raw := g.send(k.Key, c.method, c.path, c.body, nil)
		if code != http.StatusForbidden || !strings.Contains(raw, `"read_only"`) {
			t.Errorf("%s %s = %d %s, want 403 read_only", c.method, c.path, code, raw)
		}
	}
	var name string
	var revoked bool
	if err := g.st.Pool().QueryRow(g.ctx, `SELECT name, revoked_at IS NOT NULL
		FROM api_keys WHERE id = 'key_alice'`).Scan(&name, &revoked); err != nil ||
		name != "alice's laptop" || revoked {
		t.Errorf("alice's key was changed: %q, revoked %v, %v", name, revoked, err)
	}
}

func TestAMemberControlKeyIsNoAdministrator(t *testing.T) {
	g := newControlKeyGateway(t)
	k := g.create(`{"name":"reports","role":"member"}`)
	if code, raw := g.send(k.Key, "GET", "/v1/keys", "", nil); code != http.StatusOK {
		t.Errorf("listing keys, as a member may = %d %s", code, raw)
	}
	for _, c := range []struct{ method, path, body string }{
		{"GET", "/v1/audit", ""},
		{"GET", "/v1/control-keys", ""},
		// A member reads only their own requests, and the key is nobody.
		{"GET", "/v1/requests", ""},
		{"POST", "/v1/projects", `{"name":"x"}`},
	} {
		if code, raw := g.send(k.Key, c.method, c.path, c.body, nil); code != http.StatusForbidden {
			t.Errorf("%s %s = %d %s, want 403", c.method, c.path, code, raw)
		}
	}
}

func TestAControlKeyLastsAsLongAsItWasGiven(t *testing.T) {
	g := newControlKeyGateway(t)
	if k := g.create(`{"name":"forever","role":"viewer","never_expires":true}`); k.ExpiresAt != nil {
		t.Errorf("never_expires gave expires_at %v", k.ExpiresAt)
	}
	k := g.create(`{"name":"an hour","role":"viewer","expires_in_seconds":3600}`)
	if k.ExpiresAt == nil || time.Until(*k.ExpiresAt) > time.Hour {
		t.Errorf("expires_at = %v, want within the hour", k.ExpiresAt)
	}

	for _, body := range []string{
		`{"name":"both","role":"viewer","never_expires":true,"expires_in_seconds":60}`,
		`{"name":"no role"}`,
		`{"name":"operator","role":"operator"}`,
		`{"role":"admin"}`,
	} {
		if code, raw := g.send(g.carol, "POST", "/v1/control-keys", body, nil); code != http.StatusBadRequest {
			t.Errorf("creating %s = %d %s, want 400", body, code, raw)
		}
	}
	if code, raw := g.send(g.alice, "POST", "/v1/control-keys",
		`{"name":"mine","role":"member"}`, nil); code != http.StatusForbidden {
		t.Errorf("a member creating a control key = %d %s, want 403", code, raw)
	}

	key, hash, prefix := authn.NewControlKey()
	past := time.Now().Add(-time.Minute)
	if _, err := g.st.CreateControlKey(g.ctx, store.ControlKey{
		ID: "ckey_old", OrgID: "org_a", Name: "old", Role: "admin", Prefix: prefix,
		CreatedBy: "carol@example.ch", ExpiresAt: &past,
	}, hash); err != nil {
		t.Fatal(err)
	}
	if code, _ := g.send(key, "GET", "/v1/me", "", nil); code != http.StatusUnauthorized {
		t.Errorf("/v1/me with an expired key = %d, want 401", code)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

type rotatedControlKey struct {
	createdControlKey
	ReplacedKeyID string `json:"replaced_key_id"`
}

func TestRotatingAControlKeyReplacesIt(t *testing.T) {
	g := newControlKeyGateway(t)
	old := g.create(`{"name":"billing sync","role":"viewer","expires_in_seconds":2592000}`)

	// A key cannot rotate itself, or it could outlive its revocation.
	if code, raw := g.send(old.Key, "POST", "/v1/control-keys/"+old.ID+"/rotate", "{}", nil); code != http.StatusForbidden {
		t.Errorf("a key rotating itself = %d %s, want 403", code, raw)
	}

	var next rotatedControlKey
	if code, raw := g.send(g.carol, "POST", "/v1/control-keys/"+old.ID+"/rotate", "{}", &next); code != http.StatusCreated {
		t.Fatalf("rotating = %d %s", code, raw)
	}
	if next.ID == old.ID || next.ReplacedKeyID != old.ID || next.Key == "" ||
		next.Name != "billing sync" || next.Role != "viewer" || next.OrgID != "org_a" {
		t.Errorf("rotated into %+v", next)
	}
	// The same 30 days, counted from now.
	if next.ExpiresAt == nil || next.ExpiresAt.Sub(*old.ExpiresAt) < 0 ||
		next.ExpiresAt.Sub(next.CreatedAt) > 30*24*time.Hour+time.Hour {
		t.Errorf("expires_at %v, want 30 days after %v", next.ExpiresAt, next.CreatedAt)
	}
	if code, _ := g.send(old.Key, "GET", "/v1/me", "", nil); code != http.StatusUnauthorized {
		t.Errorf("the old key after rotation = %d, want 401", code)
	}
	if code, raw := g.send(next.Key, "GET", "/v1/me", "", nil); code != http.StatusOK {
		t.Errorf("the new key = %d %s", code, raw)
	}
	if code, raw := g.send(g.carol, "POST", "/v1/control-keys/"+old.ID+"/rotate", "{}", nil); code != http.StatusConflict {
		t.Errorf("rotating a revoked key = %d %s, want 409", code, raw)
	}

	// What it was given may be overridden.
	var again rotatedControlKey
	if code, raw := g.send(g.carol, "POST", "/v1/control-keys/"+next.ID+"/rotate",
		`{"name":"ledger sync","never_expires":true}`, &again); code != http.StatusCreated {
		t.Fatalf("rotating with overrides = %d %s", code, raw)
	}
	if again.Name != "ledger sync" || again.ExpiresAt != nil || again.Role != "viewer" {
		t.Errorf("rotated with overrides into %+v", again)
	}
	// A key that never expired keeps never expiring.
	var third rotatedControlKey
	if code, raw := g.send(g.carol, "POST", "/v1/control-keys/"+again.ID+"/rotate", "{}", &third); code != http.StatusCreated || third.ExpiresAt != nil {
		t.Errorf("rotating a key without expiry = %d, expires_at %v: %s", code, third.ExpiresAt, raw)
	}
	if code, raw := g.send(g.alice, "POST", "/v1/control-keys/"+third.ID+"/rotate", "{}", nil); code != http.StatusForbidden {
		t.Errorf("a member rotating = %d %s, want 403", code, raw)
	}
}
