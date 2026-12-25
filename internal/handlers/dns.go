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

// DNSHandler manages the built-in DNS server.
type DNSHandler struct {
	config   *config.Config
	server   *dnsserver.Server
	serverIP string
	mu       sync.Mutex // one change + reload at a time
}

func NewDNSHandler(cfg *config.Config, s *dnsserver.Server, serverIP string) *DNSHandler {
	return &DNSHandler{config: cfg, server: s, serverIP: serverIP}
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
	ups, err := h.parseUpstreams(dnsSetting("dns_upstreams", defaultUpstreams))
	if err != nil {
		log.Printf("dns: stored upstreams are invalid (%v); using defaults", err)
		ups, _ = dnsserver.ParseUpstreams(defaultUpstreams)
	}
	h.server.Apply(dnsserver.Config{
		Enabled:   dnsSetting("dns_enabled", "false") == "true",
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

func (h *DNSHandler) clientsUseServer() bool {
	for _, p := range strings.Split(h.config.WireGuard.DNS, ",") {
		if strings.TrimSpace(p) == h.serverIP {
			return true
		}
	}
	return false
}

// routed reports whether clients send traffic for the server IP into the tunnel.
func (h *DNSHandler) routed() bool {
	ip, err := netip.ParseAddr(h.serverIP)
	if err != nil {
		return false
	}
	for _, p := range strings.Split(h.config.WireGuard.AllowedIPs, ",") {
		if pre, err := netip.ParsePrefix(strings.TrimSpace(p)); err == nil && pre.Contains(ip) {
			return true
		}
		if a, err := netip.ParseAddr(strings.TrimSpace(p)); err == nil && a == ip {
			return true
		}
	}
	return false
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

// Get returns settings, counters and a page of rules (?q= filters by domain).
func (h *DNSHandler) Get(c *gin.Context) {
	q := strings.ToLower(strings.TrimSpace(c.Query("q")))
	page, matched, err := db.DB.DNSRulePage(q, dnsRulePage)
	if err != nil {
		h.internal(c, "load DNS rules", err)
		return
	}
	total, err := db.DB.DNSRuleCount()
	if err != nil {
		h.internal(c, "load DNS rules", err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"enabled":       dnsSetting("dns_enabled", "false") == "true",
		"log_queries":   dnsSetting("dns_log_queries", "false") == "true",
		"upstreams":     dnsSetting("dns_upstreams", defaultUpstreams),
		"server_ip":     h.serverIP,
		"client_dns":    h.config.WireGuard.DNS,
		"used_by_new":   h.clientsUseServer(),
		"routed":        h.routed(),
		"stats":         h.server.Stats(),
		"rules":         page,
		"rules_matched": matched,
		"rules_total":   total,
	})
}

// Update changes the on/off switches and the upstream servers.
func (h *DNSHandler) Update(c *gin.Context) {
	var req struct {
		Enabled    *bool   `json:"enabled"`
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
	if req.Enabled != nil {
		if !*req.Enabled && h.clientsUseServer() {
			dnsFail(c, http.StatusConflict, "Clients use this server for DNS. Change the client DNS in Settings first.")
			return
		}
		values["dns_enabled"] = strconv.FormatBool(*req.Enabled)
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

// UseForClients turns the server on and makes it the DNS of new client configs.
func (h *DNSHandler) UseForClients(c *gin.Context) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.routed() {
		dnsFail(c, http.StatusConflict, "AllowedIPs does not include "+h.serverIP+", so clients could not reach the DNS server.")
		return
	}
	for k, v := range map[string]string{"dns_enabled": "true", "dns": h.serverIP} {
		if err := db.DB.SetSetting(k, v); err != nil {
			h.internal(c, "save DNS settings", err)
			return
		}
	}
	h.config.WireGuard.DNS = h.serverIP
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
	switch req.Action {
	case dnsserver.ActionBlock, dnsserver.ActionAllow:
	case dnsserver.ActionForward:
		if rule.Upstream, err = dnsserver.ParseUpstream(req.Upstream); err == nil {
			err = h.notSelf(rule.Upstream)
		}
		if err != nil {
			dnsFail(c, http.StatusBadRequest, err.Error())
			return
		}
	default:
		dnsFail(c, http.StatusBadRequest, "Action must be block, allow or forward")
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
	if action != dnsserver.ActionBlock && action != dnsserver.ActionAllow && action != dnsserver.ActionForward {
		dnsFail(c, http.StatusBadRequest, "Action must be block, allow or forward")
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
