package policy

import "testing"

func TestDiscoveredAliases(t *testing.T) {
	for id, want := range map[string]string{
		"qwen3-8b":                           "qwen3-8b",
		"Qwen/Qwen3-8B":                      "qwen/qwen3-8b",
		"Qwen/Qwen3.5-35B-A3B-FP8":           "qwen/qwen3-5-35b-a3b-fp8",
		"llama3.1:8b":                        "llama3-1-8b",
		"meta-llama/Llama-3.3-70B-Instruct":  "meta-llama/llama-3-3-70b-instruct",
		"org/__model__":                      "org/model",
		"/leading/slash//twice/":             "leading/slash/twice",
		"mistralai/Mistral-Small-3.2--24B..": "mistralai/mistral-small-3-2-24b",
	} {
		got, ok := DiscoveredAlias(id)
		if !ok || got != want {
			t.Errorf("DiscoveredAlias(%q) = %q, %v; want %q", id, got, ok, want)
		}
	}
}

func TestNoAliasIsMadeOfNothingOrTooMuch(t *testing.T) {
	long := "a"
	for len(long) <= 64 {
		long += "b"
	}
	for _, id := range []string{"", "...", "/", long} {
		if got, ok := DiscoveredAlias(id); ok {
			t.Errorf("DiscoveredAlias(%q) = %q, want none", id, got)
		}
	}
}

func TestKindsOfEndpoints(t *testing.T) {
	for _, tc := range []struct {
		paths []string
		want  Kind
		ok    bool
	}{
		{[]string{"/api/v1/chat/completions", "/api/v1/completions"}, KindChat, true},
		{[]string{"/v1/completions"}, KindCompletion, true},
		{[]string{"/api/v1/embeddings"}, KindEmbedding, true},
		{[]string{"/v1/rerank/"}, KindRerank, true},
		{[]string{"/api/v1/audio/transcriptions"}, KindTranscription, true},
		{[]string{"/api/v1/decisions"}, KindDecision, true},
		{[]string{"/api/v1/messages"}, KindChat, true},
		{[]string{"/api/v1/images"}, "", false},
		{nil, "", false},
	} {
		got, ok := KindOfEndpoints(tc.paths)
		if got != tc.want || ok != tc.ok {
			t.Errorf("KindOfEndpoints(%v) = %q, %v; want %q, %v", tc.paths, got, ok, tc.want, tc.ok)
		}
	}
}
