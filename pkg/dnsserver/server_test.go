package dnsserver

import (
	"context"
	"net"
	"net/netip"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

// fakeUpstream answers every query (UDP and TCP) with NOERROR.
func fakeUpstream(t *testing.T) string {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", pc.LocalAddr().String())
	if err != nil {
		t.Skip("port not free for tcp")
	}
	t.Cleanup(func() { pc.Close(); ln.Close() })
	answer := func(b []byte) []byte { b[2] |= 0x80; return b }
	go func() {
		buf := make([]byte, 1500)
		for {
			n, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			_, _ = pc.WriteTo(answer(buf[:n]), from)
		}
	}()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			q, err := readTCP(c)
			if err == nil {
				_ = writeTCP(c, answer(q))
			}
			c.Close()
		}
	}()
	return pc.LocalAddr().String()
}

func query(t *testing.T, network, addr, name string) dnsmessage.Header {
	m := dnsmessage.Message{
		Header:    dnsmessage.Header{ID: 4242, RecursionDesired: true},
		Questions: []dnsmessage.Question{{Name: dnsmessage.MustNewName(name), Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET}},
	}
	b, _ := m.Pack()
	c, err := net.Dial(network, addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	var resp []byte
	if network == "tcp" {
		if err := writeTCP(c, b); err != nil {
			t.Fatal(err)
		}
		resp, err = readTCP(c)
	} else {
		_, _ = c.Write(b)
		buf := make([]byte, 1500)
		var n int
		n, err = c.Read(buf)
		resp = buf[:n]
	}
	if err != nil {
		t.Fatalf("%s %s: %v", network, name, err)
	}
	var p dnsmessage.Parser
	h, err := p.Start(resp)
	if err != nil || h.ID != 4242 || !h.Response {
		t.Fatalf("bad response %+v %v", h, err)
	}
	return h
}

func TestServerRulesAndForwarding(t *testing.T) {
	up := fakeUpstream(t)
	l, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.LocalAddr().String()
	l.Close()

	s := New(addr, netip.MustParsePrefix("10.8.0.0/24"))
	s.Apply(Config{LogQuery: true, Upstreams: []string{up}, Rules: []Rule{
		{Domain: "ads.test", Action: ActionBlock},
		{Domain: "ok.ads.test", Action: ActionAllow},
		{Domain: "dead.test", Action: ActionForward, Target: "127.0.0.1:1"},
	}})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	for i := 0; i < 100 && !s.Stats().Listening; i++ {
		time.Sleep(10 * time.Millisecond)
	}

	for _, network := range []string{"udp", "tcp"} {
		for name, want := range map[string]dnsmessage.RCode{
			"example.test.":   dnsmessage.RCodeSuccess,
			"ADS.test.":       dnsmessage.RCodeNameError,
			"x.ads.test.":     dnsmessage.RCodeNameError,
			"ok.ads.test.":    dnsmessage.RCodeSuccess,
			"a.ok.ads.test.":  dnsmessage.RCodeSuccess,
			"notads.test.":    dnsmessage.RCodeSuccess,
			"host.dead.test.": dnsmessage.RCodeServerFailure,
		} {
			if got := query(t, network, addr, name).RCode; got != want {
				t.Errorf("%s %s: rcode %v, want %v", network, name, got, want)
			}
		}
	}
	if st := s.Stats(); st.Total != 14 || st.Blocked != 4 || st.Failed != 2 || len(s.Queries()) != 14 {
		t.Errorf("stats %+v, log %d", st, len(s.Queries()))
	}

	// A socket that stops serving on its own is reopened.
	s.mu.RLock()
	old := s.udp
	s.mu.RUnlock()
	old.Close()
	for i := 0; i < 300; i++ {
		s.mu.RLock()
		reopened := s.udp != nil && s.udp != old && s.listening
		s.mu.RUnlock()
		if reopened {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := query(t, "udp", addr, "example.test.").RCode; got != dnsmessage.RCodeSuccess {
		t.Errorf("after restart: rcode %v", got)
	}

	s.Apply(Config{Upstreams: []string{up}})
	if len(s.Queries()) != 0 {
		t.Error("turning the log off should drop it")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not return")
	}
	if s.Stats().Listening {
		t.Error("still listening after Run returned")
	}
}

func TestOnlyVPNClientsAllowed(t *testing.T) {
	s := New("10.8.0.1:53", netip.MustParsePrefix("10.8.0.0/24"))
	for addr, want := range map[string]bool{"10.8.0.7:5000": true, "172.17.0.1:5000": false, "8.8.8.8:5000": false} {
		a, _ := net.ResolveUDPAddr("udp", addr)
		if _, ok := s.allowed(a); ok != want {
			t.Errorf("%s allowed=%v", addr, ok)
		}
	}
}

func TestParsing(t *testing.T) {
	d, skipped, _ := ParseList("# c\n0.0.0.0 ads.example.com\n||track.io^\n*.Foo.BAR.\n127.0.0.1 localhost\nbad domain\n1.2.3.4\nads.example.com\n")
	if len(d) != 3 || skipped != 3 {
		t.Errorf("domains %v skipped %d", d, skipped)
	}
	for _, bad := range []string{"", "a..b", "-a.com", "a b", "exa\nmple.com", "10.0.0.1"} {
		if _, err := NormalizeDomain(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if _, err := ParseUpstreams("1.1.1.1, [2606:4700::1111]:53"); err != nil {
		t.Error(err)
	}
	for _, bad := range []string{"", "dns.google", "0.0.0.0", "1.1.1.1:0"} {
		if _, err := ParseUpstreams(bad); err == nil {
			t.Errorf("upstream %q accepted", bad)
		}
	}
}

func TestDeadUpstreamIsSkippedAndTriedLast(t *testing.T) {
	s := New("127.0.0.1:0", netip.MustParsePrefix("10.8.0.0/24"))
	s.markDown("a")
	if got := s.order([]string{"a", "b"}); got[0] != "b" || got[1] != "a" {
		t.Errorf("order %v", got)
	}
	s.markUp("a")
	if got := s.order([]string{"a", "b"}); got[0] != "a" {
		t.Errorf("order %v", got)
	}
	if !s.acquire(s.udpUse, "c", 1) || s.acquire(s.udpUse, "c", 1) {
		t.Error("per-client limit not enforced")
	}
}

func TestAddressRule(t *testing.T) {
	h := dnsmessage.Header{ID: 7, RecursionDesired: true}
	for typ, want := range map[dnsmessage.Type]int{dnsmessage.TypeA: 2, dnsmessage.TypeAAAA: 1, dnsmessage.TypeMX: 0} {
		q := dnsmessage.Question{Name: dnsmessage.MustNewName("www.aaa.test."), Type: typ, Class: dnsmessage.ClassINET}
		var m dnsmessage.Message
		if err := m.Unpack(addressReply(h, q, "192.0.2.1, fd00::1, 192.0.2.2")); err != nil {
			t.Fatal(err)
		}
		if m.ID != 7 || m.RCode != dnsmessage.RCodeSuccess || len(m.Answers) != want {
			t.Errorf("%v: id %d rcode %v answers %d, want %d", typ, m.ID, m.RCode, len(m.Answers), want)
		}
	}
	if got, err := ParseAddresses(" 192.0.2.1 ,::ffff:192.0.2.2"); err != nil || got != "192.0.2.1, 192.0.2.2" {
		t.Errorf("parsed %q %v", got, err)
	}
	for _, bad := range []string{"", "aaa.com", "fe80::1%wg0"} {
		if _, err := ParseAddresses(bad); err == nil {
			t.Errorf("%q should be rejected", bad)
		}
	}
}
