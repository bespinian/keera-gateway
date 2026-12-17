package cli

import (
	"bytes"
	"context"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/bespinian/keera-gateway/internal/store"
)

// The first column of `session list` and `failures` can be pasted into
// `session show`.
func TestSessionAndFailureRowsNameWhatKeeraSessionTakes(t *testing.T) {
	var buf bytes.Buffer
	w := newTable(&buf)
	printSessions(w, sessionsResponse{Data: []store.AgentSession{{
		ID: 4711, SessionKey: "pU6F5haDO6VBv8V-H", Requests: 3,
	}}}, time.Hour)
	_ = w.Flush()
	if !strings.Contains(buf.String(), "4711") || strings.Contains(buf.String(), "pU6F5haDO6VBv8V-H") {
		t.Errorf("keera session list should print the request id, not the hash:\n%s", buf.String())
	}

	buf.Reset()
	w = newTable(&buf)
	printFailures(w, failuresResponse{Data: []store.Request{{ID: 815, Status: 502}}},
		store.OutcomeFailed, time.Hour)
	_ = w.Flush()
	if !strings.Contains(buf.String(), "815") {
		t.Errorf("keera failures should print the request id:\n%s", buf.String())
	}

	// A copy's failure reached no client, so the words say it was a copy.
	buf.Reset()
	w = newTable(&buf)
	printFailures(w, failuresResponse{Data: []store.Request{
		{ID: 816, Alias: "keera-trial", Status: 502, Mirror: true},
	}}, store.OutcomeFailed, time.Hour)
	_ = w.Flush()
	if !strings.Contains(buf.String(), "keera-trial (mirror)") {
		t.Errorf("keera failures should mark a mirror's copy:\n%s", buf.String())
	}
}

// --user takes an email, as `keera key create --user` does.
func TestSessionsTakesAPersonByEmail(t *testing.T) {
	quiet(t)
	f := newFakeControl(t, map[string]any{
		"GET /v1/users": map[string]any{"data": []map[string]any{
			{"id": "user_1", "email": "ada@example.ch"},
		}},
		"GET /v1/sessions": map[string]any{"data": []any{}},
	})
	if err := sessionCmd(t.Context(), []string{"list", "--user", "Ada@example.ch"}); err != nil {
		t.Fatal(err)
	}
	q, _ := url.ParseQuery(f.request("GET", "/v1/sessions").query)
	if got := q.Get("user_id"); got != "user_1" {
		t.Errorf("user_id = %q, want the id the email belongs to", got)
	}
}

// Grouped by project, key or person, a row is called what people call it.
func TestUsageNamesTheGroups(t *testing.T) {
	res := usageResponse{
		ProjectNames: map[string]string{"project_1": "Payments"},
		KeyNames:     map[string]string{"key_1": "ci"},
		UserNames:    map[string]string{"user_1": "ada@example.ch"},
	}
	for _, c := range []struct{ by, group, want string }{
		{"project", "project_1", "Payments"},
		{"key", "key_1", "ci"},
		{"user", "user_1", "ada@example.ch"},
		{"user", "user_2", "user_2"},
		{"model", "keera-speed", "keera-speed"},
		{"project", "", "No project"},
	} {
		if got := res.label(c.by, c.group); got != c.want {
			t.Errorf("label(%s, %q) = %q, want %q", c.by, c.group, got, c.want)
		}
	}
}

// A session id straight after 'session' opens it, as it did before 'show'.
func TestSessionTakesAnIdWithoutShow(t *testing.T) {
	quiet(t)
	f := newFakeControl(t, map[string]any{
		"GET /v1/sessions/4711": map[string]any{"session": map[string]any{"id": 4711}},
	})
	if err := sessionCmd(t.Context(), []string{"4711", "--json"}); err != nil {
		t.Fatal(err)
	}
	f.request("GET", "/v1/sessions/4711")
}

// KEERA_ORG may be a name, like --org, so a report sends the matching id.
func TestReportsTakeAnOrganisationByName(t *testing.T) {
	quiet(t)
	for _, c := range []struct {
		path string
		run  func(context.Context, []string) error
		args []string
	}{
		{"/v1/usage", usageCmd, nil},
		{"/v1/billing", billingCmd, nil},
		{"/v1/billing/payments", billingCmd, []string{"payments"}},
		{"/v1/diagnostics", doctorCmd, nil},
		{"/v1/sessions/4711", sessionCmd, []string{"show", "4711"}},
	} {
		f := newFakeControl(t, map[string]any{
			"GET /v1/usage":            map[string]any{"data": []any{}},
			"GET /v1/billing":          map[string]any{"data": []any{}},
			"GET /v1/billing/payments": map[string]any{"data": []any{}},
			"GET /v1/diagnostics":      map[string]any{"checks": []any{}},
			"GET /v1/sessions/4711":    map[string]any{},
		})
		t.Setenv("KEERA_ORG", "example bank")
		if err := c.run(t.Context(), c.args); err != nil {
			t.Fatal(err)
		}
		q, _ := url.ParseQuery(f.request("GET", c.path).query)
		if got := q.Get("org_id"); got != "org_1" {
			t.Errorf("%s: org_id = %q, want the id the name belongs to", c.path, got)
		}
	}
}
