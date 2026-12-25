// Package dnsserver is a small forwarding DNS resolver for VPN clients: it
// blocks or allows domains, answers chosen domains with fixed addresses, sends chosen domains to a specific upstream and
// forwards everything else.
package dnsserver

import (
	"bufio"
	"errors"
	"net"
	"net/netip"
	"strings"
)

const (
	ActionBlock   = "block"
	ActionAllow   = "allow"
	ActionForward = "forward"
	ActionAddress = "address" // answer with fixed A/AAAA records

	// MaxRules bounds memory use.
	MaxRules = 50000
)

// Rule applies to a domain and all of its subdomains. The most specific rule wins.
type Rule struct {
	ID     int64  `json:"id"`
	Domain string `json:"domain"`
	Action string `json:"action"`
	Target string `json:"target,omitempty"` // forward: "ip:port", address: "ip, ip"
}

var errDomain = errors.New("invalid domain name (use example.com; international names in punycode form)")

// NormalizeDomain lowercases a domain and strips a leading "*." and trailing dot.
func NormalizeDomain(s string) (string, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.TrimSuffix(strings.TrimPrefix(s, "*."), ".")
	if s == "" || len(s) > 253 {
		return "", errDomain
	}
	for _, label := range strings.Split(s, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", errDomain
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
				return "", errDomain
			}
		}
	}
	if _, err := netip.ParseAddr(s); err == nil {
		return "", errDomain
	}
	return s, nil
}

// ParseAddresses parses the comma separated IPs of an address rule (1 to 8).
func ParseAddresses(s string) (string, error) {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p == "" {
			continue
		}
		a, err := netip.ParseAddr(p)
		if err != nil || a.Zone() != "" {
			return "", errors.New("enter IP addresses (192.168.1.10 or fd00::10)")
		}
		out = append(out, a.Unmap().String())
	}
	if len(out) == 0 || len(out) > 8 {
		return "", errors.New("enter between one and eight IP addresses")
	}
	return strings.Join(out, ", "), nil
}

// ParseUpstream accepts "IP" or "IP:port" and returns "ip:port".
func ParseUpstream(s string) (string, error) {
	s = strings.TrimSpace(s)
	if a, err := netip.ParseAddr(s); err == nil {
		s = net.JoinHostPort(a.String(), "53")
	}
	ap, err := netip.ParseAddrPort(s)
	if err != nil || ap.Port() == 0 || ap.Addr().IsUnspecified() || ap.Addr().IsMulticast() || ap.Addr().Zone() != "" {
		return "", errors.New("upstream must be an IP address, optionally with a port (1.1.1.1 or 10.0.0.2:5353)")
	}
	return ap.String(), nil
}

// ParseUpstreams parses a comma separated upstream list (1 to 4 entries).
func ParseUpstreams(s string) ([]string, error) {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if strings.TrimSpace(p) == "" {
			continue
		}
		u, err := ParseUpstream(p)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	if len(out) == 0 || len(out) > 4 {
		return nil, errors.New("enter between one and four upstream servers")
	}
	return out, nil
}

// ParseList reads domains from plain, hosts-file or adblock ("||domain^")
// lines. Lines it cannot use are counted in skipped.
func ParseList(text string) (domains []string, skipped int, err error) {
	seen := map[string]bool{}
	sc := bufio.NewScanner(strings.NewReader(text))
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || line[0] == '#' || line[0] == '!' {
			continue
		}
		if i := strings.IndexByte(line, '#'); i >= 0 {
			line = line[:i]
		}
		f := strings.Fields(line)
		if len(f) > 1 {
			if _, err := netip.ParseAddr(f[0]); err == nil {
				f = f[1:] // hosts format
			} else {
				skipped++
				continue
			}
		}
		if len(f) == 0 {
			continue
		}
		for _, name := range f {
			if strings.HasPrefix(name, "||") && strings.HasSuffix(name, "^") {
				name = name[2 : len(name)-1]
			}
			d, err := NormalizeDomain(name)
			if err != nil || !strings.Contains(d, ".") || d == "localhost.localdomain" {
				skipped++
				continue
			}
			if !seen[d] {
				seen[d] = true
				domains = append(domains, d)
			}
		}
	}
	if err := sc.Err(); err != nil {
		return nil, 0, errors.New("the list has a line that is too long")
	}
	return domains, skipped, nil
}

// match returns the most specific rule covering name (no trailing dot).
func match(rules map[string]Rule, name string) (Rule, bool) {
	for name != "" {
		if r, ok := rules[name]; ok {
			return r, true
		}
		i := strings.IndexByte(name, '.')
		if i < 0 {
			break
		}
		name = name[i+1:]
	}
	return Rule{}, false
}
