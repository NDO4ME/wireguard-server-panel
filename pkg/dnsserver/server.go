package dnsserver

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"io"
	"log"
	"net"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

const (
	maxInflight    = 256
	maxTCPConns    = 64
	maxPerClient   = 48 // concurrent UDP queries of one client
	maxTCPPerHost  = 8
	queryBudget    = 4 * time.Second  // for all upstreams of one query
	downFor        = 30 * time.Second // a failed upstream is tried last
	maxLog         = 200
	maxPacket      = 65535
	upstreamWait   = 2 * time.Second
	tcpIdle        = 10 * time.Second
	listenInterval = 5 * time.Second
)

// Config is the runtime configuration; it can be replaced at any time.
type Config struct {
	Enabled   bool
	Upstreams []string // "ip:port"
	Rules     []Rule
	LogQuery  bool
}

// Query is one entry of the in-memory query log (never written to disk).
type Query struct {
	Time   time.Time `json:"time"`
	Client string    `json:"client"`
	Name   string    `json:"name"`
	Type   string    `json:"type"`
	Result string    `json:"result"` // forwarded, blocked, failed
}

// Stats are counters since the panel started.
type Stats struct {
	Listening bool   `json:"listening"`
	Address   string `json:"address"`
	Error     string `json:"error,omitempty"`
	Total     uint64 `json:"total"`
	Blocked   uint64 `json:"blocked"`
	Failed    uint64 `json:"failed"`
}

// Server answers DNS for the VPN subnet only.
type Server struct {
	addr   string // listen address "ip:53"
	subnet netip.Prefix

	mu        sync.RWMutex
	enabled   bool
	logQuery  bool
	upstreams []string
	rules     map[string]Rule
	listening bool
	lastErr   string

	logMu sync.Mutex
	log   []Query

	total, blocked, failed atomic.Uint64

	kick     chan struct{}
	inflight chan struct{}
	tcpSlots chan struct{}

	useMu    sync.Mutex
	udpUse   map[string]int
	tcpUse   map[string]int
	downTill map[string]time.Time
}

// New creates a server listening on listen ("10.8.0.1:53") for clients in subnet.
func New(listen string, subnet netip.Prefix) *Server {
	return &Server{
		addr:     listen,
		subnet:   subnet,
		rules:    map[string]Rule{},
		kick:     make(chan struct{}, 1),
		inflight: make(chan struct{}, maxInflight),
		tcpSlots: make(chan struct{}, maxTCPConns),
		udpUse:   map[string]int{},
		tcpUse:   map[string]int{},
		downTill: map[string]time.Time{},
	}
}

// Apply replaces the configuration.
func (s *Server) Apply(c Config) {
	rules := make(map[string]Rule, len(c.Rules))
	for _, r := range c.Rules {
		rules[r.Domain] = r
	}
	s.mu.Lock()
	s.enabled, s.logQuery, s.upstreams, s.rules = c.Enabled, c.LogQuery, c.Upstreams, rules
	s.mu.Unlock()
	if !c.LogQuery {
		s.logMu.Lock()
		s.log = nil
		s.logMu.Unlock()
	}
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// Stats returns the current state and counters.
func (s *Server) Stats() Stats {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return Stats{Listening: s.listening, Address: s.addr, Error: s.lastErr,
		Total: s.total.Load(), Blocked: s.blocked.Load(), Failed: s.failed.Load()}
}

// Queries returns the recent queries, newest first.
func (s *Server) Queries() []Query {
	s.logMu.Lock()
	defer s.logMu.Unlock()
	out := make([]Query, len(s.log))
	for i, q := range s.log {
		out[len(s.log)-1-i] = q
	}
	return out
}

func (s *Server) setState(listening bool, err string) {
	s.mu.Lock()
	s.listening, s.lastErr = listening, err
	s.mu.Unlock()
}

// Run opens and closes the listeners as the server is enabled or disabled, and
// keeps retrying while the VPN interface is not up yet. It returns when ctx ends.
func (s *Server) Run(ctx context.Context) {
	var stop func()
	defer func() {
		if stop != nil {
			stop()
		}
		s.setState(false, "")
	}()
	tick := time.NewTicker(listenInterval)
	defer tick.Stop()
	for {
		s.mu.RLock()
		enabled := s.enabled
		s.mu.RUnlock()
		switch {
		case enabled && stop == nil:
			f, err := s.listen()
			if err != nil {
				s.mu.RLock()
				changed := s.lastErr != err.Error()
				s.mu.RUnlock()
				if changed {
					log.Printf("dns: cannot listen on %s: %v (retrying)", s.addr, err)
				}
				s.setState(false, err.Error())
			} else {
				stop = f
				s.setState(true, "")
				log.Printf("dns: listening on %s", s.addr)
			}
		case !enabled:
			if stop != nil {
				stop()
				stop = nil
				log.Println("dns: stopped")
			}
			s.setState(false, "")
		}
		select {
		case <-ctx.Done():
			return
		case <-s.kick:
		case <-tick.C:
		}
	}
}

func (s *Server) listen() (stop func(), err error) {
	pc, err := net.ListenPacket("udp", s.addr)
	if err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", s.addr)
	if err != nil {
		pc.Close()
		return nil, err
	}
	var wg sync.WaitGroup
	ctx, cancel := context.WithCancel(context.Background())
	wg.Add(2)
	go func() { defer wg.Done(); s.serveUDP(ctx, pc) }()
	go func() { defer wg.Done(); s.serveTCP(ctx, ln, &wg) }()
	return func() {
		cancel()
		pc.Close()
		ln.Close()
		wg.Wait()
	}, nil
}

// allowed keeps this from becoming an open resolver.
func (s *Server) allowed(a net.Addr) (string, bool) {
	ap, err := netip.ParseAddrPort(a.String())
	if err != nil {
		return "", false
	}
	ip := ap.Addr().Unmap()
	return ip.String(), s.subnet.Contains(ip) || ip.IsLoopback()
}

// acquire counts one unit of client in use, refusing above max.
func (s *Server) acquire(use map[string]int, client string, max int) bool {
	s.useMu.Lock()
	defer s.useMu.Unlock()
	if use[client] >= max {
		return false
	}
	use[client]++
	return true
}

func (s *Server) release(use map[string]int, client string) {
	s.useMu.Lock()
	defer s.useMu.Unlock()
	if use[client]--; use[client] <= 0 {
		delete(use, client)
	}
}

// guard keeps a bug triggered by one query from taking the whole panel down.
func guard() {
	if r := recover(); r != nil {
		log.Printf("dns: recovered from panic: %v", r)
	}
}

func (s *Server) serveUDP(ctx context.Context, pc net.PacketConn) {
	buf := make([]byte, maxPacket)
	for {
		n, from, err := pc.ReadFrom(buf)
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			time.Sleep(50 * time.Millisecond)
			continue
		}
		client, ok := s.allowed(from)
		if !ok {
			continue
		}
		if !s.acquire(s.udpUse, client, maxPerClient) {
			continue // one client cannot take every slot
		}
		select {
		case s.inflight <- struct{}{}:
		default:
			s.release(s.udpUse, client)
			continue // overloaded: the client retries
		}
		q := append([]byte(nil), buf[:n]...)
		go func() {
			defer func() { <-s.inflight; s.release(s.udpUse, client) }()
			defer guard()
			if resp := s.handle(ctx, q, client, "udp"); resp != nil {
				_, _ = pc.WriteTo(resp, from)
			}
		}()
	}
}

func (s *Server) serveTCP(ctx context.Context, ln net.Listener, wg *sync.WaitGroup) {
	for {
		c, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			time.Sleep(50 * time.Millisecond)
			continue
		}
		client, ok := s.allowed(c.RemoteAddr())
		if !ok {
			c.Close()
			continue
		}
		if !s.acquire(s.tcpUse, client, maxTCPPerHost) {
			c.Close()
			continue
		}
		select {
		case s.tcpSlots <- struct{}{}:
		default:
			s.release(s.tcpUse, client)
			c.Close()
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-s.tcpSlots; s.release(s.tcpUse, client) }()
			defer guard()
			defer c.Close()
			defer context.AfterFunc(ctx, func() { c.Close() })() // unblock reads on shutdown
			for {
				_ = c.SetDeadline(time.Now().Add(tcpIdle))
				q, err := readTCP(c)
				if err != nil {
					return
				}
				resp := s.handle(ctx, q, client, "tcp")
				if resp == nil || writeTCP(c, resp) != nil {
					return
				}
			}
		}()
	}
}

func readTCP(r io.Reader) ([]byte, error) {
	var l [2]byte
	if _, err := io.ReadFull(r, l[:]); err != nil {
		return nil, err
	}
	b := make([]byte, binary.BigEndian.Uint16(l[:]))
	_, err := io.ReadFull(r, b)
	return b, err
}

func writeTCP(w io.Writer, m []byte) error {
	if len(m) > maxPacket {
		return errors.New("message too large")
	}
	b := make([]byte, 2+len(m))
	binary.BigEndian.PutUint16(b, uint16(len(m)))
	copy(b[2:], m)
	_, err := w.Write(b)
	return err
}

// handle answers one query; nil means "send nothing".
func (s *Server) handle(ctx context.Context, msg []byte, client, network string) []byte {
	var p dnsmessage.Parser
	h, err := p.Start(msg)
	if err != nil || h.Response {
		return nil
	}
	if h.OpCode != 0 {
		return reply(h, nil, dnsmessage.RCodeNotImplemented)
	}
	qs, err := p.AllQuestions()
	if err != nil || len(qs) != 1 {
		return reply(h, nil, dnsmessage.RCodeFormatError)
	}
	q := qs[0]
	if q.Type == dnsmessage.TypeAXFR || q.Type == 251 /* IXFR */ {
		return reply(h, &q, dnsmessage.RCodeRefused)
	}
	name := strings.ToLower(strings.TrimSuffix(q.Name.String(), "."))

	s.mu.RLock()
	upstreams := s.upstreams
	rule, found := match(s.rules, name)
	s.mu.RUnlock()

	s.total.Add(1)
	if found && rule.Action == ActionBlock {
		s.blocked.Add(1)
		s.record(client, name, q.Type, "blocked")
		return reply(h, &q, dnsmessage.RCodeNameError)
	}
	if found && rule.Action == ActionForward {
		upstreams = []string{rule.Upstream}
	}
	qctx, cancel := context.WithTimeout(ctx, queryBudget)
	defer cancel()
	var refusal []byte // an upstream's SERVFAIL/REFUSED, if nothing better turns up
	for _, up := range s.order(upstreams) {
		if qctx.Err() != nil {
			break
		}
		resp, err := exchange(qctx, network, up, msg, q)
		if err != nil {
			s.markDown(up)
			continue
		}
		s.markUp(up)
		binary.BigEndian.PutUint16(resp, h.ID)
		if code := dnsmessage.RCode(resp[3] & 0x0f); code == dnsmessage.RCodeServerFailure || code == dnsmessage.RCodeRefused {
			refusal = resp
			continue
		}
		s.record(client, name, q.Type, "forwarded")
		return resp
	}
	s.failed.Add(1)
	s.record(client, name, q.Type, "failed")
	if refusal != nil {
		return refusal
	}
	return reply(h, &q, dnsmessage.RCodeServerFailure)
}

// order puts recently failed upstreams last, so a dead one does not delay every query.
func (s *Server) order(ups []string) []string {
	s.useMu.Lock()
	defer s.useMu.Unlock()
	now := time.Now()
	var ok, down []string
	for _, u := range ups {
		if now.Before(s.downTill[u]) {
			down = append(down, u)
		} else {
			ok = append(ok, u)
		}
	}
	return append(ok, down...)
}

func (s *Server) markDown(u string) {
	s.useMu.Lock()
	s.downTill[u] = time.Now().Add(downFor)
	s.useMu.Unlock()
}

func (s *Server) markUp(u string) {
	s.useMu.Lock()
	delete(s.downTill, u)
	s.useMu.Unlock()
}

func reply(h dnsmessage.Header, q *dnsmessage.Question, code dnsmessage.RCode) []byte {
	m := dnsmessage.Message{Header: dnsmessage.Header{
		ID: h.ID, Response: true, OpCode: h.OpCode, RCode: code,
		RecursionDesired: h.RecursionDesired, RecursionAvailable: true,
	}}
	if q != nil {
		m.Questions = []dnsmessage.Question{*q}
	}
	b, err := m.Pack()
	if err != nil {
		return nil
	}
	return b
}

var bufPool = sync.Pool{New: func() any { b := make([]byte, maxPacket); return &b }}

// exchange forwards msg with a fresh random ID and only accepts a reply that
// carries that ID and the same question.
func exchange(ctx context.Context, network, upstream string, msg []byte, q dnsmessage.Question) ([]byte, error) {
	out := append([]byte(nil), msg...)
	var id [2]byte
	if _, err := rand.Read(id[:]); err != nil {
		return nil, err
	}
	copy(out, id[:])

	ctx, cancel := context.WithTimeout(ctx, upstreamWait)
	defer cancel()
	var d net.Dialer
	c, err := d.DialContext(ctx, network, upstream)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	defer context.AfterFunc(ctx, func() { c.Close() })() // timeout or shutdown

	if network == "tcp" {
		if err := writeTCP(c, out); err != nil {
			return nil, err
		}
		resp, err := readTCP(c)
		if err != nil || !answers(resp, id, q) {
			return nil, errors.New("bad upstream reply")
		}
		return resp, nil
	}
	if _, err := c.Write(out); err != nil {
		return nil, err
	}
	bp := bufPool.Get().(*[]byte)
	defer bufPool.Put(bp)
	for {
		n, err := c.Read(*bp)
		if err != nil {
			return nil, err
		}
		if answers((*bp)[:n], id, q) {
			return append([]byte(nil), (*bp)[:n]...), nil
		}
	}
}

func answers(resp []byte, id [2]byte, q dnsmessage.Question) bool {
	if len(resp) < 12 || resp[0] != id[0] || resp[1] != id[1] {
		return false
	}
	var p dnsmessage.Parser
	h, err := p.Start(resp)
	if err != nil || !h.Response {
		return false
	}
	rq, err := p.Question()
	return err == nil && rq.Type == q.Type && rq.Class == q.Class &&
		strings.EqualFold(rq.Name.String(), q.Name.String())
}

func (s *Server) record(client, name string, t dnsmessage.Type, result string) {
	s.mu.RLock()
	on := s.logQuery
	s.mu.RUnlock()
	if !on {
		return
	}
	s.logMu.Lock()
	defer s.logMu.Unlock()
	if len(s.log) >= maxLog {
		s.log = append(s.log[:0], s.log[len(s.log)-maxLog+1:]...)
	}
	s.log = append(s.log, Query{Time: time.Now().UTC(), Client: client, Name: name,
		Type: strings.TrimPrefix(t.String(), "Type"), Result: result})
}
