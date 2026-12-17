package store

import (
	"context"
	"slices"
	"testing"

	"github.com/bespinian/keera-gateway/internal/policy"
)

// anOrg creates an organisation for a test that needs somewhere to put models.
func anOrg(t *testing.T, st *Store, ctx context.Context, id string) {
	t.Helper()
	if _, err := st.CreateOrg(ctx, Org{ID: id, Name: id}, OrgTemplate{}); err != nil {
		t.Fatalf("CreateOrg: %v", err)
	}
}

// A model with no release date is stored as null and read back as empty.
func TestModelWithoutAReleaseDate(t *testing.T) {
	st, ctx := db(t)
	anOrg(t, st, ctx, "org_1")

	m := policy.Model{
		OrgID: "org_1", Alias: "keera-code", Kind: policy.KindChat, Backends: []string{"http://x/v1"},
		BackendModel: "x", Location: policy.LocationOnPrem, Enabled: true,
	}
	if err := st.UpsertModel(ctx, m, Credential{}); err != nil {
		t.Fatalf("UpsertModel: %v", err)
	}
	got, err := st.Model(ctx, "org_1", "keera-code")
	if err != nil {
		t.Fatalf("Model: %v", err)
	}
	if got.ReleaseDate != "" || got.Location != policy.LocationOnPrem {
		t.Errorf("release date = %q, location = %q, want empty and onprem",
			got.ReleaseDate, got.Location)
	}
	// An empty list, never null, so clients always see one.
	if got.Capabilities == nil || len(got.Capabilities) != 0 {
		t.Errorf("capabilities = %#v, want an empty list", got.Capabilities)
	}
}

// The schema takes every kind the gateway knows, so a new kind cannot be
// added without its migration.
func TestEveryModelKindCanBeStored(t *testing.T) {
	st, ctx := db(t)
	anOrg(t, st, ctx, "org_1")

	for _, kind := range []policy.Kind{
		policy.KindChat, policy.KindCompletion, policy.KindEmbedding,
		policy.KindRerank, policy.KindTranscription, policy.KindDecision,
	} {
		m := policy.Model{
			OrgID: "org_1", Alias: "model-" + string(kind), Kind: kind,
			Backends: []string{"http://x/v1"}, BackendModel: "x",
			Location: policy.LocationOnPrem, Enabled: true,
		}
		if kind == policy.KindTranscription {
			m.AudioMicrosPerMinute = 5_760
		}
		if err := st.UpsertModel(ctx, m, Credential{}); err != nil {
			t.Errorf("UpsertModel(%s): %v", kind, err)
			continue
		}
		got, err := st.Model(ctx, "org_1", m.Alias)
		if err != nil || got.Kind != kind || got.AudioMicrosPerMinute != m.AudioMicrosPerMinute {
			t.Errorf("Model(%s) = %q at %d a minute, %v", kind, got.Kind,
				got.AudioMicrosPerMinute, err)
		}
	}
}

func TestModelCatalogueRoundTrip(t *testing.T) {
	st, ctx := db(t)
	anOrg(t, st, ctx, "org_1")

	m := policy.Model{
		OrgID: "org_1", Alias: "keera-code", Kind: policy.KindChat,
		Backends:           []string{"http://vllm-a:8000/v1", "http://vllm-b:8000/v1"},
		BackendModel:       "Qwen/Qwen2.5-Coder-32B-Instruct",
		InputMicrosPerMTok: 1_000_000, OutputMicrosPerMTok: 4_000_000,
		CachedInputMicrosPerMTok: 100_000, CacheWriteMicrosPerMTok: 1_250_000,
		LongPrompt: &policy.PriceTier{
			AboveTokens: 32_000, InputMicrosPerMTok: 2_000_000,
			OutputMicrosPerMTok: 8_000_000, CachedInputMicrosPerMTok: 200_000,
			CacheWriteMicrosPerMTok: 2_500_000,
		},
		MaxContext: 65536, MaxInFlight: 32, Enabled: true,
		Provider: "anthropic", ReleaseDate: "2026-07-24", Location: "usa",
		DisplayName:  "Qwen2.5 Coder 32B",
		Capabilities: []policy.Capability{policy.CapabilityVision},
	}
	if err := st.UpsertModel(ctx, m, Credential{}); err != nil {
		t.Fatalf("UpsertModel: %v", err)
	}
	got, err := st.Model(ctx, "org_1", "keera-code")
	if err != nil {
		t.Fatalf("Model: %v", err)
	}
	// The provider marks the values as the provider's, not the operator's.
	if got.Provider != "anthropic" {
		t.Errorf("Provider = %q, want the provider the entry was declared against", got.Provider)
	}
	// Cache rates make a hosted model's cost match the provider's.
	if got.CachedInputMicrosPerMTok != 100_000 || got.CacheWriteMicrosPerMTok != 1_250_000 {
		t.Errorf("cache rates = %d read, %d write, want the stored 100000 and 1250000",
			got.CachedInputMicrosPerMTok, got.CacheWriteMicrosPerMTok)
	}
	if got.LongPrompt == nil || *got.LongPrompt != *m.LongPrompt {
		t.Errorf("long prompt = %+v, want the stored %+v", got.LongPrompt, *m.LongPrompt)
	}
	if !slices.Equal(got.Backends, m.Backends) || got.MaxContext != m.MaxContext ||
		got.MaxInFlight != m.MaxInFlight ||
		got.OutputMicrosPerMTok != m.OutputMicrosPerMTok || got.DisplayName != m.DisplayName {
		t.Errorf("Model = %+v, want %+v", got, m)
	}
	if got.HasAPIKey {
		t.Error("HasAPIKey is set for a model with no stored credential")
	}
	// The date is stored as a date and read back as text.
	if got.ReleaseDate != "2026-07-24" || got.Location != "usa" {
		t.Errorf("release date = %q, location = %q, want 2026-07-24 and usa",
			got.ReleaseDate, got.Location)
	}
	if !slices.Equal(got.Capabilities, m.Capabilities) {
		t.Errorf("capabilities = %v, want the stored %v", got.Capabilities, m.Capabilities)
	}

	// An edit that does not mention the credential keeps it.
	sealed := []byte{0x01, 0x02, 0x03}
	if err := st.UpsertModel(ctx, m, ReplaceCredential(sealed)); err != nil {
		t.Fatalf("UpsertModel: %v", err)
	}
	if err := st.UpsertModel(ctx, m, Credential{}); err != nil {
		t.Fatalf("UpsertModel: %v", err)
	}
	got, err = st.Model(ctx, "org_1", "keera-code")
	if err != nil {
		t.Fatal(err)
	}
	if string(got.APIKeyCiphertext) != string(sealed) || !got.HasAPIKey {
		t.Errorf("the stored credential was lost by an edit: %+v", got)
	}
	if err := st.UpsertModel(ctx, m, ReplaceCredential(nil)); err != nil {
		t.Fatalf("UpsertModel(nil credential): %v", err)
	}
	if got, _ = st.Model(ctx, "org_1", "keera-code"); got.HasAPIKey {
		t.Error("the credential was not cleared")
	}

	if err := st.PutGuardrail(ctx, policy.ScopeOrg, "org_1", policy.Limits{
		AllowedModels: []string{"keera-code", "other"},
	}); err != nil {
		t.Fatalf("PutGuardrail: %v", err)
	}
	if _, err := st.CreateProject(ctx, Project{ID: "project_2", OrgID: "org_1", Name: "Lending"}); err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	if err := st.PutGuardrail(ctx, policy.ScopeProject, "project_2", policy.Limits{
		AllowedModels: []string{"keera-code"},
	}); err != nil {
		t.Fatalf("PutGuardrail: %v", err)
	}
	if err := st.DeleteModel(ctx, "org_1", "keera-code"); err != nil {
		t.Fatalf("DeleteModel: %v", err)
	}
	if _, err := st.Model(ctx, "org_1", "keera-code"); err != ErrNotFound {
		t.Errorf("Model after delete gave %v, want ErrNotFound", err)
	}
	// Left on the list, the alias would allow whatever is added under it next.
	if lim, _ := st.GetGuardrail(ctx, policy.ScopeOrg, "org_1"); !slices.Equal(lim.AllowedModels,
		[]string{"other"}) {
		t.Errorf("allow-list after delete = %v, want [other]", lim.AllowedModels)
	}
	// A project's list too, and one that named only it still allows nothing.
	if lim, _ := st.GetGuardrail(ctx, policy.ScopeProject, "project_2"); lim.AllowedModels == nil ||
		len(lim.AllowedModels) != 0 {
		t.Errorf("project allow-list after delete = %#v, want empty, not unrestricted",
			lim.AllowedModels)
	}
	if err := st.DeleteModel(ctx, "org_1", "keera-code"); err != ErrNotFound {
		t.Errorf("deleting it twice gave %v, want ErrNotFound", err)
	}
}

// A new organisation starts with a copy of each template model, as its own.
func TestANewOrganisationStartsWithTheTemplate(t *testing.T) {
	st, ctx := db(t)
	template := []policy.Model{{
		Alias: "keera-speed", Kind: policy.KindChat, Backends: []string{"http://x/v1"},
		BackendModel: "x", Location: policy.LocationOnPrem, Enabled: true,
	}}
	for _, id := range []string{"org_1", "org_2"} {
		if _, err := st.CreateOrg(ctx, Org{ID: id, Name: id}, OrgTemplate{Models: template}); err != nil {
			t.Fatalf("CreateOrg: %v", err)
		}
	}
	for _, id := range []string{"org_1", "org_2"} {
		if m, err := st.Model(ctx, id, "keera-speed"); err != nil || m.OrgID != id {
			t.Errorf("%s keera-speed = %+v, %v; want its own copy", id, m, err)
		}
	}
	// A copy is the organisation's own, so removing it leaves the other.
	if err := st.DeleteModel(ctx, "org_1", "keera-speed"); err != nil {
		t.Fatalf("DeleteModel: %v", err)
	}
	if _, err := st.Model(ctx, "org_2", "keera-speed"); err != nil {
		t.Errorf("removing org_1's copy removed org_2's: %v", err)
	}
}

func TestOrganisationModelsAreScopedToTheirOrganisation(t *testing.T) {
	st, ctx := db(t)
	anOrg(t, st, ctx, "org_1")
	anOrg(t, st, ctx, "org_2")
	put := func(orgID, alias, backendModel string) {
		t.Helper()
		m := policy.Model{
			OrgID: orgID, Alias: alias, Kind: policy.KindChat, Backends: []string{"http://x/v1"},
			BackendModel: backendModel, Location: policy.LocationOnPrem, Enabled: true,
		}
		if err := st.UpsertModel(ctx, m, Credential{}); err != nil {
			t.Fatalf("UpsertModel(%s/%s): %v", orgID, alias, err)
		}
	}
	put("org_1", "fast", "org_1")
	put("org_1", "private", "org_1")
	put("org_2", "fast", "org_2")
	put("org_2", "private", "org_2")
	// Written again, so the upsert updates it in place.
	put("org_1", "private", "org_1 again")

	aliases := func(ms []policy.Model) []string {
		var out []string
		for _, m := range ms {
			out = append(out, m.OrgID+"/"+m.Alias+"="+m.BackendModel)
		}
		return out
	}
	list, err := st.ListModels(ctx, "org_1")
	if err != nil {
		t.Fatalf("ListModels: %v", err)
	}
	want := []string{"org_1/fast=org_1", "org_1/private=org_1 again"}
	if got := aliases(list); !slices.Equal(got, want) {
		t.Errorf("org_1 sees %v, want %v", got, want)
	}
	if all, _ := st.LoadModels(ctx); len(all) != 4 {
		t.Errorf("LoadModels read %d models, want every one of the 4", len(all))
	}

	// A credential and a removal reach only the organisation they name.
	m, err := st.Model(ctx, "org_1", "private")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertModel(ctx, m, ReplaceCredential([]byte("sealed"))); err != nil {
		t.Fatalf("UpsertModel: %v", err)
	}
	if m, _ := st.Model(ctx, "org_2", "private"); m.HasAPIKey {
		t.Error("setting org_1's credential set org_2's")
	}
	if err := st.DeleteModel(ctx, "org_2", "private"); err != nil {
		t.Fatalf("DeleteModel: %v", err)
	}
	if m, err := st.Model(ctx, "org_1", "private"); err != nil || !m.HasAPIKey {
		t.Errorf("org_1 private = %+v, %v after org_2 removed its own", m, err)
	}

	// The organisation's models go with it.
	if _, err := st.DeleteOrg(ctx, "org_1"); err != nil {
		t.Fatalf("DeleteOrg: %v", err)
	}
	if all, _ := st.LoadModels(ctx); len(all) != 1 {
		t.Errorf("after org_1 left there are %v, want org_2's one", aliases(all))
	}
}
