package handler

import (
	"github.com/gin-gonic/gin"
	"yingce/backend/internal/service"
)

func handleChannelModelBatchProtocol(c *gin.Context, svc *service.Service) {
	user, err := currentUser(c, svc)
	if err == nil {
		err = svc.RequireAdmin(user)
	}
	if err != nil {
		failService(c, err)
		return
	}
	var req service.ChannelModelBatchProtocolRequest
	if !bindStrictFinanceJSON(c, &req, 32<<10) {
		return
	}
	var updated int
	id := c.Param("id")
	switch {
	case req.Groups != nil && id != "":
		updated, err = svc.UpdateAdminChannelModelsProtocolGroups(user, id, req.Groups)
	case req.Groups != nil:
		updated, err = svc.UpdateAdminAllChannelModelsProtocolGroups(user, req.Groups)
	case id != "":
		updated, err = svc.UpdateAdminChannelModelsProtocol(user, id, req.ModelIDs, req.Protocol)
	default:
		updated, err = svc.UpdateAdminAllChannelModelsProtocol(user, req.ModelIDs, req.Protocol)
	}
	if err != nil {
		failService(c, err)
		return
	}
	ok(c, gin.H{"updated": updated})
}
