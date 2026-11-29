package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/bespinian/keera-gateway/internal/policy"
)

const mcpColumns = `SELECT org_id, alias, url, description, auth_header, api_key_ct, enabled`

func scanMCPServer(r row) (policy.MCPServer, error) {
	var m policy.MCPServer
	if err := r.Scan(&m.OrgID, &m.Alias, &m.URL, &m.Description, &m.AuthHeader,
		&m.APIKeyCiphertext, &m.Enabled); err != nil {
		return policy.MCPServer{}, err
	}
	m.HasAPIKey = len(m.APIKeyCiphertext) > 0
	return m, nil
}

func (s *Store) LoadMCPServers(ctx context.Context) ([]policy.MCPServer, error) {
	return queryAll(ctx, s.pool, scanMCPServer, mcpColumns+" FROM mcp_servers ORDER BY org_id, alias")
}

func (s *Store) ListMCPServers(ctx context.Context, orgID string) ([]policy.MCPServer, error) {
	return queryAll(ctx, s.pool, scanMCPServer, mcpColumns+" FROM mcp_servers WHERE org_id = $1 ORDER BY alias", orgID)
}

func (s *Store) MCPServer(ctx context.Context, orgID, alias string) (policy.MCPServer, error) {
	m, err := scanMCPServer(s.pool.QueryRow(ctx,
		mcpColumns+" FROM mcp_servers WHERE org_id = $1 AND alias = $2", orgID, alias))
	return m, notFound(err)
}

// UpsertMCPServer creates or replaces one of an organisation's servers, and
// does with its stored credential what cred says.
func (s *Store) UpsertMCPServer(ctx context.Context, m policy.MCPServer, cred Credential) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO mcp_servers (org_id, alias, url, description,
		auth_header, enabled, api_key_ct, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$8, now())
		ON CONFLICT (org_id, alias) DO UPDATE SET url = EXCLUDED.url,
			description = EXCLUDED.description, auth_header = EXCLUDED.auth_header,
			enabled = EXCLUDED.enabled,
			api_key_ct = CASE WHEN $7 THEN EXCLUDED.api_key_ct ELSE mcp_servers.api_key_ct END,
			updated_at = now()`,
		m.OrgID, m.Alias, m.URL, m.Description, m.AuthHeader, m.Enabled, cred.set, cred.sealed)
	return err
}

func (s *Store) DeleteMCPServer(ctx context.Context, orgID, alias string) error {
	return s.execOne(ctx, "DELETE FROM mcp_servers WHERE org_id = $1 AND alias = $2", orgID, alias)
}

// ToolOutcome is what came of one tool call.
type ToolOutcome string

// The outcomes a tool call can have.
const (
	ToolOK ToolOutcome = "ok"
	// ToolFailed is a result the tool itself marked as a failure.
	ToolFailed ToolOutcome = "tool_error"
	// ToolNoResult is a call that got no result, from the server or the gateway.
	ToolNoResult ToolOutcome = "error"
	ToolDenied   ToolOutcome = "denied"
	ToolRefused  ToolOutcome = "refused"
	// ToolInputRequired is a server asking for the user's input before it
	// answers. The client then sends the call again.
	ToolInputRequired ToolOutcome = "input_required"
)

// ToolCall is the part of an event that makes it a tool call rather than an
// inference request. Its cost goes to the same budgets.
type ToolCall struct {
	Server      string
	Tool        string
	Outcome     ToolOutcome
	ArgBytes    int
	ResultBytes int
}

func queueToolCall(batch *pgx.Batch, e Event) {
	t := e.Tool
	batch.Queue(`INSERT INTO tool_calls (ts, org_id, project_id, user_id, key_id, server, tool,
		outcome, latency_ms, arg_bytes, result_bytes, cost_micros, error, session_key, client)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)`,
		e.TS, e.OrgID, nullable(e.ProjectID), nullable(e.UserID), nullable(e.KeyID),
		t.Server, t.Tool, string(t.Outcome), e.Latency.Milliseconds(), t.ArgBytes, t.ResultBytes,
		e.CostMicros, nullable(truncate(e.Error, maxErrorBytes)), nullable(e.SessionKey),
		nullable(e.Client))
	queueFilterRuns(batch, e)
}

// ToolCallRow is one tool call as the control API returns it.
type ToolCallRow struct {
	ID          int64       `json:"id"`
	CreatedAt   time.Time   `json:"created_at"`
	ProjectID   string      `json:"project_id,omitempty"`
	UserID      string      `json:"user_id,omitempty"`
	KeyID       string      `json:"key_id,omitempty"`
	Server      string      `json:"server"`
	Tool        string      `json:"tool"`
	Outcome     ToolOutcome `json:"outcome"`
	LatencyMS   int         `json:"latency_ms"`
	ArgBytes    int         `json:"arg_bytes"`
	ResultBytes int         `json:"result_bytes"`
	CostMicros  int64       `json:"cost_micros"`
	Error       string      `json:"error,omitempty"`
	SessionKey  string      `json:"session_key,omitempty"`
	Client      string      `json:"client,omitempty"`
}

// ToolCallQuery narrows a list of tool calls. OrgID is required; the rest are
// optional.
type ToolCallQuery struct {
	OrgID     string
	ProjectID string
	KeyID     string
	UserID    string
	Server    string
	Tool      string
	From      time.Time
	To        time.Time
	Limit     int
	// Before pages backwards by id, as the request log does.
	Before int64
}

// toolWhere is the condition every tool-call query shares, on $1 to $8. The
// log is always read one organisation at a time.
const toolWhere = ` WHERE org_id = $1 AND ts >= $2 AND ts < $3
	AND ($4 = '' OR project_id = $4) AND ($5 = '' OR key_id = $5)
	AND ($6 = '' OR user_id = $6) AND ($7 = '' OR server = $7) AND ($8 = '' OR tool = $8)`

func (q ToolCallQuery) args() []any {
	return []any{q.OrgID, q.From, q.To, q.ProjectID, q.KeyID, q.UserID, q.Server, q.Tool}
}

// ListToolCalls reads tool calls, newest first.
func (s *Store) ListToolCalls(ctx context.Context, q ToolCallQuery) ([]ToolCallRow, error) {
	return queryAll(ctx, s.pool, scanToolCall, toolCallColumns+toolWhere+`
		AND ($9 = 0 OR id < $9) ORDER BY id DESC LIMIT $10`,
		append(q.args(), q.Before, pageLimit(q.Limit, 100, 5000))...)
}

const toolCallColumns = `SELECT id, ts, COALESCE(project_id, ''), COALESCE(user_id, ''),
	COALESCE(key_id, ''), server, tool, outcome, latency_ms, arg_bytes, result_bytes,
	cost_micros, COALESCE(error, ''), COALESCE(session_key, ''), COALESCE(client, '')
	FROM tool_calls`

func scanToolCall(r row) (ToolCallRow, error) {
	var t ToolCallRow
	err := r.Scan(&t.ID, &t.CreatedAt, &t.ProjectID, &t.UserID, &t.KeyID, &t.Server, &t.Tool, &t.Outcome,
		&t.LatencyMS, &t.ArgBytes, &t.ResultBytes, &t.CostMicros, &t.Error, &t.SessionKey,
		&t.Client)
	return t, err
}

// SessionToolCalls reads the tool calls between a session's first and last
// request, oldest first. A session the client named matches its calls by that
// name; any other matches by key, which may include a parallel task's calls.
func (s *Store) SessionToolCalls(ctx context.Context, orgID string, a AgentSession) ([]ToolCallRow, error) {
	return queryAll(ctx, s.pool, scanToolCall, toolCallColumns+`
		WHERE ($1 = '' OR org_id = $1)
		  AND CASE WHEN $2 THEN session_key = $3 ELSE key_id = $4 END
		  AND ts >= $5 AND ts <= $6
		ORDER BY ts, id LIMIT 1000`,
		orgID, a.Stated, a.SessionKey, a.KeyID, a.StartedAt, a.EndedAt)
}

// ToolSummary is one tool's calls inside a window, added up.
type ToolSummary struct {
	Server          string `json:"server"`
	Tool            string `json:"tool"`
	Calls           int64  `json:"calls"`
	Failed          int64  `json:"failed"`
	Denied          int64  `json:"denied"`
	Refused         int64  `json:"refused"`
	LatencyMedianMS int64  `json:"latency_median_ms"`
	ArgBytes        int64  `json:"arg_bytes"`
	ResultBytes     int64  `json:"result_bytes"`
}

// SummarizeToolCalls adds up the calls of each tool inside a window, most
// called first. Failed counts both a tool's own failures and calls that got
// no result.
func (s *Store) SummarizeToolCalls(ctx context.Context, q ToolCallQuery) ([]ToolSummary, error) {
	return queryAll(ctx, s.pool, scanToolSummary, `SELECT server, tool, count(*),
		`+countOf("outcome", ToolFailed, ToolNoResult)+`,
		`+countOf("outcome", ToolDenied)+`,
		`+countOf("outcome", ToolRefused)+`,
		COALESCE(round(percentile_cont(0.5) WITHIN GROUP (ORDER BY latency_ms)), 0)::bigint,
		COALESCE(sum(arg_bytes), 0),
		COALESCE(sum(result_bytes), 0)
		FROM tool_calls`+toolWhere+` GROUP BY server, tool ORDER BY count(*) DESC, server, tool`,
		q.args()...)
}

// ToolCallPoint is one bucket of an MCP server's chart.
type ToolCallPoint struct {
	At     time.Time `json:"at"`
	Calls  int64     `json:"calls"`
	Failed int64     `json:"failed"`
}

// ToolCallSeries counts the calls in each bucket of a window, hourly or daily
// as the dashboard's chart is. Failed counts what the summary counts as failed.
func (s *Store) ToolCallSeries(ctx context.Context, q ToolCallQuery) (string, []ToolCallPoint, error) {
	bucket := chartBucket(q.From, q.To)
	points, err := queryAll(ctx, s.pool, scanToolCallPoint, `
		WITH buckets AS (SELECT `+bucketSeries("$9", "$2", "$3")+` AS at), calls AS (
		    SELECT date_trunc($9, ts) AS at, count(*) AS calls,
		           `+countOf("outcome", ToolFailed, ToolNoResult)+` AS failed
		    FROM tool_calls`+toolWhere+`
		    GROUP BY 1
		)
		SELECT b.at, COALESCE(c.calls, 0), COALESCE(c.failed, 0)
		FROM buckets b LEFT JOIN calls c ON c.at = b.at
		ORDER BY b.at`, append(q.args(), bucket)...)
	return bucket, points, err
}

func scanToolCallPoint(r row) (ToolCallPoint, error) {
	var p ToolCallPoint
	err := r.Scan(&p.At, &p.Calls, &p.Failed)
	return p, err
}

func scanToolSummary(r row) (ToolSummary, error) {
	var t ToolSummary
	err := r.Scan(&t.Server, &t.Tool, &t.Calls, &t.Failed, &t.Denied, &t.Refused, &t.LatencyMedianMS,
		&t.ArgBytes, &t.ResultBytes)
	return t, err
}
