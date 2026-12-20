package handler

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"yingce/backend/internal/service"
)

func registerCanvasTransferRoutes(r *gin.RouterGroup, svc *service.Service) {
	group := r.Group("/canvas-transfers")
	group.Use(func(c *gin.Context) {
		if c.Param("teamId") == "" {
			c.Next()
			return
		}
		user, err := currentUser(c, svc)
		if err == nil {
			err = svc.RequireCanvasTransferAccess(user.ID, c.Param("teamId"))
		}
		if err != nil {
			failService(c, err)
			c.Abort()
			return
		}
		c.Next()
	})
	group.GET("/exports", func(c *gin.Context) {
		user, err := currentUser(c, svc)
		if err != nil {
			failService(c, err)
			return
		}
		result, err := svc.CanvasTransferExports(user.ID, c.Param("teamId"))
		if err != nil {
			failService(c, err)
			return
		}
		ok(c, gin.H{"items": result})
	})
	group.POST("/exports", func(c *gin.Context) {
		user, err := currentUser(c, svc)
		if err != nil {
			failService(c, err)
			return
		}
		if !enforceRateLimit(c, "canvas-transfer-export:"+user.ID, 30, time.Hour) {
			return
		}
		var req service.CanvasTransferExportRequest
		if err := teamBody(c, &req, 33<<20); err != nil {
			failService(c, err)
			return
		}
		result, err := svc.CreateCanvasTransferExport(user.ID, req, c.Param("teamId"))
		if err != nil {
			failService(c, err)
			return
		}
		ok(c, result)
	})
	group.GET("/exports/:id/file", func(c *gin.Context) {
		user, err := currentUser(c, svc)
		if err != nil {
			failService(c, err)
			return
		}
		c.Header("Content-Type", "application/zip")
		c.Header("Content-Disposition", `attachment; filename="canvas.zip"`)
		c.Header("Cache-Control", "private, no-store")
		c.Header("X-Accel-Buffering", "no")
		dw := deadlineWriter{w: c.Writer, timeout: defaultStreamWriteTimeout}
		if err := svc.WriteCanvasTransferExportContext(c.Request.Context(), user.ID, c.Param("id"), dw, c.Param("teamId")); err != nil {
			if !c.Writer.Written() {
				c.Header("Content-Disposition", "")
				c.Header("Content-Type", "")
				failService(c, err)
				return
			}
			if !errors.Is(err, context.Canceled) {
				panic(http.ErrAbortHandler)
			}
		}
	})
	group.DELETE("/exports/:id", func(c *gin.Context) {
		user, err := currentUser(c, svc)
		if err != nil {
			failService(c, err)
			return
		}
		if err := svc.CloseCanvasTransferExport(user.ID, c.Param("id"), c.Param("teamId")); err != nil {
			failService(c, err)
			return
		}
		ok(c, gin.H{"closed": true})
	})
	group.POST("/imports", func(c *gin.Context) {
		user, err := currentUser(c, svc)
		if err != nil {
			failService(c, err)
			return
		}
		if !enforceServiceRateLimit(c, svc, "canvas-transfer-import:"+user.ID, 30, time.Hour) {
			return
		}
		var req service.CanvasTransferImportRequest
		if err := teamBody(c, &req, 33<<20); err != nil {
			failService(c, err)
			return
		}
		result, err := svc.PrepareCanvasTransferImport(user.ID, req, c.Param("teamId"))
		if err != nil {
			failService(c, err)
			return
		}
		ok(c, result)
	})
	group.GET("/imports", func(c *gin.Context) {
		user, err := currentUser(c, svc)
		if err != nil {
			failService(c, err)
			return
		}
		result, err := svc.CanvasTransferImportList(user.ID, c.Param("teamId"))
		if err != nil {
			failService(c, err)
			return
		}
		ok(c, gin.H{"items": result})
	})
	group.GET("/imports/:id", func(c *gin.Context) {
		user, err := currentUser(c, svc)
		if err != nil {
			failService(c, err)
			return
		}
		result, err := svc.CanvasTransferImportStatus(user.ID, c.Param("id"), c.Param("teamId"))
		if err != nil {
			failService(c, err)
			return
		}
		ok(c, result)
	})
	group.POST("/imports/:id/files/:fileId", func(c *gin.Context) {
		user, err := currentUser(c, svc)
		if err != nil {
			failService(c, err)
			return
		}
		limit, err := svc.CanvasTransferFileUploadLimit()
		if err != nil {
			failService(c, err)
			return
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, limit+(1<<20))
		defer cleanupMultipartForm(c)
		if err := c.Request.ParseMultipartForm(8 << 20); err != nil {
			failService(c, service.BadAuthRequest("上传文件无效或超过限制"))
			return
		}
		file, err := c.FormFile("file")
		if err != nil {
			failService(c, service.BadAuthRequest("请选择媒体文件"))
			return
		}
		result, err := svc.UploadCanvasTransferFile(user.ID, c.Param("id"), c.Param("fileId"), file, c.Param("teamId"))
		if err != nil {
			failService(c, err)
			return
		}
		ok(c, result)
	})
	group.POST("/imports/:id/commit", func(c *gin.Context) {
		user, err := currentUser(c, svc)
		if err != nil {
			failService(c, err)
			return
		}
		result, err := svc.CommitCanvasTransferImport(user.ID, c.Param("id"), c.Param("teamId"))
		if err != nil {
			failService(c, err)
			return
		}
		ok(c, result)
	})
	group.PATCH("/imports/:id/target", func(c *gin.Context) {
		user, err := currentUser(c, svc)
		if err != nil {
			failService(c, err)
			return
		}
		var target service.CanvasTransferTarget
		if err := teamBody(c, &target, 4<<10); err != nil {
			failService(c, err)
			return
		}
		result, err := svc.RefreshCanvasTransferTarget(user.ID, c.Param("id"), target, c.Param("teamId"))
		if err != nil {
			failService(c, err)
			return
		}
		ok(c, result)
	})
	group.POST("/imports/:id/cancel", func(c *gin.Context) {
		user, err := currentUser(c, svc)
		if err != nil {
			failService(c, err)
			return
		}
		result, err := svc.CancelCanvasTransferImport(user.ID, c.Param("id"), c.Param("teamId"))
		if err != nil {
			failService(c, err)
			return
		}
		ok(c, result)
	})
}
