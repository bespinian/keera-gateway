package control

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bespinian/keera-gateway/internal/authn"
	"github.com/bespinian/keera-gateway/internal/httpx"
)

// The server has no store, so a lookup would panic: a malformed control key
// must be refused before one.
func TestAMalformedControlKeyIsRefusedWithoutALookup(t *testing.T) {
	var seen *authn.Principal
	h := newServer().authenticated(echo(&seen))
	for _, key := range []string{
		authn.ControlKeyPrefix,
		authn.ControlKeyPrefix + "short",
		authn.ControlKeyPrefix + strings.Repeat("!", 43),
	} {
		r := httptest.NewRequest(http.MethodGet, httpx.ControlPrefix+"/v1/orgs", nil)
		r.Header.Set("Authorization", "Bearer "+key)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusUnauthorized || seen != nil {
			t.Errorf("%q: status = %d, handler ran = %v", key, w.Code, seen != nil)
		}
	}
}

func TestAViewOnlyKeyCanOnlyRead(t *testing.T) {
	s := newServer()
	for role, writes := range map[authn.KeyRole]bool{
		authn.KeyViewer: false, authn.KeyMember: true, authn.KeyAdmin: true,
	} {
		p := authn.ControlKeyPrincipal("ckey_1", "sync", "org_1", role)
		for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodDelete} {
			var seen *authn.Principal
			w := httptest.NewRecorder()
			s.withPrincipal(w, httptest.NewRequest(method, "/", nil), p, echo(&seen))
			want := method == http.MethodGet || writes
			if (seen != nil) != want {
				t.Errorf("%s %s ran = %v, want %v (%d)", role, method, seen != nil, want, w.Code)
			}
		}
	}
}
