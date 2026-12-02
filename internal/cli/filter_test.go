package cli

import (
	"testing"
)

func TestFilterAddSendsAnEndpointFilter(t *testing.T) {
	quiet(t)
	f := newFakeControl(t, map[string]any{
		"GET /v1/filters":          map[string]any{"data": []map[string]any{}},
		"PUT /v1/filters/presidio": map[string]any{"alias": "presidio", "mode": "endpoint"},
	})
	err := filterCmd(t.Context(), []string{
		"add", "presidio", "--mode", "endpoint", "--language", "de",
		"--endpoint", "http://presidio-analyzer:3000/analyze", "--location", "onprem",
		"--entities", "PERSON, IBAN_CODE,CREDIT_CARD", "--refuse", "CREDIT_CARD",
		"--score-threshold", "0.4", "--api-key", "secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	body := f.request("PUT", "/v1/filters/presidio").body
	e, _ := body["endpoint"].(map[string]any)
	if e["url"] != "http://presidio-analyzer:3000/analyze" || e["language"] != "de" ||
		e["location"] != "onprem" || e["score_threshold"] != 0.4 {
		t.Errorf("endpoint = %v", e)
	}
	if got, _ := e["entities"].([]any); len(got) != 3 || got[1] != "IBAN_CODE" {
		t.Errorf("entities = %v", e["entities"])
	}
	if body["api_key"] != "secret" || body["model"] != "" || body["prompt"] != "" {
		t.Errorf("body = %v, want the credential and no model or prompt", body)
	}
}

func TestFilterSetKeepsTheEndpointAndItsCredential(t *testing.T) {
	quiet(t)
	f := newFakeControl(t, map[string]any{
		"GET /v1/filters": map[string]any{"data": []map[string]any{{
			"alias": "presidio", "mode": "endpoint", "has_api_key": true,
			"endpoint": map[string]any{
				"url": "http://presidio-analyzer:3000/analyze", "language": "de",
				"entities": []string{"PERSON"},
			},
		}}},
		"PUT /v1/filters/presidio": map[string]any{"alias": "presidio", "mode": "endpoint"},
	})
	if err := filterCmd(t.Context(), []string{"set", "presidio", "--language", "fr"}); err != nil {
		t.Fatal(err)
	}
	body := f.request("PUT", "/v1/filters/presidio").body
	e, _ := body["endpoint"].(map[string]any)
	if e["language"] != "fr" || e["url"] != "http://presidio-analyzer:3000/analyze" {
		t.Errorf("endpoint = %v, want the language changed and the rest kept", e)
	}
	if _, sent := body["api_key"]; sent {
		t.Error("a credential was sent when none was given, which would replace the stored one")
	}
}

func TestFilterAddRefusesEndpointFlagsOnAnotherMode(t *testing.T) {
	quiet(t)
	newFakeControl(t, map[string]any{
		"GET /v1/filters": map[string]any{"data": []map[string]any{}},
	})
	err := filterCmd(t.Context(), []string{
		"add", "keys", "--mode", "pattern", "--rules", "x => y", "--language", "de",
	})
	if err == nil {
		t.Fatal("--language was taken on a pattern filter")
	}
}
