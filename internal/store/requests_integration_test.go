package store

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// Unhappy requests carry the model, the key and what the client was told.
func TestUnhappyRequestsCarryWhatTheClientWasTold(t *testing.T) {
	st, ctx := db(t)
	f := newFixture(t, st, ctx)
	now := time.Now().UTC().Truncate(time.Second)

	if err := st.WriteEvents(ctx, []Event{
		{
			TS: now.Add(-3 * time.Hour), OrgID: f.orgID, ProjectID: f.projectID, KeyID: f.keyID,
			Alias: "keera-code", Status: 200, CostMicros: 500,
		},
		{
			TS: now.Add(-2 * time.Hour), OrgID: f.orgID, ProjectID: f.projectID, KeyID: f.keyID,
			Alias: "keera-code", Status: 500, Error: "CUDA out of memory",
			Latency: 1200 * time.Millisecond, Stream: true,
		},
		{
			TS: now.Add(-time.Hour), OrgID: f.orgID, ProjectID: f.projectID, KeyID: f.keyID,
			Alias: "keera-fast", Status: 429, Error: "your project is over its rate limit",
		},
		// Answered, then cut short: the 200 the client got stands.
		{
			TS: now.Add(-30 * time.Minute), OrgID: f.orgID, KeyID: f.keyID,
			Alias: "keera-code", Status: 200, Error: "the stream ended before the model was done",
		},
	}); err != nil {
		t.Fatalf("WriteEvents: %v", err)
	}

	failed, err := st.Requests(ctx, RequestQuery{OrgID: f.orgID, Outcome: OutcomeFailed})
	if err != nil {
		t.Fatalf("Requests: %v", err)
	}
	if len(failed) != 1 {
		t.Fatalf("%d failures, want only the backend error", len(failed))
	}
	got := failed[0]
	if got.Alias != "keera-code" || got.KeyID != f.keyID || got.ProjectID != f.projectID {
		t.Errorf("row = %+v, want the model, the key and the project it happened to", got)
	}
	if got.Error != "CUDA out of memory" {
		t.Errorf("Error = %q, want the backend's own wording", got.Error)
	}
	if got.LatencyMS != 1200 || !got.Stream {
		t.Errorf("row = %+v, want how long it took and that it was a stream", got)
	}

	refused, err := st.Requests(ctx, RequestQuery{OrgID: f.orgID, Outcome: OutcomeRefused})
	if err != nil {
		t.Fatalf("Requests: %v", err)
	}
	if len(refused) != 1 || refused[0].Status != 429 {
		t.Errorf("refusals = %+v, want only the rate limit", refused)
	}

	cut, err := st.Requests(ctx, RequestQuery{OrgID: f.orgID, Outcome: OutcomeInterrupted})
	if err != nil {
		t.Fatalf("Requests: %v", err)
	}
	if len(cut) != 1 || cut[0].Status != 200 {
		t.Errorf("interrupted = %+v, want the stream that stopped, still carrying its 200", cut)
	}

	all, err := st.Requests(ctx, RequestQuery{OrgID: f.orgID, Outcome: OutcomeUnhappy})
	if err != nil {
		t.Fatalf("Requests: %v", err)
	}
	if len(all) != 3 {
		t.Errorf("%d rows, want the three that did not deliver and not the one that did", len(all))
	}
	// Newest first.
	if !all[0].CreatedAt.After(all[len(all)-1].CreatedAt) {
		t.Errorf("rows are not newest first: %v then %v", all[0].CreatedAt, all[len(all)-1].CreatedAt)
	}
}

// Requests narrow to one model or key, and never show another tenant's.
func TestUnhappyRequestsNarrowAndStayInsideOneTenant(t *testing.T) {
	st, ctx := db(t)
	f := newFixture(t, st, ctx)
	if _, err := st.CreateOrg(ctx, Org{ID: "org_2", Name: "Another Bank"}, OrgTemplate{}); err != nil {
		t.Fatalf("CreateOrg: %v", err)
	}
	now := time.Now().UTC().Truncate(time.Second)

	events := []Event{
		{
			TS: now.Add(-time.Hour), OrgID: f.orgID, KeyID: f.keyID, Alias: "keera-code",
			Status: 502, Error: "connection refused",
		},
		{
			TS: now.Add(-time.Hour), OrgID: f.orgID, KeyID: "key_2", Alias: "keera-fast",
			Status: 500, Error: "internal server error",
		},
		{
			TS: now.Add(-40 * 24 * time.Hour), OrgID: f.orgID, KeyID: f.keyID,
			Alias: "keera-code", Status: 500, Error: "long ago",
		},
		{
			TS: now.Add(-time.Hour), OrgID: "org_2", KeyID: "key_9", Alias: "keera-code",
			Status: 500, Error: "someone else's problem",
		},
	}
	if err := st.WriteEvents(ctx, events); err != nil {
		t.Fatalf("WriteEvents: %v", err)
	}

	window := RequestQuery{
		OrgID: f.orgID, Outcome: OutcomeUnhappy, From: now.AddDate(0, 0, -7),
		To: now.Add(time.Minute),
	}

	byAlias := window
	byAlias.Alias = "keera-code"
	rows, err := st.Requests(ctx, byAlias)
	if err != nil {
		t.Fatalf("Requests: %v", err)
	}
	if len(rows) != 1 || rows[0].Error != "connection refused" {
		t.Errorf("rows = %+v, want this tenant's keera-code failure inside the window", rows)
	}

	byKey := window
	byKey.KeyID = "key_2"
	if rows, err = st.Requests(ctx, byKey); err != nil {
		t.Fatalf("Requests: %v", err)
	}
	if len(rows) != 1 || rows[0].Alias != "keera-fast" {
		t.Errorf("rows = %+v, want only what key_2 did", rows)
	}

	byStatus := window
	byStatus.Status = 502
	if rows, err = st.Requests(ctx, byStatus); err != nil {
		t.Fatalf("Requests: %v", err)
	}
	if len(rows) != 1 || rows[0].Status != 502 {
		t.Errorf("rows = %+v, want only the 502", rows)
	}

	// Paging backwards on the id cursor.
	page, err := st.Requests(ctx, RequestQuery{OrgID: f.orgID, Outcome: OutcomeUnhappy, Limit: 1})
	if err != nil {
		t.Fatalf("Requests: %v", err)
	}
	if len(page) != 1 {
		t.Fatalf("%d rows, want the one asked for", len(page))
	}
	next, err := st.Requests(ctx, RequestQuery{
		OrgID: f.orgID, Outcome: OutcomeUnhappy, Limit: 1,
		Before: page[0].ID,
	})
	if err != nil {
		t.Fatalf("Requests: %v", err)
	}
	if len(next) != 1 || next[0].ID >= page[0].ID {
		t.Errorf("the cursor did not move backwards: %+v then %+v", page, next)
	}
}

// The column holds an upstream's free text, so it is bounded when written.
func TestAnEnormousBackendMessageIsBounded(t *testing.T) {
	st, ctx := db(t)
	f := newFixture(t, st, ctx)

	huge := strings.Repeat("ä", 4000) // multi-byte, to catch a cut mid-rune
	if err := st.WriteEvents(ctx, []Event{{
		TS: time.Now(), OrgID: f.orgID, KeyID: f.keyID, Alias: "keera-code",
		Status: 500, Error: huge,
	}}); err != nil {
		t.Fatalf("WriteEvents: %v", err)
	}
	rows, err := st.Requests(ctx, RequestQuery{OrgID: f.orgID, Outcome: OutcomeUnhappy})
	if err != nil {
		t.Fatalf("Requests: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("%d rows, want 1", len(rows))
	}
	if len(rows[0].Error) > maxErrorBytes+len("…") {
		t.Errorf("stored %d bytes, want it bounded at %d", len(rows[0].Error), maxErrorBytes)
	}
	if !utf8.ValidString(rows[0].Error) {
		t.Errorf("the message was cut in the middle of a rune: %q", rows[0].Error)
	}
	if !strings.HasSuffix(rows[0].Error, "…") {
		t.Errorf("a truncated message does not say so: %q", rows[0].Error[len(rows[0].Error)-8:])
	}
}

// A narrowed report covers only this project's rows.
func TestOverviewNarrowsToOneEntity(t *testing.T) {
	st, ctx := db(t)
	f := newFixture(t, st, ctx)
	now := time.Now().UTC().Truncate(time.Second)

	if _, err := st.CreateProject(ctx, Project{ID: "project_2", OrgID: f.orgID, Name: "Data Science"}); err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	if _, err := st.CreateKey(ctx, KeyInfo{
		ID: "key_2", OrgID: f.orgID, ProjectID: "project_2", Name: "a notebook", Prefix: "keera_sk_two",
	}, []byte("hash-of-the-second-key-32-bytes!")); err != nil {
		t.Fatalf("CreateKey: %v", err)
	}
	if err := st.WriteEvents(ctx, []Event{
		{
			TS: now.Add(-2 * time.Hour), OrgID: f.orgID, ProjectID: f.projectID, KeyID: f.keyID,
			Alias: "keera-code", InputTokens: 100, OutputTokens: 20,
			CostMicros: 500, Status: 200, TTFT: 200 * time.Millisecond,
		},
		{
			TS: now.Add(-time.Hour), OrgID: f.orgID, ProjectID: f.projectID, KeyID: f.keyID,
			Alias: "keera-fast", InputTokens: 10, OutputTokens: 5,
			CostMicros: 100, Status: 200, TTFT: 50 * time.Millisecond,
		},
		{
			TS: now.Add(-time.Hour), OrgID: f.orgID, ProjectID: f.projectID, KeyID: f.keyID,
			Alias: "keera-code", Status: 502, Error: "no backend answered",
		},
		// Another project and key in the same window.
		{
			TS: now.Add(-time.Hour), OrgID: f.orgID, ProjectID: "project_2", KeyID: "key_2",
			Alias: "keera-code", InputTokens: 900, OutputTokens: 90,
			CostMicros: 9000, Status: 200, TTFT: 400 * time.Millisecond,
		},
	}); err != nil {
		t.Fatalf("WriteEvents: %v", err)
	}
	from, to := now.Add(-6*time.Hour), now.Add(time.Hour)

	whole, err := st.Overview(ctx, f.orgID, from, to, ReportScope{})
	if err != nil {
		t.Fatalf("Overview: %v", err)
	}
	if whole.Requests != 4 || whole.CostMicros != 9600 {
		t.Errorf("unscoped = %d requests / %d micros, want 4 / 9600",
			whole.Requests, whole.CostMicros)
	}
	// The dashboard does not draw a per-key breakdown, so it is not read.
	if whole.TopKeys != nil {
		t.Errorf("TopKeys = %+v on an unscoped overview, want none", whole.TopKeys)
	}

	project, err := st.Overview(ctx, f.orgID, from, to, ReportScope{ProjectID: f.projectID})
	if err != nil {
		t.Fatalf("Overview by project: %v", err)
	}
	if project.Requests != 3 {
		t.Errorf("Requests = %d, want the project's 3 - refused and failed included",
			project.Requests)
	}
	if project.CostMicros != 600 {
		t.Errorf("CostMicros = %d, want 600 and not the other project's spend", project.CostMicros)
	}
	if project.Failed != 1 {
		t.Errorf("Failed = %d, want 1", project.Failed)
	}
	if project.TTFTP95MS > 300 {
		t.Errorf("TTFTP95MS = %d, want the project's own samples, not the slow one next door",
			project.TTFTP95MS)
	}
	// A scoped screen breaks its traffic down by key.
	if len(project.TopKeys) != 1 || project.TopKeys[0].Group != f.keyID {
		t.Errorf("TopKeys = %+v, want only this project's key", project.TopKeys)
	}
	if len(project.TopModels) != 2 {
		t.Errorf("TopModels = %+v, want both models the project used", project.TopModels)
	}
	var charted int64
	for _, p := range project.Series {
		charted += p.Requests
	}
	if charted != 3 {
		t.Errorf("the chart plots %d requests, want the same 3 the totals count", charted)
	}

	model, err := st.Overview(ctx, f.orgID, from, to, ReportScope{Alias: "keera-code"})
	if err != nil {
		t.Fatalf("Overview by model: %v", err)
	}
	if model.Requests != 3 || model.CostMicros != 9500 {
		t.Errorf("by model = %d requests / %d micros, want 3 / 9500",
			model.Requests, model.CostMicros)
	}
	if len(model.TopProjects) != 2 {
		t.Errorf("TopProjects = %+v, want both projects that called this model", model.TopProjects)
	}

	key, err := st.Overview(ctx, f.orgID, from, to, ReportScope{KeyID: "key_2"})
	if err != nil {
		t.Fatalf("Overview by key: %v", err)
	}
	if key.Requests != 1 || key.CostMicros != 9000 {
		t.Errorf("by key = %d requests / %d micros, want 1 / 9000",
			key.Requests, key.CostMicros)
	}
}

// A request with no steps is told apart from one whose steps all took no time:
// the panel draws nothing for the first.
func TestRequestsCarryWhereTheirTimeWent(t *testing.T) {
	st, ctx := db(t)
	f := newFixture(t, st, ctx)
	now := time.Now().UTC().Truncate(time.Second)

	steps := []Span{
		{Name: SpanAuth, At: 0, For: 120},
		{Name: SpanReceive, At: 130, For: 2400},
		{Name: SpanAdmit, At: 2540, For: 95},
		{Name: SpanFilter, Of: "redact", At: 2640, For: 310000, Note: "rewrote"},
		{
			Name: SpanUpstream, Of: "keera-code", At: 312700, For: 890000,
			Note: "answered 200",
		},
	}
	if err := st.WriteEvents(ctx, []Event{
		{
			TS: now.Add(-time.Hour), OrgID: f.orgID, ProjectID: f.projectID, KeyID: f.keyID,
			Alias: "keera-code", Status: 200, Latency: 1203 * time.Millisecond,
			Spans: steps,
		},
		{
			TS: now, OrgID: f.orgID, ProjectID: f.projectID, KeyID: f.keyID,
			Alias: "keera-code", Status: 200, Latency: time.Second,
		},
	}); err != nil {
		t.Fatalf("WriteEvents: %v", err)
	}

	rows, err := st.Requests(ctx, RequestQuery{OrgID: f.orgID})
	if err != nil {
		t.Fatalf("Requests: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("%d rows, want 2", len(rows))
	}
	if rows[0].Spans != nil {
		t.Errorf("a request that recorded no steps came back with %v; nothing and "+
			"nowhere have to stay different things", rows[0].Spans)
	}
	if !slices.Equal(rows[1].Spans, steps) {
		t.Errorf("the steps came back as %+v, want %+v", rows[1].Spans, steps)
	}
}

// The request log holds served rows as well as failures.
func TestRequestsCarryWhatWasServedAndWhatWasNot(t *testing.T) {
	st, ctx := db(t)
	f := newFixture(t, st, ctx)
	now := time.Now().UTC().Truncate(time.Second)

	if err := st.WriteEvents(ctx, []Event{
		{
			TS: now.Add(-4 * time.Hour), OrgID: f.orgID, ProjectID: f.projectID, KeyID: f.keyID,
			Alias: "keera-code", InputTokens: 1000, OutputTokens: 200,
			CostMicros: 2500, Status: 200, Latency: 4 * time.Second,
			TTFT: 300 * time.Millisecond, Stream: true,
		},
		{
			TS: now.Add(-3 * time.Hour), OrgID: f.orgID, ProjectID: f.projectID, KeyID: f.keyID,
			Alias: "keera-code", Status: 500, Error: "CUDA out of memory",
		},
		{
			TS: now.Add(-2 * time.Hour), OrgID: f.orgID, ProjectID: f.projectID, KeyID: f.keyID,
			Alias: "keera-fast", Status: 429, Error: "over the rate limit",
		},
		{
			TS: now.Add(-time.Hour), OrgID: f.orgID, ProjectID: f.projectID, KeyID: f.keyID,
			Alias: "keera-code", Status: 200, Error: "the stream ended early",
			Canceled: true, Estimated: true, OutputTokens: 12,
		},
	}); err != nil {
		t.Fatalf("WriteEvents: %v", err)
	}

	all, err := st.Requests(ctx, RequestQuery{OrgID: f.orgID})
	if err != nil {
		t.Fatalf("Requests: %v", err)
	}
	if len(all) != 4 {
		t.Fatalf("%d rows, want every request including the served one", len(all))
	}
	// Newest first.
	if !all[0].CreatedAt.After(all[len(all)-1].CreatedAt) {
		t.Errorf("rows are not newest-first: %v then %v", all[0].CreatedAt, all[len(all)-1].CreatedAt)
	}

	served, err := st.Requests(ctx, RequestQuery{OrgID: f.orgID, Outcome: OutcomeOK})
	if err != nil {
		t.Fatalf("Requests(ok): %v", err)
	}
	if len(served) != 1 {
		t.Fatalf("%d served, want 1", len(served))
	}
	got := served[0]
	if got.InputTokens != 1000 || got.OutputTokens != 200 || got.CostMicros != 2500 {
		t.Errorf("tokens and cost = %d/%d/%d, want 1000/200/2500",
			got.InputTokens, got.OutputTokens, got.CostMicros)
	}
	if got.TTFTMS != 300 || got.LatencyMS != 4000 {
		t.Errorf("ttft/latency = %d/%d ms, want 300/4000 - a model that has gone slow "+
			"is only visible in the first of them", got.TTFTMS, got.LatencyMS)
	}
	if !got.Stream {
		t.Error("the row lost that it was streamed")
	}

	// An interruption is a 200 that did not finish: neither a failure nor a
	// refusal.
	cut, err := st.Requests(ctx, RequestQuery{OrgID: f.orgID, Outcome: OutcomeInterrupted})
	if err != nil {
		t.Fatalf("Requests(interrupted): %v", err)
	}
	if len(cut) != 1 || !cut[0].Canceled || !cut[0].Estimated {
		t.Errorf("interrupted = %+v, want the one cancelled row, marked estimated", cut)
	}

	// Scoped to a model, and paged on the id rather than an offset.
	fast, err := st.Requests(ctx, RequestQuery{OrgID: f.orgID, Alias: "keera-fast"})
	if err != nil {
		t.Fatalf("Requests(alias): %v", err)
	}
	if len(fast) != 1 || fast[0].Status != 429 {
		t.Errorf("by alias = %+v, want only the refused keera-fast call", fast)
	}
	page, err := st.Requests(ctx, RequestQuery{OrgID: f.orgID, Limit: 2})
	if err != nil {
		t.Fatalf("Requests(limit): %v", err)
	}
	if len(page) != 2 {
		t.Fatalf("%d rows on a page of 2", len(page))
	}
	next, err := st.Requests(ctx, RequestQuery{OrgID: f.orgID, Limit: 2, Before: page[1].ID})
	if err != nil {
		t.Fatalf("Requests(before): %v", err)
	}
	if len(next) != 2 || next[0].ID >= page[1].ID {
		t.Errorf("the second page = %+v, want the two older rows", next)
	}
}

// A live reader asks for everything past the newest row it has.
func TestRequestsAfterACursorIsWhatALiveReaderSees(t *testing.T) {
	st, ctx := db(t)
	f := newFixture(t, st, ctx)
	now := time.Now().UTC().Truncate(time.Second)

	// Empty: a reader with nothing on screen starts at zero.
	first, err := st.LatestEventID(ctx)
	if err != nil {
		t.Fatalf("LatestEventID: %v", err)
	}
	if first != 0 {
		t.Errorf("LatestEventID = %d on an empty log, want 0", first)
	}

	if err := st.WriteEvents(ctx, []Event{
		{
			TS: now.Add(-2 * time.Minute), OrgID: f.orgID, ProjectID: f.projectID, KeyID: f.keyID,
			Alias: "keera-code", Status: 200,
		},
		{
			TS: now.Add(-time.Minute), OrgID: f.orgID, ProjectID: f.projectID, KeyID: f.keyID,
			Alias: "keera-code", Status: 500, Error: "CUDA out of memory",
		},
	}); err != nil {
		t.Fatalf("WriteEvents: %v", err)
	}

	seen, err := st.LatestEventID(ctx)
	if err != nil {
		t.Fatalf("LatestEventID: %v", err)
	}
	if seen == 0 {
		t.Fatal("LatestEventID = 0 with two rows written")
	}
	// Caught up: a reader holding the newest row is sent nothing.
	none, err := st.Requests(ctx, RequestQuery{OrgID: f.orgID, After: seen})
	if err != nil {
		t.Fatalf("Requests(after): %v", err)
	}
	if len(none) != 0 {
		t.Fatalf("%d rows past the newest one, want none: %+v", len(none), none)
	}

	if err := st.WriteEvents(ctx, []Event{
		{
			TS: now, OrgID: f.orgID, ProjectID: f.projectID, KeyID: f.keyID,
			Alias: "keera-fast", Status: 429, Error: "over the rate limit",
		},
	}); err != nil {
		t.Fatalf("WriteEvents: %v", err)
	}
	fresh, err := st.Requests(ctx, RequestQuery{OrgID: f.orgID, After: seen})
	if err != nil {
		t.Fatalf("Requests(after): %v", err)
	}
	if len(fresh) != 1 || fresh[0].Alias != "keera-fast" {
		t.Fatalf("past the cursor = %+v, want only the newest request", fresh)
	}

	// The cursor combines with the other filters.
	served, err := st.Requests(ctx, RequestQuery{
		OrgID: f.orgID, After: seen, Outcome: OutcomeOK,
	})
	if err != nil {
		t.Fatalf("Requests(after, ok): %v", err)
	}
	if len(served) != 0 {
		t.Errorf("a reader watching served requests was sent %+v", served)
	}
	// Both ends of the cursor meet, so paging back and watching forward agree.
	older, err := st.Requests(ctx, RequestQuery{
		OrgID: f.orgID, After: 0, Before: fresh[0].ID,
	})
	if err != nil {
		t.Fatalf("Requests(before): %v", err)
	}
	if len(older) != 2 {
		t.Errorf("%d rows before the newest, want the two written first", len(older))
	}
}

// Writing the log sends a notification, so a panel shows requests at once.
func TestWriteEventsAnnouncesThatTheLogGrew(t *testing.T) {
	st, ctx := db(t)
	f := newFixture(t, st, ctx)

	pooled, err := st.pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	// Closed rather than released, so the LISTEN does not leak into later tests.
	conn := pooled.Hijack()
	defer conn.Close(t.Context())
	if _, err := conn.Exec(ctx, "LISTEN "+EventsChannel); err != nil {
		t.Fatalf("LISTEN: %v", err)
	}

	if err := st.WriteEvents(ctx, []Event{
		{
			TS: time.Now(), OrgID: f.orgID, ProjectID: f.projectID, KeyID: f.keyID,
			Alias: "keera-code", Status: 200,
		},
	}); err != nil {
		t.Fatalf("WriteEvents: %v", err)
	}

	waitCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	n, err := conn.WaitForNotification(waitCtx)
	if err != nil {
		t.Fatalf("WaitForNotification: %v", err)
	}
	if n.Channel != EventsChannel {
		t.Errorf("notification arrived on %q, want %q - a policy channel carrying "+
			"these would have every replica drop its cache several times a second",
			n.Channel, EventsChannel)
	}
}

// The counts cover the whole window, not one page.
func TestOutcomesCountTheWindowNotThePage(t *testing.T) {
	st, ctx := db(t)
	f := newFixture(t, st, ctx)
	now := time.Now().UTC().Truncate(time.Second)

	events := []Event{
		{
			TS: now.Add(-time.Hour), OrgID: f.orgID, ProjectID: f.projectID, KeyID: f.keyID,
			Alias: "keera-code", Status: 500, Error: "backend fell over",
		},
		{
			TS: now.Add(-time.Hour), OrgID: f.orgID, ProjectID: f.projectID, KeyID: f.keyID,
			Alias: "keera-code", Status: 402, Error: "budget spent",
		},
		{
			TS: now.Add(-time.Hour), OrgID: f.orgID, ProjectID: f.projectID, KeyID: f.keyID,
			Alias: "keera-code", Status: 200, Error: "cut short",
		},
		// Outside the window, and so outside every count.
		{
			TS: now.AddDate(0, 0, -10), OrgID: f.orgID, ProjectID: f.projectID, KeyID: f.keyID,
			Alias: "keera-code", Status: 200,
		},
	}
	for range 3 {
		events = append(events, Event{
			TS: now.Add(-time.Hour), OrgID: f.orgID,
			ProjectID: f.projectID, KeyID: f.keyID, Alias: "keera-code", Status: 200,
		})
	}
	if err := st.WriteEvents(ctx, events); err != nil {
		t.Fatalf("WriteEvents: %v", err)
	}

	q := RequestQuery{
		OrgID: f.orgID, ProjectID: f.projectID,
		From: now.Add(-6 * time.Hour), To: now.Add(time.Hour),
		// The chosen outcome does not narrow the counts.
		Outcome: OutcomeFailed, Limit: 1,
	}
	c, err := st.Outcomes(ctx, q)
	if err != nil {
		t.Fatalf("Outcomes: %v", err)
	}
	if c.Total != 6 {
		t.Errorf("Total = %d, want the 6 inside the window", c.Total)
	}
	if c.OK != 3 || c.Failed != 1 || c.Refused != 1 || c.Interrupted != 1 {
		t.Errorf("counts = %+v, want 3 served, 1 failed, 1 refused, 1 interrupted", c)
	}

	// A status does narrow them, so the total matches the rows shown.
	byStatus := q
	byStatus.Status = 402
	only, err := st.Outcomes(ctx, byStatus)
	if err != nil {
		t.Fatalf("Outcomes(status): %v", err)
	}
	if only.Total != 1 || only.Refused != 1 || only.OK != 0 {
		t.Errorf("counts under status 402 = %+v, want the one refused row and no others", only)
	}

	// Another project's traffic is not in this project's counts.
	if _, err := st.CreateProject(ctx, Project{ID: "project_2", OrgID: f.orgID, Name: "Data Science"}); err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	if err := st.WriteEvents(ctx, []Event{{
		TS: now.Add(-time.Hour), OrgID: f.orgID,
		ProjectID: "project_2", Alias: "keera-code", Status: 500, Error: "not ours",
	}}); err != nil {
		t.Fatalf("WriteEvents: %v", err)
	}
	again, err := st.Outcomes(ctx, q)
	if err != nil {
		t.Fatalf("Outcomes: %v", err)
	}
	if again.Failed != 1 {
		t.Errorf("Failed = %d after another project failed, want this project's 1", again.Failed)
	}

	// The live stream counts the whole window up to its cursor, then only the
	// rows past it.
	latest, err := st.LatestEventID(ctx)
	if err != nil {
		t.Fatalf("LatestEventID: %v", err)
	}
	upTo := q
	upTo.Before = latest + 1
	if c, err := st.Outcomes(ctx, upTo); err != nil || c != again {
		t.Errorf("counts up to the latest row = %+v, %v; want all of them, %+v", c, err, again)
	}
	past := q
	past.After = latest
	if c, err := st.Outcomes(ctx, past); err != nil || c.Total != 0 {
		t.Errorf("counts past the latest row = %+v, %v; want none", c, err)
	}
}

// A status class, such as 5xx, matches every status in it.
func TestRequestsNarrowToAClassOfStatuses(t *testing.T) {
	st, ctx := db(t)
	f := newFixture(t, st, ctx)
	now := time.Now().UTC().Truncate(time.Second)

	if err := st.WriteEvents(ctx, []Event{
		{
			TS: now.Add(-4 * time.Hour), OrgID: f.orgID, ProjectID: f.projectID, KeyID: f.keyID,
			Alias: "keera-code", Status: 200,
		},
		{
			TS: now.Add(-3 * time.Hour), OrgID: f.orgID, ProjectID: f.projectID, KeyID: f.keyID,
			Alias: "keera-code", Status: 402, Error: "budget spent",
		},
		{
			TS: now.Add(-2 * time.Hour), OrgID: f.orgID, ProjectID: f.projectID, KeyID: f.keyID,
			Alias: "keera-code", Status: 429, Error: "over the rate limit",
		},
		{
			TS: now.Add(-time.Hour), OrgID: f.orgID, ProjectID: f.projectID, KeyID: f.keyID,
			Alias: "keera-code", Status: 503, Error: "nothing serving",
		},
	}); err != nil {
		t.Fatalf("WriteEvents: %v", err)
	}

	client, err := st.Requests(ctx, RequestQuery{OrgID: f.orgID, StatusClass: 4})
	if err != nil {
		t.Fatalf("Requests(4xx): %v", err)
	}
	if len(client) != 2 {
		t.Fatalf("%d rows for 4XX, want the refused two", len(client))
	}
	for _, r := range client {
		if r.Status < 400 || r.Status > 499 {
			t.Errorf("status %d came back under 4XX", r.Status)
		}
	}

	server, err := st.Requests(ctx, RequestQuery{OrgID: f.orgID, StatusClass: 5})
	if err != nil {
		t.Fatalf("Requests(5xx): %v", err)
	}
	if len(server) != 1 || server[0].Status != 503 {
		t.Errorf("5XX = %+v, want only the 503", server)
	}

	// The counts obey the class, as they obey an exact status.
	c, err := st.Outcomes(ctx, RequestQuery{OrgID: f.orgID, StatusClass: 4})
	if err != nil {
		t.Fatalf("Outcomes(4xx): %v", err)
	}
	if c.Total != 2 || c.Refused != 2 || c.OK != 0 || c.Failed != 0 {
		t.Errorf("counts under 4XX = %+v, want the two refused rows and no others", c)
	}
}

// The filter choices are read from the log, so only values that occurred are
// offered.
func TestRequestFiltersOfferOnlyWhatOccurred(t *testing.T) {
	st, ctx := db(t)
	f := newFixture(t, st, ctx)
	now := time.Now().UTC().Truncate(time.Second)

	if _, err := st.AddUser(ctx, "user_1", f.orgID, "dev@example.ch", "", "member"); err != nil {
		t.Fatalf("AddUser: %v", err)
	}
	if err := st.WriteEvents(ctx, []Event{
		{
			TS: now.Add(-time.Hour), OrgID: f.orgID, ProjectID: f.projectID, KeyID: f.keyID,
			UserID: "user_1", Alias: "keera-code", Status: 200,
		},
		{
			TS: now.Add(-time.Hour), OrgID: f.orgID, ProjectID: f.projectID, KeyID: f.keyID,
			UserID: "user_1", Alias: "keera-code", Status: 500, Error: "backend fell over",
		},
		{
			TS: now.Add(-time.Hour), OrgID: f.orgID, ProjectID: f.projectID, KeyID: f.keyID,
			Alias: "keera-fast", Status: 500, Error: "backend fell over",
		},
		// Outside the window, so outside every facet.
		{
			TS: now.AddDate(0, 0, -10), OrgID: f.orgID, ProjectID: f.projectID, KeyID: f.keyID,
			Alias: "keera-retired", Status: 200,
		},
	}); err != nil {
		t.Fatalf("WriteEvents: %v", err)
	}

	q := RequestQuery{
		OrgID: f.orgID,
		From:  now.Add(-6 * time.Hour), To: now.Add(time.Hour),
		// A chosen filter does not narrow the facets.
		Alias: "keera-code",
	}
	all, err := st.RequestFilters(ctx, q)
	if err != nil {
		t.Fatalf("RequestFilters: %v", err)
	}
	if len(all.Models) != 2 {
		t.Errorf("models = %+v, want the two called inside the window and not the "+
			"retired one, and not narrowed to the alias already selected", all.Models)
	}
	if len(all.Models) > 0 && (all.Models[0].Value != "keera-code" || all.Models[0].Count != 2) {
		t.Errorf("models[0] = %+v, want keera-code with 2 - the busiest first, so that "+
			"the one that matters is the one at the top", all.Models[0])
	}
	if len(all.Keys) != 1 || all.Keys[0].Count != 3 {
		t.Errorf("keys = %+v, want the one key with all 3 rows", all.Keys)
	}
	if len(all.Projects) != 1 || all.Projects[0].Value != f.projectID {
		t.Errorf("projects = %+v, want the one project", all.Projects)
	}
	// A row with no person is not a blank entry.
	if len(all.Users) != 1 || all.Users[0].Value != "user_1" || all.Users[0].Count != 2 {
		t.Errorf("users = %+v, want user_1 with its 2 rows and no empty value", all.Users)
	}
	if len(all.Statuses) != 2 {
		t.Errorf("statuses = %+v, want the 200 and the 500", all.Statuses)
	}

	// The outcome does narrow them.
	failed, err := st.RequestFilters(ctx, RequestQuery{
		OrgID: f.orgID, From: q.From, To: q.To, Outcome: OutcomeFailed,
	})
	if err != nil {
		t.Fatalf("RequestFilters(failed): %v", err)
	}
	if len(failed.Models) != 2 {
		t.Errorf("models under failed = %+v, want the two that failed", failed.Models)
	}
	if len(failed.Statuses) != 1 || failed.Statuses[0].Value != "500" {
		t.Errorf("statuses under failed = %+v, want only the 500", failed.Statuses)
	}
	if len(failed.Users) != 1 || failed.Users[0].Count != 1 {
		t.Errorf("users under failed = %+v, want the one failed row that had a person "+
			"on it", failed.Users)
	}
}

// The log ranks the whole window, not one page.
func TestRequestsRankTheWholeWindow(t *testing.T) {
	st, ctx := db(t)
	f := newFixture(t, st, ctx)
	now := time.Now().UTC().Truncate(time.Second)

	if err := st.WriteEvents(ctx, []Event{
		{
			TS: now.Add(-5 * time.Hour), OrgID: f.orgID, KeyID: f.keyID, Alias: "keera-code",
			Status: 200, CostMicros: 9000, InputTokens: 10, TTFT: time.Second,
		},
		{
			TS: now.Add(-4 * time.Hour), OrgID: f.orgID, KeyID: f.keyID, Alias: "keera-code",
			Status: 200, CostMicros: 10, InputTokens: 5000, TTFT: 100 * time.Millisecond,
		},
		{
			TS: now.Add(-3 * time.Hour), OrgID: f.orgID, KeyID: f.keyID, Alias: "keera-code",
			Status: 200, CostMicros: 20, InputTokens: 20, TTFT: 8 * time.Second,
		},
		{
			TS: now.Add(-time.Hour), OrgID: f.orgID, KeyID: f.keyID, Alias: "keera-code",
			Status: 200, CostMicros: 30, InputTokens: 30, TTFT: 200 * time.Millisecond,
		},
	}); err != nil {
		t.Fatalf("WriteEvents: %v", err)
	}

	for _, tc := range []struct {
		sort Sort
		want func(Request) bool
	}{
		{SortRecent, func(r Request) bool { return r.CostMicros == 30 }},
		{SortCost, func(r Request) bool { return r.CostMicros == 9000 }},
		{SortTokens, func(r Request) bool { return r.InputTokens == 5000 }},
		{SortFirstToken, func(r Request) bool { return r.TTFTMS == 8000 }},
	} {
		got, err := st.Requests(ctx, RequestQuery{OrgID: f.orgID, Sort: tc.sort, Limit: 1})
		if err != nil {
			t.Fatalf("Requests(%q): %v", tc.sort, err)
		}
		if len(got) != 1 || !tc.want(got[0]) {
			t.Errorf("%q puts %+v first", tc.sort, got)
		}
	}
}

// The cached share of a prompt is kept, as it is charged at its own rate.
func TestRequestsCarryTheCachedShareOfThePrompt(t *testing.T) {
	st, ctx := db(t)
	f := newFixture(t, st, ctx)
	now := time.Now().UTC().Truncate(time.Second)

	if err := st.WriteEvents(ctx, []Event{
		{
			TS: now.Add(-time.Minute), OrgID: f.orgID, ProjectID: f.projectID, KeyID: f.keyID,
			Alias: "keera-code", Status: 200, InputTokens: 1000, CachedInputTokens: 900,
			OutputTokens: 500, CostMicros: 2190,
		},
		// A self-hosted model caches nothing, which reads as zero cached.
		{
			TS: now, OrgID: f.orgID, ProjectID: f.projectID, KeyID: f.keyID,
			Alias: "keera-code", Status: 200, InputTokens: 1000, OutputTokens: 500,
			CostMicros: 3000,
		},
	}); err != nil {
		t.Fatalf("WriteEvents: %v", err)
	}

	rows, err := st.Requests(ctx, RequestQuery{OrgID: f.orgID})
	if err != nil {
		t.Fatalf("Requests: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("%d rows, want 2", len(rows))
	}
	if rows[0].CachedInputTokens != 0 {
		t.Errorf("a request that cached nothing came back with %d cached",
			rows[0].CachedInputTokens)
	}
	if rows[1].InputTokens != 1000 || rows[1].CachedInputTokens != 900 {
		t.Errorf("tokens = %d in, %d cached; want the whole prompt 1000 and the "+
			"900 of it the provider had already read",
			rows[1].InputTokens, rows[1].CachedInputTokens)
	}
}

// Either the gateway's request id or the client's own finds the row, which
// carries both.
func TestARequestIsFoundByEitherID(t *testing.T) {
	st, ctx := db(t)
	f := newFixture(t, st, ctx)
	now := time.Now().UTC().Truncate(time.Second)

	if err := st.WriteEvents(ctx, []Event{
		{
			TS: now.Add(-time.Hour), OrgID: f.orgID, KeyID: f.keyID, Alias: "keera-code",
			Status: 200, RequestID: "req_1", ClientRequestID: "job-12",
		},
		{
			TS: now.Add(-time.Hour), OrgID: f.orgID, KeyID: f.keyID, Alias: "keera-code",
			Status: 200, RequestID: "req_2",
		},
		{
			TS: now.Add(-time.Hour), OrgID: "org_2", KeyID: "key_9", Alias: "keera-code",
			Status: 200, RequestID: "req_3", ClientRequestID: "job-12",
		},
	}); err != nil {
		t.Fatalf("WriteEvents: %v", err)
	}

	for _, id := range []string{"req_1", "job-12"} {
		rows, err := st.Requests(ctx, RequestQuery{OrgID: f.orgID, RequestID: id})
		if err != nil {
			t.Fatalf("Requests: %v", err)
		}
		if len(rows) != 1 || rows[0].RequestID != "req_1" || rows[0].ClientRequestID != "job-12" {
			t.Errorf("by %s: rows = %+v, want this tenant's req_1 with both ids", id, rows)
		}
		counts, err := st.Outcomes(ctx, RequestQuery{OrgID: f.orgID, RequestID: id})
		if err != nil {
			t.Fatalf("Outcomes: %v", err)
		}
		if counts.Total != 1 {
			t.Errorf("by %s: counted %d, want the one row the log shows", id, counts.Total)
		}
	}

	rows, err := st.Requests(ctx, RequestQuery{OrgID: f.orgID, RequestID: "req_2"})
	if err != nil {
		t.Fatalf("Requests: %v", err)
	}
	if len(rows) != 1 || rows[0].ClientRequestID != "" {
		t.Errorf("rows = %+v, want req_2 with no client id", rows)
	}
}

// Rows written before v0.10.0 hold their steps as jsonb objects.
func TestRequestsWrittenBeforeCompactSpansKeepTheirSteps(t *testing.T) {
	st, ctx := db(t)
	f := newFixture(t, st, ctx)
	if _, err := st.pool.Exec(ctx, `INSERT INTO usage_events
		(org_id, alias, status, latency_ms, spans_jsonb)
		VALUES ($1, 'keera-code', 200, 5,
		        '[{"name":"upstream","of":"keera-code","at_us":10,"for_us":20}]')`,
		f.orgID); err != nil {
		t.Fatal(err)
	}
	rows, err := st.Requests(ctx, RequestQuery{OrgID: f.orgID})
	if err != nil {
		t.Fatalf("Requests: %v", err)
	}
	want := []Span{{Name: SpanUpstream, Of: "keera-code", At: 10, For: 20}}
	if len(rows) != 1 || !slices.Equal(rows[0].Spans, want) {
		t.Errorf("rows = %+v, want one with steps %+v", rows, want)
	}
}

// A mirror step's copy is marked, and the log can keep or leave out copies,
// with counts and facets that agree.
func TestRequestsSplitByOrigin(t *testing.T) {
	st, ctx := db(t)
	f := newFixture(t, st, ctx)
	now := time.Now().UTC().Truncate(time.Second)

	if err := st.WriteEvents(ctx, []Event{
		{
			TS: now.Add(-2 * time.Hour), OrgID: f.orgID, KeyID: f.keyID, Alias: "keera-code",
			Status: 200, RequestID: "req_a", Router: "keera-auto", RouterOutcome: RouterChose,
		},
		{
			TS: now.Add(-2 * time.Hour), OrgID: f.orgID, KeyID: f.keyID, Alias: "keera-trial",
			Status: 502, Error: "backend fell over", RequestID: "req_a",
			Router: "keera-auto", RouterOutcome: RouterMirrored,
		},
		// A request no router touched is a client's too.
		{
			TS: now.Add(-time.Hour), OrgID: f.orgID, KeyID: f.keyID, Alias: "keera-fast",
			Status: 200, RequestID: "req_b",
		},
	}); err != nil {
		t.Fatalf("WriteEvents: %v", err)
	}
	window := RequestQuery{OrgID: f.orgID, From: now.Add(-6 * time.Hour), To: now.Add(time.Hour)}

	for _, tc := range []struct {
		origin Origin
		want   []string
		failed int64
	}{
		{OriginAny, []string{"keera-fast", "keera-trial", "keera-code"}, 1},
		{OriginClient, []string{"keera-fast", "keera-code"}, 0},
		{OriginMirror, []string{"keera-trial"}, 1},
	} {
		q := window
		q.Origin = tc.origin
		rows, err := st.Requests(ctx, q)
		if err != nil {
			t.Fatalf("Requests(%q): %v", tc.origin, err)
		}
		var got []string
		for _, r := range rows {
			got = append(got, r.Alias)
			if r.Mirror != (r.Alias == "keera-trial") {
				t.Errorf("%s: mirror = %v, want it only on the copy", r.Alias, r.Mirror)
			}
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("origin %q: rows = %v, want %v", tc.origin, got, tc.want)
		}
		c, err := st.Outcomes(ctx, q)
		if err != nil {
			t.Fatalf("Outcomes(%q): %v", tc.origin, err)
		}
		if c.Total != int64(len(tc.want)) || c.Failed != tc.failed {
			t.Errorf("origin %q: counts = %+v, want %d in all and %d failed, as the "+
				"table beside them", tc.origin, c, len(tc.want), tc.failed)
		}
	}

	facets, err := st.RequestFilters(ctx, window)
	if err != nil {
		t.Fatalf("RequestFilters: %v", err)
	}
	want := []FacetCount{{Value: "client", Count: 2}, {Value: "mirror", Count: 1}}
	if !slices.Equal(facets.Origins, want) {
		t.Errorf("origins = %+v, want %+v", facets.Origins, want)
	}
}
