package handlers

import "testing"

func TestSettingsListValidation(t *testing.T) {
	if !validCIDRList("0.0.0.0/0, ::/0") || !validCIDRList("10.0.0.5") {
		t.Error("valid AllowedIPs rejected")
	}
	for _, bad := range []string{"", "0.0.0.0/0\nPostUp = id", "10.0.0.0/99"} {
		if validCIDRList(bad) {
			t.Errorf("allowed %q should be rejected", bad)
		}
	}
}
