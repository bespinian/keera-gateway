package control

import (
	"net/http"

	"github.com/bespinian/keera-gateway/internal/authn"
	"github.com/bespinian/keera-gateway/internal/connect"
	"github.com/bespinian/keera-gateway/internal/httpx"
)

// listConnect serves the client catalogue and the gateway address to put in
// it, for the panel and `keera connect` alike. The templates hold no secrets;
// it needs a sign-in only because a deployment may not publish its address.
func (s *Server) listConnect(w http.ResponseWriter, r *http.Request, _ *authn.Principal) {
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"data":        connect.Clients(),
		"gateway_url": s.gatewayURL(r),
	})
}

// renderConnect fills in every client's block for the models a key may call,
// the default first, so the panel shows what `keera connect` prints. The key
// is not sent: a block that holds it carries connect.KeyPlaceholder, which
// the panel replaces.
func (s *Server) renderConnect(w http.ResponseWriter, r *http.Request, _ *authn.Principal) {
	var in struct {
		Models []connect.Model `json:"models"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	type rendered struct {
		Client string `json:"client"`
		Config string `json:"config"`
		Run    string `json:"run"`
	}
	base := s.gatewayURL(r)
	out := []rendered{}
	for _, c := range connect.Clients() {
		out = append(out, rendered{Client: c.ID, Config: c.Render(base, in.Models), Run: c.RunFor(in.Models)})
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"data": out, "placeholder": connect.KeyPlaceholder,
	})
}
