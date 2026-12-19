package handler

import (
	"net"
	"os"
	"strings"
	"sync"

	"github.com/gin-gonic/gin"
)

type trustedProxyRules struct {
	raw      string
	disabled bool
	nets     []*net.IPNet
	ips      []net.IP
}

var (
	trustedProxyCacheMu sync.RWMutex
	trustedProxyCache   trustedProxyRules
	trustedProxyInit    bool
)

func parseTrustedProxyRules(raw string) trustedProxyRules {
	rules := trustedProxyRules{raw: raw}
	if strings.EqualFold(raw, "none") || strings.EqualFold(raw, "off") {
		rules.disabled = true
		return rules
	}
	var cidrs []string
	if raw == "" {
		cidrs = []string{"127.0.0.1/32", "::1/128", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16"}
	} else {
		for _, part := range strings.Split(raw, ",") {
			if value := strings.TrimSpace(part); value != "" {
				cidrs = append(cidrs, value)
			}
		}
	}
	for _, entry := range cidrs {
		if _, network, err := net.ParseCIDR(entry); err == nil {
			rules.nets = append(rules.nets, network)
			continue
		}
		if single := net.ParseIP(entry); single != nil {
			rules.ips = append(rules.ips, single)
		}
	}
	return rules
}

func currentTrustedProxyRules() trustedProxyRules {
	raw := strings.TrimSpace(os.Getenv("CANVAS_TRUSTED_PROXIES"))
	trustedProxyCacheMu.RLock()
	if trustedProxyInit && trustedProxyCache.raw == raw {
		cached := trustedProxyCache
		trustedProxyCacheMu.RUnlock()
		return cached
	}
	trustedProxyCacheMu.RUnlock()

	parsed := parseTrustedProxyRules(raw)
	trustedProxyCacheMu.Lock()
	trustedProxyCache = parsed
	trustedProxyInit = true
	trustedProxyCacheMu.Unlock()
	return parsed
}

// IsTrustedForwardedPeer reports whether the direct TCP peer matches CANVAS_TRUSTED_PROXIES.
func IsTrustedForwardedPeer(c *gin.Context) bool {
	if c == nil || c.Request == nil {
		return false
	}
	remoteHost := strings.TrimSpace(c.Request.RemoteAddr)
	if host, _, err := net.SplitHostPort(remoteHost); err == nil {
		remoteHost = host
	}
	ip := net.ParseIP(strings.TrimSpace(remoteHost))
	if ip == nil {
		return false
	}
	rules := currentTrustedProxyRules()
	if rules.disabled {
		return false
	}
	for _, network := range rules.nets {
		if network.Contains(ip) {
			return true
		}
	}
	for _, single := range rules.ips {
		if single.Equal(ip) {
			return true
		}
	}
	return false
}

// ForwardedProto returns the rightmost normalized X-Forwarded-Proto ("http" or "https")
// only when the request comes from a trusted proxy peer.
func ForwardedProto(c *gin.Context) string {
	if !IsTrustedForwardedPeer(c) {
		return ""
	}
	values := c.Request.Header.Values("X-Forwarded-Proto")
	if len(values) == 0 {
		return ""
	}
	raw := values[len(values)-1]
	parts := strings.Split(raw, ",")
	last := strings.ToLower(strings.TrimSpace(parts[len(parts)-1]))
	if last == "http" || last == "https" {
		return last
	}
	return ""
}

// ForwardedHost returns the rightmost non-empty X-Forwarded-Host token
// only when the request comes from a trusted proxy peer.
func ForwardedHost(c *gin.Context) string {
	if !IsTrustedForwardedPeer(c) {
		return ""
	}
	values := c.Request.Header.Values("X-Forwarded-Host")
	if len(values) == 0 {
		return ""
	}
	raw := values[len(values)-1]
	parts := strings.Split(raw, ",")
	last := strings.TrimSpace(parts[len(parts)-1])
	if last == "" || strings.ContainsAny(last, " \t\r\n") {
		return ""
	}
	return last
}

// RequestIsHTTPS returns true if the request arrived over TLS or via a trusted
// reverse proxy declaring the outer protocol as https.
func RequestIsHTTPS(c *gin.Context) bool {
	return c != nil && c.Request != nil && (c.Request.TLS != nil || ForwardedProto(c) == "https")
}

// ConfigureTrustedProxies configures Gin's trusted proxies from CANVAS_TRUSTED_PROXIES.
func ConfigureTrustedProxies(r *gin.Engine) error {
	raw := strings.TrimSpace(os.Getenv("CANVAS_TRUSTED_PROXIES"))
	if raw == "" {
		return r.SetTrustedProxies([]string{
			"127.0.0.1/32",
			"::1/128",
			"10.0.0.0/8",
			"172.16.0.0/12",
			"192.168.0.0/16",
		})
	}
	if strings.EqualFold(raw, "none") || strings.EqualFold(raw, "off") {
		return r.SetTrustedProxies(nil)
	}
	var proxies []string
	for _, part := range strings.Split(raw, ",") {
		if value := strings.TrimSpace(part); value != "" {
			proxies = append(proxies, value)
		}
	}
	return r.SetTrustedProxies(proxies)
}
