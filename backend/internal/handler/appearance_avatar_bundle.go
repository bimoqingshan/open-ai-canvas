package handler

import (
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"yingce/backend/internal/model"
	"yingce/backend/internal/service"
)

var appearanceStreamSlots = make(chan struct{}, 32)

func registerAgentAvatarBundleRoutes(r *gin.RouterGroup, svc *service.Service) {
	upload := func(admin bool) gin.HandlerFunc {
		return func(c *gin.Context) {
			actor, err := currentUser(c, svc)
			if err != nil {
				failService(c, err)
				return
			}
			if admin {
				if err := svc.RequireAdmin(actor); err != nil {
					failService(c, err)
					return
				}
			}
			policy, available := loadRuntimePolicy(c, svc)
			if !available || !enforceRateLimit(c, "avatar-bundle-upload:"+actor.ID, policy.Request.ResourceUploadPerMinute, time.Minute) {
				return
			}
			c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, service.AgentAvatarBundleMaxBytes+(1<<20))
			file, err := c.FormFile("file")
			if c.Request.MultipartForm != nil {
				defer c.Request.MultipartForm.RemoveAll()
			}
			if err != nil {
				fail(c, http.StatusBadRequest, err)
				return
			}
			var result *service.AgentAvatarBundleImport
			if admin {
				result, err = svc.UploadAgentAvatarBundle(actor, file)
			} else {
				result, err = svc.UploadPersonalAgentAvatarBundle(actor, file)
			}
			if err != nil {
				failService(c, err)
				return
			}
			ok(c, gin.H{"bundle": result})
		}
	}
	r.POST("/admin/settings/appearance/avatar-bundles", upload(true))
	r.POST("/appearance/avatar-bundles", upload(false))

	serve := func(scope string) gin.HandlerFunc {
		return func(c *gin.Context) {
			var actor *model.User
			if scope != "public" {
				var err error
				actor, err = currentUser(c, svc)
				if err != nil {
					failService(c, err)
					return
				}
				if scope == "admin" {
					if err := svc.RequireAdmin(actor); err != nil {
						failService(c, err)
						return
					}
				}
			}
			if scope == "public" {
				if !enforceRateLimit(c, "public-appearance-avatar:"+c.ClientIP(), 120, time.Minute) {
					return
				}
			}
			select {
			case appearanceStreamSlots <- struct{}{}:
				defer func() { <-appearanceStreamSlots }()
			default:
				c.Status(http.StatusTooManyRequests)
				return
			}
			name := strings.TrimPrefix(c.Param("file"), "/")
			var stream *service.AppearanceAssetStream
			var err error
			if scope == "personal" {
				stream, err = svc.OpenPersonalAgentAvatarBundleAsset(actor, c.Param("id"), name)
			} else {
				stream, err = svc.OpenAgentAvatarBundleAsset(actor, c.Param("id"), name)
			}
			if err != nil {
				failService(c, err)
				return
			}
			defer stream.Body.Close()
			c.Header("X-Content-Type-Options", "nosniff")
			c.Header("Content-Security-Policy", "default-src 'none'; media-src 'self'")
			c.Header("Content-Type", stream.ContentType)
			if scope != "public" {
				c.Header("Cache-Control", "private, no-store")
			} else {
				c.Header("Cache-Control", "public, max-age=31536000, immutable")
			}
			defer clearStreamWriteDeadline(c.Writer)
			if stream.Seeker != nil {
				http.ServeContent(deadlineResponseWriter{ResponseWriter: c.Writer, timeout: defaultStreamWriteTimeout}, c.Request, name, time.Time{}, stream.Seeker)
				return
			}
			serveStreamedAppearanceAsset(c, stream)
		}
	}
	r.GET("/public/appearance/avatar/:id/*file", serve("public"))
	r.GET("/admin/settings/appearance/avatar/:id/*file", serve("admin"))
	r.GET("/appearance/avatar/:id/*file", serve("personal"))
}

// serveStreamedAppearanceAsset streams non-seekable Deflate-compressed ZIP entries
// without buffering 64-128 MiB in heap. Arbitrary Range seeks are disabled so
// unauthenticated callers cannot trigger repeated CPU-heavy Deflate decompression.
func serveStreamedAppearanceAsset(c *gin.Context, stream *service.AppearanceAssetStream) {
	c.Header("Accept-Ranges", "none")
	if stream.Size >= 0 {
		c.Header("Content-Length", strconv.FormatInt(stream.Size, 10))
	}
	c.Status(http.StatusOK)
	if c.Request.Method != http.MethodHead {
		_, _ = io.Copy(deadlineWriter{w: c.Writer, timeout: defaultStreamWriteTimeout}, stream.Body)
	}
}
