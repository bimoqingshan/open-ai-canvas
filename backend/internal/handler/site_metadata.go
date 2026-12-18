package handler

import (
	"encoding/xml"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"

	"yingce/backend/internal/service"

	"github.com/gin-gonic/gin"
)

type sitemapDocument struct {
	XMLName xml.Name     `xml:"urlset"`
	XMLNS   string       `xml:"xmlns,attr"`
	URLs    []sitemapURL `xml:"url"`
}

type sitemapURL struct {
	Loc string `xml:"loc"`
}

// RegisterSiteMetadataRoutes exposes crawler metadata outside the JSON API envelope.
func RegisterSiteMetadataRoutes(r *gin.Engine, svc *service.Service) {
	r.GET("/robots.txt", func(c *gin.Context) {
		origin := requestOrigin(c)
		addVaryHeader(c, "Host")
		c.Data(http.StatusOK, "text/plain; charset=utf-8", []byte(buildRobots(origin)))
	})
	r.GET("/sitemap.xml", func(c *gin.Context) {
		features, err := svc.FeatureAvailability()
		if err != nil {
			failService(c, err)
			return
		}
		paths := []string{"/", "/create", "/login", "/register"}
		if features.WelcomeEnabled {
			paths = append(paths, "/welcome")
		}
		body, err := buildSitemap(requestOrigin(c), paths)
		if err != nil {
			fail(c, http.StatusInternalServerError, err)
			return
		}
		addVaryHeader(c, "Host")
		if strings.TrimSpace(os.Getenv("CANVAS_PUBLIC_BASE_URL")) != "" {
			c.Header("Cache-Control", "public, max-age=600")
		} else {
			c.Header("Cache-Control", "private, max-age=60")
		}
		c.Data(http.StatusOK, "application/xml; charset=utf-8", body)
	})
}

var metadataTrustedProxyNets = func() []*net.IPNet {
	var nets []*net.IPNet
	for _, cidr := range []string{"127.0.0.1/32", "::1/128", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16"} {
		if _, network, err := net.ParseCIDR(cidr); err == nil {
			nets = append(nets, network)
		}
	}
	return nets
}()

func isTrustedMetadataPeer(c *gin.Context) bool {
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
	for _, network := range metadataTrustedProxyNets {
		if network.Contains(ip) {
			return true
		}
	}
	return false
}

func requestOrigin(c *gin.Context) string {
	if rawPublic := strings.TrimSpace(os.Getenv("CANVAS_PUBLIC_BASE_URL")); rawPublic != "" {
		if parsed, err := url.Parse(rawPublic); err == nil && (parsed.Scheme == "http" || parsed.Scheme == "https") && parsed.User == nil && isSafeOriginHost(parsed.Host) {
			return (&url.URL{Scheme: parsed.Scheme, Host: parsed.Host}).String()
		}
	}
	scheme := ""
	if isTrustedMetadataPeer(c) {
		scheme = strings.TrimSpace(strings.Split(c.GetHeader("X-Forwarded-Proto"), ",")[0])
	}
	if scheme != "http" && scheme != "https" {
		if c.Request.TLS != nil {
			scheme = "https"
		} else {
			scheme = "http"
		}
	}
	host := strings.TrimSpace(c.Request.Host)
	if !isSafeOriginHost(host) {
		return ""
	}
	return (&url.URL{Scheme: scheme, Host: host}).String()
}

func isSafeOriginHost(host string) bool {
	if host == "" || len(host) > 255 {
		return false
	}
	if strings.ContainsAny(host, " \t\r\n/\\?#@'\"`$();|&<>") {
		return false
	}
	parsed, err := url.Parse("https://" + host)
	if err != nil || parsed.Host != host || parsed.Hostname() == "" || parsed.User != nil {
		return false
	}
	return true
}

func buildRobots(origin string) string {
	var builder strings.Builder
	builder.WriteString("User-agent: *\nAllow: /\n")
	for _, path := range []string{"/api/", "/admin", "/assets", "/canvas", "/projects", "/teams", "/tasks", "/settings", "/plugins", "/skills", "/wallet", "/referral"} {
		builder.WriteString("Disallow: ")
		builder.WriteString(path)
		builder.WriteByte('\n')
	}
	if origin != "" {
		builder.WriteString("Sitemap: ")
		builder.WriteString(origin)
		builder.WriteString("/sitemap.xml\n")
	}
	return builder.String()
}

func buildSitemap(origin string, paths []string) ([]byte, error) {
	document := sitemapDocument{XMLNS: "http://www.sitemaps.org/schemas/sitemap/0.9"}
	for _, path := range paths {
		document.URLs = append(document.URLs, sitemapURL{Loc: origin + path})
	}
	body, err := xml.MarshalIndent(document, "", "  ")
	if err != nil {
		return nil, err
	}
	return append([]byte(xml.Header), body...), nil
}
