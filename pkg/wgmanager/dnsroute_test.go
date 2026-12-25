package wgmanager

import "testing"

func TestDNSServerIsAlwaysRouted(t *testing.T) {
	for allowed, want := range map[string]string{
		"0.0.0.0/0, ::/0": "0.0.0.0/0, ::/0",
		"10.8.0.0/24":     "10.8.0.0/24",
		"192.168.1.0/24":  "192.168.1.0/24, 10.8.0.1/32",
	} {
		if got := withDNSRoute(allowed, "10.8.0.1"); got != want {
			t.Errorf("%q: %q, want %q", allowed, got, want)
		}
	}
}
