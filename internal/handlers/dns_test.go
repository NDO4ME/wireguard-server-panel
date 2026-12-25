package handlers

import "testing"

func TestPreviousClientDNSBecomesUpstream(t *testing.T) {
	h := &DNSHandler{serverIP: "10.8.0.1"}
	for old, want := range map[string]string{
		"10.0.0.53, 1.1.1.1": "10.0.0.53, 1.1.1.1",
		"auto":               defaultUpstreams,
		"":                   defaultUpstreams,
		"10.8.0.1":           defaultUpstreams,
		"dns.example.com":    defaultUpstreams,
	} {
		if got := h.upstreamsFrom(old); got != want {
			t.Errorf("%q: %q, want %q", old, got, want)
		}
	}
}
