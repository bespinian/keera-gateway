package store

import "testing"

// The names are part of every stored ciphertext: changing one makes the
// credentials already stored under it unreadable.
func TestSealedNamesStayTheSame(t *testing.T) {
	for _, tc := range []struct{ got, want string }{
		{ModelSecretName("org_1", "a"), "model:org_1:a"},
		{MCPSecretName("org_1", "a"), "mcp:org_1:a"},
		{FilterSecretName("org_1", "a"), "filter:org_1:a"},
		{RefreshTokenName("github:42"), "refresh-token:github:42"},
		{SealedValue{Kind: SealedModel, OrgID: "org_1", Alias: "a"}.Name(), "model:org_1:a"},
		{SealedValue{Kind: SealedMCP, OrgID: "org_1", Alias: "a"}.Name(), "mcp:org_1:a"},
		{SealedValue{Kind: SealedFilter, OrgID: "org_1", Alias: "a"}.Name(), "filter:org_1:a"},
		{SealedValue{Kind: SealedRefreshToken, ExternalID: "github:42"}.Name(), "refresh-token:github:42"},
	} {
		if tc.got != tc.want {
			t.Errorf("got %q, want %q", tc.got, tc.want)
		}
	}
}
