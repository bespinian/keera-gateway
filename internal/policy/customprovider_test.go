package policy

import "testing"

// A custom provider's model costs the gateway fee, as any server of the
// organisation's does, so budgets agree with the bill.
func TestACustomProvidersModelIsSelfHosted(t *testing.T) {
	for provider, want := range map[string]bool{
		"": true, "custom-homelab": true, "hetzner": false, "custom-": false,
	} {
		if got := (Model{Provider: provider}).SelfHosted(); got != want {
			t.Errorf("SelfHosted with provider %q = %v, want %v", provider, got, want)
		}
	}
}
