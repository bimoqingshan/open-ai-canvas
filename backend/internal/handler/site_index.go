package handler

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"html"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"yingce/backend/internal/service"

	"github.com/gin-gonic/gin"
	"golang.org/x/sync/singleflight"
)

// 站点元数据由后端渲染：搜索引擎抓取首页时不执行前端 JS，静态构建产物里的
// 标题、描述、OG 和图标只能是构建时的内置值，后台「站点及外观」的配置不会生效。
// 这里按当前外观替换 index.html 中的标记块，未配置时回落到内置品牌默认值。
const (
	siteMetadataStart = "<!--site-metadata:start-->"
	siteMetadataEnd   = "<!--site-metadata:end-->"

	defaultSiteBrandName   = "影策"
	defaultSiteTitle       = "影策"
	defaultSiteDescription = "影策，面向 AI 影视与短剧创作的工作台。"
	defaultSiteIcon        = "/favicon.ico"
	defaultSiteLightIcon   = "/favicon-light.png"
	defaultSiteDarkIcon    = "/favicon-dark.png"
	defaultSiteTouchIcon   = "/apple-touch-icon.png"
)

const (
	indexTemplateStatInterval    = 2 * time.Second
	siteAppearanceCacheTTL       = 5 * time.Second
	siteAppearanceFailureBackoff = 2 * time.Second
)

// indexTemplate 缓存构建产物 index.html，并依据 mtime/size 变化重载：
// 前端重新发布后无需重启后端即可拿到新的静态资源引用。
type indexTemplate struct {
	path string

	mu        sync.RWMutex
	body      []byte
	modified  time.Time
	size      int64
	checkedAt time.Time
}

func (t *indexTemplate) load() ([]byte, time.Time, int64, error) {
	now := time.Now()
	t.mu.RLock()
	if t.body != nil && now.Sub(t.checkedAt) < indexTemplateStatInterval {
		body, modified, size := t.body, t.modified, t.size
		t.mu.RUnlock()
		return body, modified, size, nil
	}
	t.mu.RUnlock()

	info, err := os.Stat(t.path)
	if err != nil {
		return nil, time.Time{}, 0, err
	}
	t.mu.RLock()
	if t.body != nil && info.ModTime().Equal(t.modified) && info.Size() == t.size {
		body, modified, size := t.body, t.modified, t.size
		t.mu.RUnlock()
		t.mu.Lock()
		t.checkedAt = now
		t.mu.Unlock()
		return body, modified, size, nil
	}
	t.mu.RUnlock()

	body, err := os.ReadFile(t.path)
	if err != nil {
		return nil, time.Time{}, 0, err
	}
	t.mu.Lock()
	t.body, t.modified, t.size, t.checkedAt = body, info.ModTime(), info.Size(), now
	t.mu.Unlock()
	return body, info.ModTime(), info.Size(), nil
}

type siteAppearanceCache struct {
	mu        sync.RWMutex
	group     singleflight.Group
	cached    *service.PublicAppearanceSetting
	cachedErr error
	expiresAt time.Time
}

type siteAppearanceResult struct {
	appearance *service.PublicAppearanceSetting
	err        error
}

func (c *siteAppearanceCache) get(svc *service.Service) (*service.PublicAppearanceSetting, error) {
	if svc == nil {
		return nil, nil
	}
	now := time.Now()
	c.mu.RLock()
	if now.Before(c.expiresAt) {
		appearance, err := c.cached, c.cachedErr
		c.mu.RUnlock()
		return appearance, err
	}
	c.mu.RUnlock()

	value, _, _ := c.group.Do("appearance", func() (any, error) {
		c.mu.RLock()
		if time.Now().Before(c.expiresAt) {
			appearance, err := c.cached, c.cachedErr
			c.mu.RUnlock()
			return siteAppearanceResult{appearance: appearance, err: err}, nil
		}
		c.mu.RUnlock()

		appearance, err := svc.Appearance()
		ttl := siteAppearanceCacheTTL
		if err != nil {
			ttl = siteAppearanceFailureBackoff
		}
		c.mu.Lock()
		c.cached = appearance
		c.cachedErr = err
		c.expiresAt = time.Now().Add(ttl)
		c.mu.Unlock()
		return siteAppearanceResult{appearance: appearance, err: err}, nil
	})
	result := value.(siteAppearanceResult)
	return result.appearance, result.err
}

// RegisterSiteIndexRoutes 让后端接管首页 HTML 和站点图标，nginx 以静态文件兜底。
func RegisterSiteIndexRoutes(r *gin.Engine, svc *service.Service) {
	path := strings.TrimSpace(os.Getenv("CANVAS_WEB_INDEX_PATH"))
	if path == "" {
		path = "/srv/web/index.html"
	}
	template := &indexTemplate{path: path}
	appearanceCache := &siteAppearanceCache{}
	serve := func(c *gin.Context) { serveSiteIndex(c, svc, template, appearanceCache) }
	brandIcon := func(c *gin.Context) { serveBrandIcon(c, svc, appearanceCache) }
	r.GET("/", serve)
	r.HEAD("/", serve)
	r.GET("/index.html", serve)
	r.HEAD("/index.html", serve)
	r.GET("/brand-icon", brandIcon)
	r.HEAD("/brand-icon", brandIcon)
}

func serveSiteIndex(c *gin.Context, svc *service.Service, template *indexTemplate, cache *siteAppearanceCache) {
	body, modified, size, err := template.load()
	if err != nil {
		// 后端看不到前端产物时交给新的逻辑：nginx 对 5xx 回落到静态 index.html。
		if c.Request.Method == http.MethodHead {
			c.Status(http.StatusServiceUnavailable)
			return
		}
		c.String(http.StatusServiceUnavailable, "站点页面暂不可用")
		return
	}
	var appearance *service.PublicAppearanceSetting
	var appearanceErr error
	if cache != nil {
		appearance, appearanceErr = cache.get(svc)
	} else {
		appearance, appearanceErr = svc.Appearance()
	}
	if appearanceErr != nil {
		log.Printf("site index appearance lookup failed: %v", appearanceErr)
		appearance = nil
	}
	origin := requestOrigin(c)
	canonicalPath := siteCanonicalPath(c)
	etag := siteIndexETag(modified, size, origin, canonicalPath, appearance)
	c.Header("Cache-Control", "no-cache, must-revalidate")
	c.Header("ETag", etag)
	if ifNoneMatch(c.GetHeader("If-None-Match"), etag) {
		c.Status(http.StatusNotModified)
		return
	}
	block := renderSiteMetadata(origin, canonicalPath, appearance)
	rendered := replaceSiteMetadata(body, block)
	if c.Request.Method == http.MethodHead {
		c.Header("Content-Type", "text/html; charset=utf-8")
		c.Header("Content-Length", strconv.Itoa(len(rendered)))
		c.Status(http.StatusOK)
		return
	}
	c.Data(http.StatusOK, "text/html; charset=utf-8", rendered)
}

func siteIndexETag(modified time.Time, size int64, origin string, path string, appearance *service.PublicAppearanceSetting) string {
	rev := "default"
	if appearance != nil && strings.TrimSpace(appearance.Revision) != "" {
		rev = strings.TrimSpace(appearance.Revision)
	}
	sum := sha256.Sum256([]byte(fmt.Sprintf("%d:%d:%s:%s:%s", modified.UnixNano(), size, rev, origin, path)))
	return fmt.Sprintf(`W/"site-%s"`, hex.EncodeToString(sum[:8]))
}

// siteCanonicalPath 取浏览器实际请求的路径：SPA 深链经 try_files 回落到
// index.html 后仍按原路径给出 canonical，避免所有页面都声明成首页。
func siteCanonicalPath(c *gin.Context) string {
	path := strings.TrimSpace(c.GetHeader("X-Canvas-Original-Uri"))
	if path == "" {
		path = c.Request.URL.RequestURI()
	}
	if index := strings.IndexAny(path, "?#"); index >= 0 {
		path = path[:index]
	}
	if path == "" || path == "/index.html" || !strings.HasPrefix(path, "/") {
		return "/"
	}
	if len(path) > 512 {
		return "/"
	}
	return path
}

func replaceSiteMetadata(body []byte, block string) []byte {
	start := bytes.Index(body, []byte(siteMetadataStart))
	end := bytes.Index(body, []byte(siteMetadataEnd))
	if start < 0 || end < 0 || end < start {
		log.Printf("site index metadata markers missing; serving built-in markup")
		return body
	}
	var out bytes.Buffer
	out.Write(body[:start+len(siteMetadataStart)])
	out.WriteString("\n")
	out.WriteString(block)
	out.WriteString("\n        ")
	out.Write(body[end:])
	return out.Bytes()
}

type siteMetadata struct {
	title          string
	description    string
	keywords       string
	siteName       string
	canonical      string
	logoConfigured bool
	iconURL        string
	touchIcon      string
	themeColor     string
	imageURL       string
}

func renderSiteMetadata(origin string, path string, appearance *service.PublicAppearanceSetting) string {
	meta := siteMetadata{
		title:       defaultSiteTitle,
		description: defaultSiteDescription,
		siteName:    defaultSiteBrandName,
		canonical:   joinSiteOrigin(origin, path),
		iconURL:     defaultSiteIcon,
		touchIcon:   defaultSiteTouchIcon,
	}
	if appearance != nil {
		if value := strings.TrimSpace(appearance.SEOTitle); value != "" {
			meta.title = value
		}
		if value := strings.TrimSpace(appearance.SEODescription); value != "" {
			meta.description = value
		}
		meta.keywords = strings.TrimSpace(appearance.SEOKeywords)
		if value := strings.TrimSpace(appearance.BrandName); value != "" {
			meta.siteName = value
		}
		meta.themeColor = strings.TrimSpace(appearance.ActiveSkin.Tokens.Light.Canvas)
		if appearance.LogoConfigured {
			// 图标走专用公开路径而不是 /api：robots.txt 屏蔽了 /api/，
			// 爬虫不会去抓被 robots 规则排除的 favicon。
			icon := "/brand-icon?v=" + strings.TrimSpace(appearance.Revision)
			meta.logoConfigured = true
			meta.iconURL = icon
			meta.touchIcon = icon
			meta.imageURL = joinSiteOrigin(origin, icon)
		}
	}

	var builder strings.Builder
	line := func(format string, args ...any) {
		builder.WriteString("        ")
		builder.WriteString(fmt.Sprintf(format, args...))
		builder.WriteString("\n")
	}
	line(`<meta name="description" content="%s" />`, html.EscapeString(meta.description))
	line(`<meta name="robots" content="index,follow" />`)
	if isSiteColor(meta.themeColor) {
		line(`<meta name="theme-color" content="%s" />`, meta.themeColor)
	}
	line(`<meta property="og:type" content="website" />`)
	line(`<meta property="og:title" content="%s" />`, html.EscapeString(meta.title))
	line(`<meta property="og:description" content="%s" />`, html.EscapeString(meta.description))
	line(`<meta property="og:site_name" content="%s" />`, html.EscapeString(meta.siteName))
	if meta.imageURL != "" {
		line(`<meta property="og:image" content="%s" />`, html.EscapeString(meta.imageURL))
	}
	line(`<meta name="twitter:card" content="%s" />`, twitterCard(meta.imageURL))
	line(`<meta name="twitter:title" content="%s" />`, html.EscapeString(meta.title))
	line(`<meta name="twitter:description" content="%s" />`, html.EscapeString(meta.description))
	if meta.keywords != "" {
		line(`<meta name="keywords" content="%s" />`, html.EscapeString(meta.keywords))
	}
	line(`<link rel="canonical" href="%s" />`, html.EscapeString(meta.canonical))
	line(`<link rel="sitemap" type="application/xml" href="/sitemap.xml" />`)
	if meta.logoConfigured {
		line(`<link rel="icon" href="%s" />`, html.EscapeString(meta.iconURL))
	} else {
		line(`<link rel="icon" href="%s" sizes="any" />`, html.EscapeString(meta.iconURL))
		line(`<link rel="icon" href="%s" type="image/png" media="(prefers-color-scheme: light)" />`, defaultSiteLightIcon)
		line(`<link rel="icon" href="%s" type="image/png" media="(prefers-color-scheme: dark)" />`, defaultSiteDarkIcon)
	}
	line(`<link rel="apple-touch-icon" href="%s" />`, html.EscapeString(meta.touchIcon))
	line(`<title>%s</title>`, html.EscapeString(meta.title))
	return strings.TrimSuffix(builder.String(), "\n")
}

func twitterCard(imageURL string) string {
	if imageURL == "" {
		return "summary"
	}
	return "summary_large_image"
}

func joinSiteOrigin(origin string, path string) string {
	if origin == "" {
		return path
	}
	return origin + path
}

// isSiteColor 只放行 #rgb/#rrggbb(#aa) 形式，外观配置已校验，这里再兜一层。
func isSiteColor(value string) bool {
	if len(value) < 4 || value[0] != '#' {
		return false
	}
	if len(value) != 4 && len(value) != 7 && len(value) != 9 {
		return false
	}
	for _, char := range value[1:] {
		if !((char >= '0' && char <= '9') || (char >= 'a' && char <= 'f') || (char >= 'A' && char <= 'F')) {
			return false
		}
	}
	return true
}

func serveBrandIcon(c *gin.Context, svc *service.Service, cache *siteAppearanceCache) {
	var appearance *service.PublicAppearanceSetting
	var err error
	if cache != nil {
		appearance, err = cache.get(svc)
	} else {
		appearance, err = svc.Appearance()
	}
	if err != nil {
		// 404 交给 nginx 回落到内置图标；500 会把错误页直接返回给爬虫。
		log.Printf("brand icon appearance lookup failed: %v", err)
		c.Status(http.StatusNotFound)
		return
	}
	if !appearance.LogoConfigured {
		c.Status(http.StatusNotFound)
		return
	}
	delivery, err := svc.PrepareAppearanceAssetDelivery(service.AppearanceAssetLogo, resourceAccessOptions(c), c.GetHeader("Range"))
	if err != nil {
		// 只配置了深色 Logo 时 light slot 为空，退回深色槽位。
		delivery, err = svc.PrepareAppearanceAssetDelivery(service.AppearanceAssetDarkLogo, resourceAccessOptions(c), c.GetHeader("Range"))
	}
	if err != nil {
		c.Status(http.StatusNotFound)
		return
	}
	serveResourceDelivery(c, delivery, "public, max-age=86400", "")
}
