package gateway

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/bespinian/keera-gateway/internal/policy"
)

// listBackend answers /v1/models with body, and records the credential it was
// sent.
func listBackend(t *testing.T, status int, body string) (*httptest.Server, *string) {
	t.Helper()
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		auth = r.Header.Get("Authorization")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv, &auth
}

func TestDiscoveryReadsWhatEachEntrySays(t *testing.T) {
	srv, auth := listBackend(t, http.StatusOK, `{"object":"list","data":[
		{"id":"Qwen/Qwen3-8B","object":"model","max_model_len":32768},
		{"id":"openrouter-style","name":"Shown Name","description":"For tests.",
		 "context_length":131072,"endpoints":["/api/v1/chat/completions"],
		 "architecture":{"input_modalities":["text","image"]},
		 "supported_parameters":["tools","temperature"]},
		{"id":"embedder","endpoints":["/api/v1/embeddings"],"context_length":8192},
		{"id":"from-keera","max_context_tokens":65536,"capabilities":["reasoning","telepathy"]}
	]}`)
	listed, err := probeServer(t).DiscoverModels(context.Background(), policy.CustomProvider{
		Backend: srv.URL + "/v1/", APIKey: "sk-backend",
	})
	if err != nil {
		t.Fatal(err)
	}
	if *auth != "Bearer sk-backend" {
		t.Errorf("Authorization = %q, want the provider's key as a bearer token", *auth)
	}
	want := []policy.Listed{
		{ID: "Qwen/Qwen3-8B", MaxContext: 32768},
		{
			ID: "openrouter-style", DisplayName: "Shown Name", Description: "For tests.",
			MaxContext: 131072, Kind: policy.KindChat,
			Capabilities: []policy.Capability{policy.CapabilityTools, policy.CapabilityVision},
		},
		{ID: "embedder", MaxContext: 8192, Kind: policy.KindEmbedding},
		// A capability this build does not know is dropped, not refused.
		{ID: "from-keera", MaxContext: 65536, Capabilities: []policy.Capability{policy.CapabilityReasoning}},
	}
	if len(listed) != len(want) {
		t.Fatalf("listed %d models, want %d: %+v", len(listed), len(want), listed)
	}
	for i, l := range listed {
		w := want[i]
		if l.ID != w.ID || l.DisplayName != w.DisplayName || l.Description != w.Description ||
			l.MaxContext != w.MaxContext || l.Kind != w.Kind || !slices.Equal(l.Capabilities, w.Capabilities) {
			t.Errorf("entry %d = %+v, want %+v", i, l, w)
		}
	}
}

func TestAnEmptyListIsAnAnswer(t *testing.T) {
	srv, _ := listBackend(t, http.StatusOK, `{"object":"list","data":[]}`)
	listed, err := probeServer(t).DiscoverModels(context.Background(), policy.CustomProvider{Backend: srv.URL + "/v1"})
	if err != nil || len(listed) != 0 {
		t.Fatalf("listed = %v, %v; want none and no error, so the models are turned off", listed, err)
	}
}

// A failed read must be an error, never an empty list, or a backend that
// restarts would have its models turned off.
func TestAFailedReadIsNeverAnEmptyList(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		body   string
		says   string
	}{
		"error status":   {http.StatusServiceUnavailable, `{"error":"loading"}`, "503"},
		"not a list":     {http.StatusOK, `<html>proxy login</html>`, "did not answer with a model list"},
		"no data":        {http.StatusOK, `{"object":"list"}`, "did not answer with a model list"},
		"an empty entry": {http.StatusOK, `{"object":"list","data":[{}]}`, "without an id"},
		"a null entry":   {http.StatusOK, `{"object":"list","data":[null]}`, "without an id"},
	} {
		t.Run(name, func(t *testing.T) {
			srv, _ := listBackend(t, tc.status, tc.body)
			listed, err := probeServer(t).DiscoverModels(context.Background(),
				policy.CustomProvider{Backend: srv.URL + "/v1", APIKey: "sk-secret"})
			if err == nil {
				t.Fatalf("listed = %v, want an error", listed)
			}
			if !strings.Contains(err.Error(), tc.says) {
				t.Errorf("error = %q, want it to say %q", err, tc.says)
			}
			if strings.Contains(err.Error(), "sk-secret") {
				t.Errorf("error = %q names the credential", err)
			}
		})
	}
}
