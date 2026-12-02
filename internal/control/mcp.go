package control

import (
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/bespinian/keera-gateway/internal/authn"
	"github.com/bespinian/keera-gateway/internal/httpx"
	"github.com/bespinian/keera-gateway/internal/policy"
	"github.com/bespinian/keera-gateway/internal/registry"
	"github.com/bespinian/keera-gateway/internal/store"
)

// The MCP servers the gateway stands in front of, and the log of their tool
// calls. A server belongs to one organisation, and its administrators change
// it. See https://docs.keera.ch/manage/mcp/.

// listMCPServers is readable by anyone in the organisation: a developer needs
// to know which servers exist to connect to them. Their addresses are for the
// organisation's administrators.
func (s *Server) listMCPServers(w http.ResponseWriter, r *http.Request, p *authn.Principal) {
	orgID, ok := s.queryOrg(w, r, p)
	if !ok {
		return
	}
	servers, err := s.st.ListMCPServers(r.Context(), orgID)
	if err != nil {
		s.fail(w, err)
		return
	}
	admin := p.CanAdminOrg(orgID)
	for i := range servers {
		if !admin {
			servers[i].URL = ""
			servers[i].AuthHeader = ""
			servers[i].HasAPIKey = false
		}
		servers[i].APIKeyCiphertext = nil
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": servers})
}

func (s *Server) putMCPServer(w http.ResponseWriter, r *http.Request, p *authn.Principal) {
	orgID, ok := s.adminOrg(w, r, p)
	if !ok {
		return
	}
	var body struct {
		URL         string `json:"url"`
		Description string `json:"description"`
		AuthHeader  string `json:"auth_header"`
		// Enabled is a pointer, so leaving it out keeps the stored state, and a
		// new server starts on.
		Enabled *bool `json:"enabled"`
		// APIKey is write-only. Nil leaves the stored one alone, and "" clears it.
		APIKey *string `json:"api_key"`
	}
	if !readJSON(w, r, &body) {
		return
	}
	m := policy.MCPServer{
		OrgID: orgID, Alias: r.PathValue("alias"), URL: body.URL, Description: body.Description,
		AuthHeader: body.AuthHeader,
	}
	if msg := normalizeMCPServer(&m); msg != "" {
		badRequest(w, msg)
		return
	}
	credential := trimmedCredential(body.APIKey)
	existing, err := s.st.MCPServer(r.Context(), orgID, m.Alias)
	found, ok := s.replacing(w, err)
	if !ok {
		return
	}
	if found && existing.HasAPIKey && body.APIKey == nil && !sameOrigins([]string{existing.URL}, []string{m.URL}) {
		badRequest(w, keyNotMoved("url"))
		return
	}
	m.Enabled = enabledAfterPut(body.Enabled, found, existing.Enabled)
	var cred store.Credential
	if body.APIKey != nil {
		cred = s.sealCredential(registry.MCPSecretName(orgID, m.Alias), credential)
	}
	if err := s.st.UpsertMCPServer(r.Context(), m, cred); err != nil {
		s.fail(w, err)
		return
	}
	s.auditf(r, p, orgID, "mcp_server.put", "mcp_server", m.Alias, m)
	if body.APIKey != nil {
		s.auditCredential(r, p, orgID, "mcp_server", m.Alias, credential)
	}
	s.changed(r, orgID)
	// Read back, so has_api_key says what is stored.
	stored, err := s.st.MCPServer(r.Context(), orgID, m.Alias)
	if err != nil {
		s.fail(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, stored)
}

// normalizeMCPServer tidies a server's fields and says what is wrong with it,
// or "" when nothing is.
func normalizeMCPServer(m *policy.MCPServer) string {
	if !policy.ValidAlias(m.Alias) {
		return badAlias(m.Alias)
	}
	u, ok := cleanURL(m.URL)
	if !ok {
		return "'url' must be the server's http or https endpoint, such as " +
			"https://mcp.example.com/mcp"
	}
	m.URL = u
	m.Description = strings.TrimSpace(m.Description)
	if m.AuthHeader, ok = cleanHeader(m.AuthHeader); !ok {
		return "'auth_header' " + strconv.Quote(m.AuthHeader) + " is not a header name"
	}
	return ""
}

// cleanURL tidies the http or https address of a service the gateway calls,
// and reports whether it is one.
func cleanURL(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", false
	}
	return u.String(), true
}

// cleanHeader tidies the name of the header a credential goes in, and reports
// whether it is one. Empty means Authorization, as a bearer token.
func cleanHeader(name string) (string, bool) {
	if name = strings.TrimSpace(name); name == "" {
		return "", true
	}
	name = http.CanonicalHeaderKey(name)
	return name, policy.ValidHeaderName(name)
}

// deleteMCPServer keeps a server that is still in use: a guardrail naming a
// missing server cannot be saved again.
func (s *Server) deleteMCPServer(w http.ResponseWriter, r *http.Request, p *authn.Principal) {
	s.deleteUnused(w, r, p, "mcp_server", s.st.MCPServerUsers, s.st.DeleteMCPServer, func(alias, users string) string {
		return "the MCP server '" + alias + "' is in the tool allow-list of " + users +
			", so take it off them first"
	})
}

// toolCalls is the tool-call log of one organisation, newest first, with
// summary=1 the calls of each tool added up, or with series=1 the calls over
// time for a chart. It needs the organisation: two
// organisations can each have a server of the same name, and their calls
// would add up as one.
func (s *Server) toolCalls(w http.ResponseWriter, r *http.Request, p *authn.Principal) {
	if !s.requireAdmin(w, p) {
		return
	}
	orgID, from, to, ok := s.reportOrg(w, r, p)
	if !ok {
		return
	}
	sc, ok := s.entityScope(w, r, orgID)
	if !ok {
		return
	}
	q := r.URL.Query()
	tq := store.ToolCallQuery{
		OrgID: orgID, ProjectID: sc.ProjectID, KeyID: sc.KeyID, UserID: sc.UserID,
		Server: q.Get("server"), Tool: q.Get("tool"), From: from, To: to,
	}
	if tq.Limit, tq.Before, ok = page(w, q); !ok {
		return
	}
	if httpx.Flag(q, "series") {
		bucket, data, err := s.st.ToolCallSeries(r.Context(), tq)
		if err != nil {
			s.fail(w, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"from": from, "to": to, "bucket": bucket, "data": data})
		return
	}
	if httpx.Flag(q, "summary") {
		data, err := s.st.SummarizeToolCalls(r.Context(), tq)
		if err != nil {
			s.fail(w, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"from": from, "to": to, "data": data})
		return
	}
	data, err := s.st.ListToolCalls(r.Context(), tq)
	if err != nil {
		s.fail(w, err)
		return
	}
	out := map[string]any{"from": from, "to": to, "data": data}
	if len(data) > 0 {
		out["next_before"] = data[len(data)-1].ID
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

// checkAllowedTools refuses a tool allow-list with an entry that is not one,
// or that names a server the organisation does not have. Such an entry allows
// nothing, and a typo is better caught now than as a tool that never works.
func (s *Server) checkAllowedTools(w http.ResponseWriter, r *http.Request, orgID string, lim *policy.Limits) bool {
	if lim.AllowedTools == nil {
		return true
	}
	servers, err := s.st.ListMCPServers(r.Context(), orgID)
	if err != nil {
		s.fail(w, err)
		return false
	}
	var unknown []string
	for i, e := range lim.AllowedTools {
		e = strings.TrimSpace(e)
		lim.AllowedTools[i] = e
		if !policy.ValidToolEntry(e) {
			badRequest(w, "'"+e+"' is not a tool: write an MCP server's alias for all of its "+
				"tools, or alias/tool for one of them")
			return false
		}
		server, _, _ := strings.Cut(e, "/")
		if !slices.ContainsFunc(servers, func(m policy.MCPServer) bool { return m.Alias == server }) {
			unknown = append(unknown, server)
		}
	}
	if len(unknown) > 0 {
		badRequestCode(w, "mcp_server_not_found",
			"this organisation has no MCP server called "+strings.Join(unknown, ", ")+
				" (see: keera mcp list)")
		return false
	}
	return true
}
