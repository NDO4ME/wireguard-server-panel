package handlers

import (
	"net/http"
	"net/netip"
	"regexp"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/ndo4me/wireguard-server-panel/internal/auth"
	"github.com/ndo4me/wireguard-server-panel/internal/config"
	"github.com/ndo4me/wireguard-server-panel/internal/db"
	"github.com/ndo4me/wireguard-server-panel/internal/models"
	"github.com/ndo4me/wireguard-server-panel/pkg/wgmanager"
	"golang.org/x/crypto/bcrypt"
)

type SettingsHandler struct {
	config *config.Config
}

func NewSettingsHandler(cfg *config.Config) *SettingsHandler {
	return &SettingsHandler{config: cfg}
}

func (h *SettingsHandler) GetSettings(c *gin.Context) {
	settings, err := db.DB.GetAllSettings()
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{
			Error: "Failed to get settings",
		})
		return
	}

	// Default values
	dns := h.config.WireGuard.DNS
	if val, ok := settings["dns"]; ok {
		dns = val
	}

	allowedIPs := h.config.WireGuard.AllowedIPs
	if val, ok := settings["allowed_ips"]; ok && val != "" {
		allowedIPs = val
	}

	loggingEnabled := false
	if val, ok := settings["logging_enabled"]; ok && val == "true" {
		loggingEnabled = true
	}

	// Get API token from user
	apiToken := ""
	user, err := db.DB.GetUserByUsername(h.config.Admin.Username)
	if err == nil {
		apiToken = user.APIToken
	}

	c.JSON(http.StatusOK, models.SettingsResponse{
		DNS:             dns,
		AllowedIPs:      allowedIPs,
		LoggingEnabled:  loggingEnabled,
		APIToken:        apiToken,
		EndpointHost:    h.config.WireGuard.EndpointHost,
		DefaultEndpoint: h.config.WireGuard.ServerEndpoint,
		LoginTitle:      settings["login_title"],
		LoginHeading:    settings["login_heading"],
		LoginLogo:       settings["login_logo"],
		LoginAccent:     settings["login_accent"],
	})
}

func (h *SettingsHandler) UpdateSettings(c *gin.Context) {
	var req models.UpdateSettingsRequest
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1<<20)
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{
			Error: "Invalid request",
		})
		return
	}

	if req.EndpointHost != nil {
		if _, err := wgmanager.NormalizeEndpointHost(*req.EndpointHost); err != nil {
			c.JSON(http.StatusBadRequest, models.ErrorResponse{Error: err.Error()})
			return
		}
	}

	if req.DNS != nil && !validDNSList(*req.DNS) {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Error: "DNS must be a comma-separated list of IP addresses or hostnames"})
		return
	}
	if req.AllowedIPs != nil && !validCIDRList(*req.AllowedIPs) {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Error: "AllowedIPs must be a comma-separated list of IPs or CIDR ranges"})
		return
	}

	if req.DNS != nil && dnsNamesDisabledServer(*req.DNS, h.config.WireGuard.Subnet) {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Error: "Enable the DNS server (DNS page) before giving its address to clients"})
		return
	}
	// Login page appearance (validated as a whole before anything is stored)
	if err := saveLoginPage(&req); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Error: err.Error()})
		return
	}

	// Endpoint host shown in downloaded configs / QR codes (port stays fixed)
	if req.EndpointHost != nil {
		host, err := wgmanager.NormalizeEndpointHost(*req.EndpointHost)
		if err != nil {
			c.JSON(http.StatusBadRequest, models.ErrorResponse{Error: err.Error()})
			return
		}
		if err := db.DB.SetSetting("endpoint_host", host); err != nil {
			c.JSON(http.StatusInternalServerError, models.ErrorResponse{Error: "Failed to update endpoint"})
			return
		}
		h.config.WireGuard.EndpointHost = host
	}

	// Update DNS
	if req.DNS != nil {
		if err := db.DB.SetSetting("dns", *req.DNS); err != nil {
			c.JSON(http.StatusInternalServerError, models.ErrorResponse{
				Error: "Failed to update DNS",
			})
			return
		}
		// Update config in memory
		h.config.WireGuard.DNS = *req.DNS
	}

	// Update AllowedIPs
	if req.AllowedIPs != nil {
		if err := db.DB.SetSetting("allowed_ips", *req.AllowedIPs); err != nil {
			c.JSON(http.StatusInternalServerError, models.ErrorResponse{
				Error: "Failed to update AllowedIPs",
			})
			return
		}
		// Update config in memory
		h.config.WireGuard.AllowedIPs = *req.AllowedIPs
	}

	// Update logging enabled
	if req.LoggingEnabled != nil {
		value := "false"
		if *req.LoggingEnabled {
			value = "true"
		}
		if err := db.DB.SetSetting("logging_enabled", value); err != nil {
			c.JSON(http.StatusInternalServerError, models.ErrorResponse{
				Error: "Failed to update logging setting",
			})
			return
		}
	}

	// Update admin password
	if req.AdminPassword != nil && *req.AdminPassword != "" {
		hashedPassword, err := bcrypt.GenerateFromPassword([]byte(*req.AdminPassword), 12)
		if err != nil {
			c.JSON(http.StatusInternalServerError, models.ErrorResponse{
				Error: "Failed to hash password",
			})
			return
		}

		// Update password in database
		user, err := db.DB.GetUserByUsername(h.config.Admin.Username)
		if err != nil {
			c.JSON(http.StatusInternalServerError, models.ErrorResponse{
				Error: "Failed to find admin user",
			})
			return
		}

		if err := db.DB.UpdateUserPassword(user.ID, string(hashedPassword)); err != nil {
			c.JSON(http.StatusInternalServerError, models.ErrorResponse{
				Error: "Failed to update password",
			})
			return
		}

		// Generate new API token from new password
		newAPIToken, err := auth.GenerateAPIToken()
		if err == nil {
			err = db.DB.UpdateUserAPIToken(user.ID, newAPIToken)
		}
		if err != nil {
			c.JSON(http.StatusInternalServerError, models.ErrorResponse{
				Error: "Failed to update API token",
			})
			return
		}

		// Invalidate all existing refresh tokens (force re-login)
		db.DB.DeleteUserRefreshTokens(user.ID)
	}

	c.JSON(http.StatusOK, gin.H{"message": "Settings updated"})
}

func (h *SettingsHandler) GetPeerLogs(c *gin.Context) {
	ip := c.Param("ip")
	if ip == "" {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{
			Error: "IP address required",
		})
		return
	}

	// Get peer by IP
	peer, err := db.DB.GetPeerByIP(ip)
	if err != nil {
		c.JSON(http.StatusNotFound, models.ErrorResponse{
			Error: "Peer not found",
		})
		return
	}

	// Get logs (limit to 100)
	logs, err := db.DB.GetConnectionLogs(peer.ID, 100)
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{
			Error: "Failed to get logs",
		})
		return
	}

	if logs == nil {
		logs = []models.ConnectionLog{}
	}

	c.JSON(http.StatusOK, logs)
}

// validDNSList accepts an empty value (no DNS line) or comma-separated IPs/hostnames. Anything
// else, notably line breaks, could inject directives into generated client configs.
func validDNSList(v string) bool {
	if strings.TrimSpace(v) == "" {
		return true
	}
	for _, p := range strings.Split(v, ",") {
		p = strings.TrimSpace(p)
		if _, err := netip.ParseAddr(p); err != nil && !dnsHostRe.MatchString(p) {
			return false
		}
	}
	return true
}

// dnsHostRe covers the search-domain/hostname form WireGuard also accepts.
var dnsHostRe = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$`)

func validCIDRList(v string) bool {
	if strings.TrimSpace(v) == "" {
		return false
	}
	for _, p := range strings.Split(v, ",") {
		p = strings.TrimSpace(p)
		if _, err := netip.ParsePrefix(p); err != nil {
			if _, err2 := netip.ParseAddr(p); err2 != nil {
				return false
			}
		}
	}
	return true
}

// dnsNamesDisabledServer reports whether v hands clients the panel's own DNS
// address while that server is switched off.
func dnsNamesDisabledServer(v, subnet string) bool {
	p, err := netip.ParsePrefix(subnet)
	if err != nil {
		return false
	}
	own := p.Masked().Addr().Next()
	for _, part := range strings.Split(v, ",") {
		if a, err := netip.ParseAddr(strings.TrimSpace(part)); err == nil && a == own {
			on, err := db.DB.GetSetting("dns_enabled")
			return err == nil && on != "true"
		}
	}
	return false
}
