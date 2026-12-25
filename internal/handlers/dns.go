package handlers

import (
	"log"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"

	"github.com/gin-gonic/gin"
	"github.com/ndo4me/wireguard-server-panel/internal/config"
	"github.com/ndo4me/wireguard-server-panel/internal/db"
	"github.com/ndo4me/wireguard-server-panel/internal/models"
	"github.com/ndo4me/wireguard-server-panel/pkg/dnsserver"
)

const (
	defaultUpstreams = "1.1.1.1, 9.9.9.9"
	dnsRulePage      = 200
)

const badAction = "Action must be block, allow, forward or address"

func validAction(a string) bool {
	switch a {
	case dnsserver.ActionBlock, dnsserver.ActionAllow, dnsserver.ActionForward, dnsserver.ActionAddress:
		return true
	}
	return false
}

// DNSHandler manages the built-in DNS server.
type DNSHandler struct {
	config   *config.Config
	server   *dnsserver.Server
	serverIP string
	fallback string     // upstreams used until some are saved
	mu       sync.Mutex // one change + reload at a time
}

// NewDNSHandler creates the handler. previousDNS is the client DNS configured
// before the panel served DNS itself; it stays in use as the upstream list.
func NewDNSHandler(cfg *config.Config, s *dnsserver.Server, serverIP, previousDNS string) *DNSHandler {
	h := &DNSHandler{config: cfg, server: s, serverIP: serverIP}
	h.fallback = h.upstreamsFrom(previousDNS)
	return h
}

// upstreamsFrom keeps the usable addresses of an old client DNS list.
func (h *DNSHandler) upstreamsFrom(dns string) string {
	var out []string
	for _, p := range strings.Split(dns, ",") {
		p = strings.TrimSpace(p)
		if u, err := dnsserver.ParseUpstream(p); err == nil && h.notSelf(u) == nil && len(out) < 4 {
			out = append(out, p)
		} else if p != "" && p != "auto" && p != h.serverIP {
			log.Printf("dns: previous client DNS entry %q cannot be an upstream; dropped", p)
		}
	}
	if len(out) == 0 {
		return defaultUpstreams
	}
	return strings.Join(out, ", ")
}

func dnsSetting(key, fallback string) string {
	if v, err := db.DB.GetSetting(key); err == nil && v != "" {
		return v
	}
	return fallback
}

// Reload pushes the stored settings and rules to the running server.
func (h *DNSHandler) Reload() error {
	rules, err := db.DB.DNSRules()
	if err != nil {
		return err
	}
	ups, err := h.parseUpstreams(dnsSetting("dns_upstreams", h.fallback))
	if err != nil {
		log.Printf("dns: stored upstreams are invalid (%v); using defaults", err)
		ups, _ = dnsserver.ParseUpstreams(defaultUpstreams)
	}
	h.server.Apply(dnsserver.Config{
		LogQuery:  dnsSetting("dns_log_queries", "false") == "true",
		Upstreams: ups,
		Rules:     rules,
	})
	return nil
}

// parseUpstreams also rejects the server's own address, which would loop.
func (h *DNSHandler) parseUpstreams(s string) ([]string, error) {
	ups, err := dnsserver.ParseUpstreams(s)
	if err != nil {
		return nil, err
	}
	for _, u := range ups {
		if err := h.notSelf(u); err != nil {
			return nil, err
		}
	}
	return ups, nil
}

type selfError struct{}

func (selfError) Error() string { return "the DNS server cannot forward to itself" }

func (h *DNSHandler) notSelf(upstream string) error {
	if host, port, err := net.SplitHostPort(upstream); err == nil && port == "53" {
		if a, err := netip.ParseAddr(host); err == nil && a.Unmap().String() == h.serverIP {
			return selfError{}
		}
	}
	return nil
}

func dnsFail(c *gin.Context, status int, msg string) {
	c.JSON(status, models.ErrorResponse{Error: msg})
}

func (h *DNSHandler) internal(c *gin.Context, what string, err error) {
	log.Printf("dns: %s: %v", what, err)
	dnsFail(c, http.StatusInternalServerError, "Failed to "+what)
}

// changed reloads the server after a successful write.
func (h *DNSHandler) changed(c *gin.Context, extra gin.H) {
	if err := h.Reload(); err != nil {
		h.internal(c, "apply DNS settings", err)
		return
	}
	if extra == nil {
		extra = gin.H{}
	}
	extra["message"] = "Saved"
	c.JSON(http.StatusOK, extra)
}

// Get returns settings, counters and a page of rules (?q= filters by domain,
// ?action= by rule type).
func (h *DNSHandler) Get(c *gin.Context) {
	q := strings.ToLower(strings.TrimSpace(c.Query("q")))
	action := c.Query("action")
	if action != "" && !validAction(action) {
		dnsFail(c, http.StatusBadRequest, badAction)
		return
	}
	page, matched, err := db.DB.DNSRulePage(q, action, dnsRulePage)
	if err != nil {
		h.internal(c, "load DNS rules", err)
		return
	}
	counts, err := db.DB.DNSRuleCounts()
	if err != nil {
		h.internal(c, "load DNS rules", err)
		return
	}
	total := 0
	for _, n := range counts {
		total += n
	}
	c.JSON(http.StatusOK, gin.H{
		"log_queries":   dnsSetting("dns_log_queries", "false") == "true",
		"upstreams":     dnsSetting("dns_upstreams", h.fallback),
		"server_ip":     h.serverIP,
		"stats":         h.server.Stats(),
		"rules":         page,
		"rules_matched": matched,
		"rules_total":   total,
		"counts":        counts,
	})
}

// Update changes the query log switch and the upstream servers.
func (h *DNSHandler) Update(c *gin.Context) {
	var req struct {
		LogQueries *bool   `json:"log_queries"`
		Upstreams  *string `json:"upstreams"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4<<10)
	if err := c.ShouldBindJSON(&req); err != nil {
		dnsFail(c, http.StatusBadRequest, "Invalid request")
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	values := map[string]string{}
	if req.Upstreams != nil {
		if _, err := h.parseUpstreams(*req.Upstreams); err != nil {
			dnsFail(c, http.StatusBadRequest, err.Error())
			return
		}
		values["dns_upstreams"] = strings.TrimSpace(*req.Upstreams)
	}
	if req.LogQueries != nil {
		values["dns_log_queries"] = strconv.FormatBool(*req.LogQueries)
	}
	for k, v := range values {
		if err := db.DB.SetSetting(k, v); err != nil {
			h.internal(c, "save DNS settings", err)
			return
		}
	}
	h.changed(c, nil)
}

// Queries returns the in-memory query log.
func (h *DNSHandler) Queries(c *gin.Context) {
	c.JSON(http.StatusOK, h.server.Queries())
}

// SaveRule adds or replaces the rule for one domain.
func (h *DNSHandler) SaveRule(c *gin.Context) {
	var req dnsserver.Rule
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4<<10)
	if err := c.ShouldBindJSON(&req); err != nil {
		dnsFail(c, http.StatusBadRequest, "Invalid request")
		return
	}
	domain, err := dnsserver.NormalizeDomain(req.Domain)
	if err != nil {
		dnsFail(c, http.StatusBadRequest, err.Error())
		return
	}
	rule := dnsserver.Rule{Domain: domain, Action: req.Action}
	if !validAction(req.Action) {
		dnsFail(c, http.StatusBadRequest, badAction)
		return
	}
	switch req.Action {
	case dnsserver.ActionForward:
		if rule.Target, err = dnsserver.ParseUpstream(req.Target); err == nil {
			err = h.notSelf(rule.Target)
		}
	case dnsserver.ActionAddress:
		rule.Target, err = dnsserver.ParseAddresses(req.Target)
	}
	if err != nil {
		dnsFail(c, http.StatusBadRequest, err.Error())
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	n, err := db.DB.DNSRuleCount()
	if err != nil {
		h.internal(c, "save the rule", err)
		return
	}
	exists, err := db.DB.DNSRuleExists(domain)
	if err != nil {
		h.internal(c, "save the rule", err)
		return
	}
	if !exists && n >= dnsserver.MaxRules {
		dnsFail(c, http.StatusBadRequest, "Rule limit reached")
		return
	}
	if err := db.DB.SaveDNSRule(rule); err != nil {
		h.internal(c, "save the rule", err)
		return
	}
	h.changed(c, nil)
}

// ImportRules adds a pasted block or allow list.
func (h *DNSHandler) ImportRules(c *gin.Context) {
	var req struct {
		Action string `json:"action"`
		Text   string `json:"text"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 2<<20)
	if err := c.ShouldBindJSON(&req); err != nil {
		dnsFail(c, http.StatusBadRequest, "Invalid request (lists are limited to 2 MB)")
		return
	}
	if req.Action != dnsserver.ActionBlock && req.Action != dnsserver.ActionAllow {
		dnsFail(c, http.StatusBadRequest, "Action must be block or allow")
		return
	}
	domains, skipped, err := dnsserver.ParseList(req.Text)
	if err != nil {
		dnsFail(c, http.StatusBadRequest, err.Error())
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	n, err := db.DB.DNSRuleCount()
	if err != nil {
		h.internal(c, "import the list", err)
		return
	}
	added, dropped, err := db.DB.ImportDNSRules(domains, req.Action, dnsserver.MaxRules-n)
	if err != nil {
		h.internal(c, "import the list", err)
		return
	}
	h.changed(c, gin.H{"added": added, "skipped": skipped, "existing": len(domains) - added - dropped, "over_limit": dropped})
}

// DeleteRule removes one rule.
func (h *DNSHandler) DeleteRule(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		dnsFail(c, http.StatusBadRequest, "Invalid rule id")
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := db.DB.DeleteDNSRule(id); err != nil {
		h.internal(c, "delete the rule", err)
		return
	}
	h.changed(c, nil)
}

// DeleteRules removes all rules of one action (?action=block).
func (h *DNSHandler) DeleteRules(c *gin.Context) {
	action := c.Query("action")
	if !validAction(action) {
		dnsFail(c, http.StatusBadRequest, badAction)
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := db.DB.DeleteDNSRulesByAction(action); err != nil {
		h.internal(c, "delete rules", err)
		return
	}
	h.changed(c, nil)
}
