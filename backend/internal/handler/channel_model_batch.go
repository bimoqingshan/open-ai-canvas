package handler

import (
	"github.com/gin-gonic/gin"
	"yingce/backend/internal/service"
)

func registerChannelModelBatchRoutes(r *gin.RouterGroup, svc *service.Service) {
	handle := func(c *gin.Context) {
		user, err := currentUser(c, svc)
		if err == nil {
			err = svc.RequireAdmin(user)
		}
		if err != nil {
			failService(c, err)
			return
		}
		var req struct {
			Models []service.BatchChannelModelUpdate `json:"models"`
		}
		if !bindStrictFinanceJSON(c, &req, 2<<20) {
			return
		}
		var updated int
		if id := c.Param("id"); id != "" {
			updated, err = svc.BatchUpdateAdminChannelModels(user, id, req.Models)
		} else {
			updated, err = svc.BatchUpdateAdminAllChannelModels(user, req.Models)
		}
		if err != nil {
			failService(c, err)
			return
		}
		ok(c, gin.H{"updated": updated})
	}
	r.POST("/admin/channels/:id/models/batch-update", handle)
	r.POST("/admin/channel-models/batch-update", handle)
}
