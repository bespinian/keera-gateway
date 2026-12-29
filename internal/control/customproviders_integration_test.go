package control

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/bespinian/keera-gateway/internal/authn"
	"github.com/bespinian/keera-gateway/internal/gateway"
	"github.com/bespinian/keera-gateway/internal/policy"
	"github.com/bespinian/keera-gateway/internal/registry"
	"github.com/bespinian/keera-gateway/internal/secret"
	"github.com/bespinian/keera-gateway/internal/store"
)

// listingBackend is a backend whose /v1/models a test changes between reads,
// as models are deployed on it and removed.
type listingBackend struct {
	mu     sync.Mutex
	status int
	ids    []string
	url    string
}

func newListingBackend(t *testing.T, ids ...string) *listingBackend {
	t.Helper()
	b := &listingBackend{status: http.StatusOK, ids: ids}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		defer b.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer sk-lab" {
			http.Error(w, "no key", http.StatusUnauthorized)
			return
		}
		data := []map[string]any{}
		for _, id := range b.ids {
			e := map[string]any{"id": id, "object": "model", "max_model_len": 32768}
			if strings.Contains(id, "embed") {
				e["endpoints"] = []string{"/v1/embeddings"}
			}
			data = append(data, e)
		}
		w.WriteHeader(b.status)
		_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": data})
	}))
	t.Cleanup(ts.Close)
	b.url = ts.URL + "/v1"
	return b
}

func (b *listingBackend) serve(status int, ids ...string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.status, b.ids = status, ids
}

// providerSetup is twoTenants with a gateway to read lists through and a key
// to seal credentials with.
type providerSetup struct {
	tenants
	box          *secret.Box
	carol, alice *authn.Principal
}

func newProviderSetup(t *testing.T) providerSetup {
	t.Helper()
	tn := twoTenants(t)
	box, err := secret.New("a-secret-key-long-enough-to-be-real")
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.DiscardHandler)
	reg, err := registry.New(tn.ctx, tn.srv.st, registry.Options{Secrets: box}, log)
	if err != nil {
		t.Fatal(err)
	}
	tn.srv = New(tn.srv.st, reg, nil, nil, Options{
		Secrets: box,
		Gateway: gateway.New(nil, nil, nil, nil, nil, gateway.Options{}, log),
	}, log)
	return providerSetup{
		tenants: tn, box: box,
		carol: &authn.Principal{Via: authn.MethodSession, Role: authn.RoleAdmin, OrgID: "org_a", UserID: "user_carol"},
		alice: &authn.Principal{Via: authn.MethodSession, Role: authn.RoleMember, OrgID: "org_a", UserID: "user_alice"},
	}
}

// put has Carol create or change the lab custom provider, and fails the test
// unless she may.
func (s providerSetup) put(t *testing.T, body string) policy.CustomProvider {
	t.Helper()
	w := s.call(s.srv.putCustomProvider, s.carol, "PUT", "/v1/custom-providers/lab", body)
	if w.Code != http.StatusOK {
		t.Fatalf("putting the custom provider = %d %s", w.Code, w.Body)
	}
	var c policy.CustomProvider
	if err := json.Unmarshal(w.Body.Bytes(), &c); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(w.Body.String(), "sk-lab") {
		t.Errorf("the answer carries the credential: %s", w.Body)
	}
	return c
}

// read has Carol read the lab provider's list now, and returns what it found.
func (s providerSetup) read(t *testing.T) policy.CustomProvider {
	t.Helper()
	w := s.call(s.srv.readCustomProviderNow, s.carol, "POST", "/v1/custom-providers/lab/read", "")
	if w.Code != http.StatusOK {
		t.Fatalf("reading the list = %d %s", w.Code, w.Body)
	}
	var c policy.CustomProvider
	if err := json.Unmarshal(w.Body.Bytes(), &c); err != nil {
		t.Fatal(err)
	}
	return c
}

func (s providerSetup) model(t *testing.T, alias string) policy.Model {
	t.Helper()
	m, err := s.srv.st.Model(s.ctx, "org_a", alias)
	if err != nil {
		t.Fatalf("model %s: %v", alias, err)
	}
	return m
}

// keyOf is the key a gateway that starts now sends for the model.
func (s providerSetup) keyOf(t *testing.T, alias string) string {
	t.Helper()
	reg, err := registry.New(s.ctx, s.srv.st, registry.Options{Secrets: s.box}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	m, ok := reg.Model("org_a", alias)
	if !ok {
		t.Fatalf("the gateway does not hold %s", alias)
	}
	return m.APIKey
}

func TestDiscoveryKeepsAModelForEachOneItsBackendLists(t *testing.T) {
	s := newProviderSetup(t)
	backend := newListingBackend(t, "Qwen/Qwen3-8B", "bge-embed", "tool.x", "tool-x")
	// A model added by hand is never replaced.
	if err := s.srv.st.UpsertModel(s.ctx, policy.Model{
		Alias: "bge-embed", OrgID: "org_a", Kind: policy.KindEmbedding,
		Backends: []string{"http://elsewhere:8000/v1"}, BackendModel: "bge", Enabled: true,
	}, store.Credential{}); err != nil {
		t.Fatal(err)
	}

	body := `{"backend":"` + backend.url + `/","api_key":"sk-lab","location":"onprem","discover":true}`
	if w := s.call(s.srv.putCustomProvider, s.alice, "PUT", "/v1/custom-providers/lab", body); w.Code != http.StatusForbidden {
		t.Errorf("a member added a custom provider: %d", w.Code)
	}
	// Saving reads the list at once, so the models are there when it answers.
	c := s.put(t, body)
	if c.ReadAt == nil || c.Error != "" || !c.HasAPIKey || c.Backend != backend.url || !c.Discover {
		t.Errorf("after the first read: %+v", c)
	}
	wantSkipped := []string{
		"bge-embed: 'bge-embed' is already a model",
		"tool-x: its alias 'tool-x' is also made from tool.x",
	}
	if !slices.Equal(c.Skipped, wantSkipped) {
		t.Errorf("skipped = %q, want %q", c.Skipped, wantSkipped)
	}

	qwen := s.model(t, "qwen/qwen3-8b")
	if qwen.Provider != "custom-lab" || qwen.BackendModel != "Qwen/Qwen3-8B" ||
		qwen.Kind != policy.KindChat || qwen.MaxContext != 32768 || qwen.Location != "onprem" ||
		!qwen.Enabled || !slices.Equal(qwen.Backends, []string{backend.url}) {
		t.Errorf("the discovered model = %+v", qwen)
	}
	if manual := s.model(t, "bge-embed"); manual.Provider != "" || manual.BackendModel != "bge" {
		t.Errorf("the model added by hand was changed: %+v", manual)
	}
	if key := s.keyOf(t, "qwen/qwen3-8b"); key != "sk-lab" {
		t.Errorf("the gateway sends %q, want the provider's key", key)
	}

	// The backend still lists it, so deleting it would only bring it back.
	if w := s.call(s.srv.deleteModel, s.carol, "DELETE", "/v1/models/qwen%2Fqwen3-8b", ""); w.Code != http.StatusConflict ||
		!strings.Contains(w.Body.String(), "model_discovered") {
		t.Errorf("deleting a listed model = %d %s, want 409 model_discovered", w.Code, w.Body)
	}

	// Removed from the backend, it is turned off; deployed again, on.
	backend.serve(http.StatusOK, "tool.x")
	s.read(t)
	if m := s.model(t, "qwen/qwen3-8b"); m.Enabled || m.UnlistedAt == nil {
		t.Errorf("a model the backend no longer lists = enabled %v, unlisted at %v", m.Enabled, m.UnlistedAt)
	}
	backend.serve(http.StatusOK, "tool.x", "Qwen/Qwen3-8B")
	s.read(t)
	if m := s.model(t, "qwen/qwen3-8b"); !m.Enabled || m.UnlistedAt != nil {
		t.Errorf("a model listed again = enabled %v, unlisted at %v", m.Enabled, m.UnlistedAt)
	}

	// A failed read changes no model, or a backend that restarts would lose
	// them all.
	backend.serve(http.StatusServiceUnavailable)
	if c := s.read(t); !strings.Contains(c.Error, "503") {
		t.Errorf("error after a failed read = %q", c.Error)
	}
	if m := s.model(t, "qwen/qwen3-8b"); !m.Enabled {
		t.Error("a failed read turned a model off")
	}
}

func TestAModelAnAdministratorTurnedOffStaysOff(t *testing.T) {
	s := newProviderSetup(t)
	backend := newListingBackend(t, "qwen3-8b")
	s.put(t, `{"backend":"`+backend.url+`","api_key":"sk-lab","discover":true}`)
	m := s.model(t, "qwen3-8b")
	m.Enabled = false
	if err := s.srv.st.UpsertModel(s.ctx, m, store.Credential{}); err != nil {
		t.Fatal(err)
	}
	backend.serve(http.StatusOK)
	s.read(t)
	backend.serve(http.StatusOK, "qwen3-8b")
	s.read(t)
	if m := s.model(t, "qwen3-8b"); m.Enabled {
		t.Error("listed again, a model an administrator had turned off was turned on")
	}
}

// Without discovery, a custom provider is a backend and key its models
// share.
func TestAModelOfACustomProviderGetsItsBackendAndKey(t *testing.T) {
	s := newProviderSetup(t)
	backend := newListingBackend(t)
	if c := s.put(t, `{"backend":"`+backend.url+`","api_key":"sk-lab","display_name":"Lab"}`); c.Discover || c.ReadAt != nil {
		t.Errorf("a provider without discovery read its list: %+v", c)
	}
	if w := s.call(s.srv.putModel, s.carol, "PUT", "/v1/models/coder",
		`{"provider":"custom-lab","backend_model":"coder-7b"}`); w.Code != http.StatusOK {
		t.Fatalf("adding a model of the provider = %d %s", w.Code, w.Body)
	}
	if m := s.model(t, "coder"); !slices.Equal(m.Backends, []string{backend.url}) || !m.HasAPIKey {
		t.Errorf("the model = %+v, want the provider's backend and a key", m)
	}
	if key := s.keyOf(t, "coder"); key != "sk-lab" {
		t.Errorf("the gateway sends %q, want the provider's key", key)
	}
	// The key goes only to the provider's host, as a stored key does.
	if w := s.call(s.srv.putModel, s.carol, "PUT", "/v1/models/elsewhere",
		`{"provider":"custom-lab","backend_model":"x","backends":["http://other.example:8000/v1"],"location":"ch"}`); w.Code != http.StatusOK {
		t.Fatalf("adding a model elsewhere = %d %s", w.Code, w.Body)
	}
	if m := s.model(t, "elsewhere"); m.HasAPIKey {
		t.Error("the provider's key went to another host")
	}
	if w := s.call(s.srv.putModel, s.carol, "PUT", "/v1/models/nope",
		`{"provider":"custom-nope","backend_model":"x"}`); w.Code != http.StatusBadRequest {
		t.Errorf("a model of a custom provider that does not exist = %d, want 400", w.Code)
	}
}

func TestDeletingACustomProviderKeepsItsModels(t *testing.T) {
	s := newProviderSetup(t)
	backend := newListingBackend(t, "qwen3-8b")
	s.put(t, `{"backend":"`+backend.url+`","api_key":"sk-lab","discover":true}`)
	if w := s.call(s.srv.deleteCustomProvider, s.carol, "DELETE", "/v1/custom-providers/lab", ""); w.Code != http.StatusOK {
		t.Fatalf("deleting the custom provider = %d %s", w.Code, w.Body)
	}
	if m := s.model(t, "qwen3-8b"); m.Provider != "" || !m.Enabled {
		t.Errorf("after the provider was deleted, its model = %+v", m)
	}
	if w := s.call(s.srv.deleteModel, s.carol, "DELETE", "/v1/models/qwen3-8b", ""); w.Code != http.StatusOK {
		t.Errorf("deleting a model whose provider is gone = %d %s", w.Code, w.Body)
	}
}

func TestOnlyAnAdministratorSeesWhereACustomProviderRuns(t *testing.T) {
	s := newProviderSetup(t)
	backend := newListingBackend(t)
	s.put(t, `{"backend":"`+backend.url+`","api_key":"sk-lab"}`)
	w := s.call(s.srv.listCustomProviders, s.alice, "GET", "/v1/custom-providers", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"name":"lab"`) ||
		strings.Contains(w.Body.String(), backend.url) {
		t.Errorf("a member's list = %d %s, want the provider without its backend", w.Code, w.Body)
	}
	w = s.call(s.srv.listCustomProviders, s.carol, "GET", "/v1/custom-providers", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), backend.url) ||
		strings.Contains(w.Body.String(), "sk-lab") {
		t.Errorf("the administrator's list = %d %s", w.Code, w.Body)
	}
	if w := s.call(s.srv.putCustomProvider, s.carol, "PUT", "/v1/custom-providers/lab",
		`{"backend":"ftp://x"}`); w.Code != http.StatusBadRequest {
		t.Errorf("a bad backend URL = %d, want 400", w.Code)
	}
	if w := s.call(s.srv.putCustomProvider, s.carol, "PUT", "/v1/custom-providers/lab",
		`{"backend":"`+backend.url+`","kind":"poetry"}`); w.Code != http.StatusBadRequest {
		t.Errorf("an unknown kind = %d, want 400", w.Code)
	}
}

// A model pointed elsewhere keeps its backend and key when its provider
// moves, and a model's own key never follows the provider to another host.
func TestOnlyModelsOnTheProvidersBackendFollowIt(t *testing.T) {
	s := newProviderSetup(t)
	backend := newListingBackend(t)
	s.put(t, `{"backend":"`+backend.url+`"}`)
	for alias, body := range map[string]string{
		"pinned": `{"provider":"custom-lab","backend_model":"x","location":"ch",` +
			`"backends":["http://other.example:8000/v1"],"api_key":"sk-own"}`,
		"follows": `{"provider":"custom-lab","backend_model":"y","api_key":"sk-follows"}`,
	} {
		if w := s.call(s.srv.putModel, s.carol, "PUT", "/v1/models/"+alias, body); w.Code != http.StatusOK {
			t.Fatalf("adding %s = %d %s", alias, w.Code, w.Body)
		}
	}
	// The provider holds no key, but follows does, and it must not go to
	// another host.
	w := s.call(s.srv.putCustomProvider, s.carol, "PUT", "/v1/custom-providers/lab",
		`{"backend":"http://elsewhere.example:8000/v1"}`)
	if w.Code != http.StatusBadRequest {
		t.Errorf("moving to another host without a key = %d %s, want 400", w.Code, w.Body)
	}

	moved := strings.Replace(backend.url, "127.0.0.1", "localhost", 1)
	s.put(t, `{"backend":"`+moved+`","api_key":"sk-lab"}`)
	if m := s.model(t, "pinned"); !slices.Equal(m.Backends, []string{"http://other.example:8000/v1"}) {
		t.Errorf("a model pointed elsewhere moved to %v", m.Backends)
	}
	if key := s.keyOf(t, "pinned"); key != "sk-own" {
		t.Errorf("a model pointed elsewhere sends %q, want its own key", key)
	}
	if m := s.model(t, "follows"); !slices.Equal(m.Backends, []string{moved}) {
		t.Errorf("a model on the provider's backend stayed at %v", m.Backends)
	}
	if key := s.keyOf(t, "follows"); key != "sk-lab" {
		t.Errorf("a model on the provider's backend sends %q, want the provider's new key", key)
	}
}

// Two aliases may name one backend model; both come back when it is listed
// again.
func TestEveryAliasOfAModelIsListedAgain(t *testing.T) {
	s := newProviderSetup(t)
	backend := newListingBackend(t, "qwen3-8b")
	s.put(t, `{"backend":"`+backend.url+`","api_key":"sk-lab","discover":true}`)
	if w := s.call(s.srv.putModel, s.carol, "PUT", "/v1/models/qwen-alt",
		`{"provider":"custom-lab","backend_model":"qwen3-8b"}`); w.Code != http.StatusOK {
		t.Fatalf("adding a second alias = %d %s", w.Code, w.Body)
	}
	backend.serve(http.StatusOK)
	s.read(t)
	backend.serve(http.StatusOK, "qwen3-8b")
	s.read(t)
	for _, alias := range []string{"qwen3-8b", "qwen-alt"} {
		if m := s.model(t, alias); !m.Enabled || m.UnlistedAt != nil {
			t.Errorf("%s after it was listed again = enabled %v, unlisted at %v", alias, m.Enabled, m.UnlistedAt)
		}
	}
}
