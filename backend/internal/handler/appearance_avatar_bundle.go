package handler

import (
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"yingce/backend/internal/model"
	"yingce/backend/internal/service"
)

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
			if stream.Seeker != nil {
				http.ServeContent(c.Writer, c.Request, name, time.Time{}, stream.Seeker)
				return
			}
			serveStreamedAppearanceAsset(c, stream)
		}
	}
	r.GET("/public/appearance/avatar/:id/*file", serve("public"))
	r.GET("/admin/settings/appearance/avatar/:id/*file", serve("admin"))
	r.GET("/appearance/avatar/:id/*file", serve("personal"))
}

// serveStreamedAppearanceAsset streams Deflate-compressed ZIP entries without
// buffering 64-128 MiB in heap while still honoring single-range HTTP 206
// requests required by HTML5 <video> playback.
func serveStreamedAppearanceAsset(c *gin.Context, stream *service.AppearanceAssetStream) {
	if stream.Size >= 0 {
		c.Header("Accept-Ranges", "bytes")
	}
	if rangeHeader := strings.TrimSpace(c.GetHeader("Range")); rangeHeader != "" && stream.Size > 0 {
		start, end, matched, unsatisfiable := parseSingleByteRange(rangeHeader, stream.Size)
		if unsatisfiable {
			c.Header("Content-Range", fmt.Sprintf("bytes */%d", stream.Size))
			c.Status(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		if matched {
			if start > 0 {
				if _, err := io.CopyN(io.Discard, stream.Body, start); err != nil {
					c.Status(http.StatusInternalServerError)
					return
				}
			}
			length := end - start + 1
			c.Header("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, stream.Size))
			c.Header("Content-Length", strconv.FormatInt(length, 10))
			c.Status(http.StatusPartialContent)
			if c.Request.Method != http.MethodHead {
				_, _ = io.CopyN(c.Writer, stream.Body, length)
			}
			return
		}
	}
	if stream.Size >= 0 {
		c.Header("Content-Length", strconv.FormatInt(stream.Size, 10))
	}
	c.Status(http.StatusOK)
	if c.Request.Method != http.MethodHead {
		_, _ = io.Copy(c.Writer, stream.Body)
	}
}

func parseSingleByteRange(header string, size int64) (start, end int64, matched, unsatisfiable bool) {
	const prefix = "bytes="
	if !strings.HasPrefix(header, prefix) || size <= 0 {
		return 0, 0, false, false
	}
	spec := strings.TrimSpace(strings.TrimPrefix(header, prefix))
	if spec == "" || strings.Contains(spec, ",") {
		return 0, 0, false, false
	}
	rawStart, rawEnd, ok := strings.Cut(spec, "-")
	if !ok {
		return 0, 0, false, false
	}
	rawStart = strings.TrimSpace(rawStart)
	rawEnd = strings.TrimSpace(rawEnd)
	if rawStart == "" {
		suffix, err := strconv.ParseInt(rawEnd, 10, 64)
		if err != nil {
			return 0, 0, false, false
		}
		if suffix <= 0 {
			return 0, 0, false, true
		}
		if suffix > size {
			suffix = size
		}
		return size - suffix, size - 1, true, false
	}
	parsedStart, err := strconv.ParseInt(rawStart, 10, 64)
	if err != nil || parsedStart < 0 {
		return 0, 0, false, false
	}
	if parsedStart >= size {
		return 0, 0, false, true
	}
	if rawEnd == "" {
		return parsedStart, size - 1, true, false
	}
	parsedEnd, err := strconv.ParseInt(rawEnd, 10, 64)
	if err != nil || parsedEnd < parsedStart {
		return 0, 0, false, false
	}
	if parsedEnd >= size {
		parsedEnd = size - 1
	}
	return parsedStart, parsedEnd, true, false
}
