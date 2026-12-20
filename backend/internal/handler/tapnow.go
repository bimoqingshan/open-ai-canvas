package handler

import (
	"net/http"
	"strings"
	"time"

	"yingce/backend/internal/service"

	"github.com/gin-gonic/gin"
)

func RegisterTapNowRoutes(r *gin.RouterGroup, svc *service.Service) {
	r.POST("/canvas-projects/:id/import/tapnow", func(c *gin.Context) {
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
		var req service.TapNowImportRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			fail(c, http.StatusBadRequest, err)
			return
		}
		result, err := svc.ImportTapNow(user.ID, c.Param("id"), strings.TrimSpace(req.ShareID))
		if err != nil {
			failService(c, err)
			return
		}
		ok(c, result)
	})
}
