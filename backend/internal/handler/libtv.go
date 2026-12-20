package handler

import (
	"crypto/subtle"
	"net/http"
	"net/url"
	"strings"
	"time"

	"yingce/backend/internal/kernel"
	"yingce/backend/internal/service"

	"github.com/gin-gonic/gin"
)

const libTVStateCookie = "yingce-libtv-oauth-state"

func setLibTVStateCookie(c *gin.Context, value string, maxAge int) {
	http.SetCookie(c.Writer, &http.Cookie{
		Name:     libTVStateCookie,
		Value:    value,
		Path:     "/api/admin/settings/libtv/oauth",
		MaxAge:   maxAge,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   RequestIsHTTPS(c),
	})
}

func RegisterLibTVRoutes(r *gin.RouterGroup, svc *service.Service) {
	r.GET("/admin/settings/libtv", func(c *gin.Context) {
		user, err := currentUser(c, svc)
		if err != nil {
			failService(c, err)
			return
		}
		setting, err := svc.AdminLibTVSetting(user)
		if err != nil {
			failService(c, err)
			return
		}
		ok(c, gin.H{"setting": setting})
	})
	r.PATCH("/admin/settings/libtv", func(c *gin.Context) {
		user, err := currentUser(c, svc)
		if err != nil {
			failService(c, err)
			return
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 16<<10)
		var req service.LibTVSettingRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			fail(c, http.StatusBadRequest, err)
			return
		}
		setting, err := svc.UpdateLibTVSetting(user, req)
		if err != nil {
			failService(c, err)
			return
		}
		ok(c, gin.H{"setting": setting})
	})
	r.POST("/admin/settings/libtv/test", func(c *gin.Context) {
		user, err := currentUser(c, svc)
		if err != nil {
			failService(c, err)
			return
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 16<<10)
		var req service.LibTVImportRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			fail(c, http.StatusBadRequest, err)
			return
		}
		if err := svc.TestLibTV(user, strings.TrimSpace(req.UUID)); err != nil {
			failService(c, err)
			return
		}
		ok(c, gin.H{"ok": true})
	})
	r.POST("/admin/settings/libtv/oauth/start", func(c *gin.Context) {
		user, err := currentUser(c, svc)
		if err != nil {
			failService(c, err)
			return
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 16<<10)
		var req service.LibTVConnectStartRequest
		if c.Request.ContentLength != 0 {
			if err := c.ShouldBindJSON(&req); err != nil {
				fail(c, http.StatusBadRequest, err)
				return
			}
		}
		result, err := svc.StartLibTVOAuth(user, req)
		if err != nil {
			failService(c, err)
			return
		}
		if parsed, parseErr := url.Parse(result.AuthorizeURL); parseErr == nil {
			if state := strings.TrimSpace(parsed.Query().Get("state")); state != "" {
				setLibTVStateCookie(c, state, 600)
			}
		}
		ok(c, result)
	})
	r.GET("/admin/settings/libtv/oauth/callback", func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		c.Header("Referrer-Policy", "no-referrer")
		if !enforceServiceRateLimit(c, svc, "libtv-oauth-callback:"+c.ClientIP(), 30, time.Minute) {
			return
		}
		state := strings.TrimSpace(c.Query("state"))
		cookie, cookieErr := c.Request.Cookie(libTVStateCookie)
		if cookieErr != nil || state == "" || subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(state)) != 1 {
			failService(c, kernel.BadAuthRequest("LibTV 授权状态与当前浏览器不匹配，请重新发起连接"))
			return
		}
		setLibTVStateCookie(c, "", -1)
		page, status, err := svc.CompleteLibTVOAuthCallback(c.Query("code"), state, c.Query("error"), c.Query("error_description"))
		if err != nil {
			failService(c, err)
			return
		}
		c.Data(status, "text/html; charset=utf-8", []byte(page))
	})
	r.POST("/admin/settings/libtv/oauth/complete", func(c *gin.Context) {
		user, err := currentUser(c, svc)
		if err != nil {
			failService(c, err)
			return
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 16<<10)
		var req service.LibTVConnectCompleteRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			fail(c, http.StatusBadRequest, err)
			return
		}
		setting, err := svc.CompleteLibTVOAuth(user, req)
		if err != nil {
			failService(c, err)
			return
		}
		ok(c, gin.H{"setting": setting})
	})
	r.POST("/admin/settings/libtv/oauth/disconnect", func(c *gin.Context) {
		user, err := currentUser(c, svc)
		if err != nil {
			failService(c, err)
			return
		}
		setting, err := svc.DisconnectLibTV(user)
		if err != nil {
			failService(c, err)
			return
		}
		ok(c, gin.H{"setting": setting})
	})
	r.POST("/canvas-projects/:id/import/libtv", func(c *gin.Context) {
		user, err := currentUser(c, svc)
		if err != nil {
			failService(c, err)
			return
		}
		if user == nil {
			failService(c, service.Unauthorized("请先登录"))
			return
		}
		if policy, available := loadRuntimePolicy(c, svc); !available || !enforceServiceRateLimit(c, svc, "resource-import:"+user.ID, policy.Request.ResourceImportPerMinute, time.Minute) {
			return
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 16<<10)
		var req service.LibTVImportRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			fail(c, http.StatusBadRequest, err)
			return
		}
		result, err := svc.ImportLibTV(user.ID, c.Param("id"), strings.TrimSpace(req.UUID))
		if err != nil {
			failService(c, err)
			return
		}
		ok(c, result)
	})
}
