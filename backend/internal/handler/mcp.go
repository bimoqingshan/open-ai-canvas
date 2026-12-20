package handler

import (
	"fmt"
	"net/http"
	"sync"
	"time"

	"yingce/backend/internal/service"

	"github.com/gin-gonic/gin"
)

var (
	exportSlotsMu sync.Mutex
	exportSlots   = make(map[string]int)
)

// acquireUserExportSlot caps concurrent multi-GB archive exports per user within the process.
func acquireUserExportSlot(c *gin.Context, key string, limit int) (func(), bool) {
	if limit <= 0 {
		limit = 2
	}
	exportSlotsMu.Lock()
	active := exportSlots[key]
	if active >= limit {
		exportSlotsMu.Unlock()
		failService(c, service.RateLimited(fmt.Sprintf("同时进行的导出任务已达上限（%d 个），请等待完成后重试", limit)))
		return nil, false
	}
	exportSlots[key] = active + 1
	exportSlotsMu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			exportSlotsMu.Lock()
			if next := exportSlots[key] - 1; next <= 0 {
				delete(exportSlots, key)
			} else {
				exportSlots[key] = next
			}
			exportSlotsMu.Unlock()
		})
	}, true
}

func RegisterMCPRoutes(api *gin.RouterGroup, svc *service.Service) {
	for _, scope := range []struct {
		path  string
		admin bool
	}{{"/agent/mcp", false}, {"/admin/mcp", true}} {
		group := api.Group(scope.path)
		admin := scope.admin
		group.GET("/catalog", func(c *gin.Context) {
			actor, err := currentUser(c, svc)
			if err != nil {
				failService(c, err)
				return
			}
			items, err := svc.MCPCatalog(actor, admin)
			if err != nil {
				failService(c, err)
				return
			}
			ok(c, gin.H{"items": items})
		})
		group.GET("/connections", func(c *gin.Context) {
			actor, err := currentUser(c, svc)
			if err != nil {
				failService(c, err)
				return
			}
			items, err := svc.MCPConnections(actor, admin)
			if err != nil {
				failService(c, err)
				return
			}
			ok(c, gin.H{"items": items})
		})
		save := func(c *gin.Context) {
			actor, err := currentUser(c, svc)
			if err != nil {
				failService(c, err)
				return
			}
			if !enforceServiceRateLimit(c, svc, "mcp-save:"+actor.ID, 15, time.Minute) {
				return
			}
			var input service.MCPConnectionInput
			if err := decodeAgentJSON(c, &input, 128<<10); err != nil {
				fail(c, http.StatusBadRequest, err)
				return
			}
			view, err := svc.SaveMCPConnection(actor, c.Param("id"), admin, input)
			if err != nil {
				failService(c, err)
				return
			}
			ok(c, view)
		}
		group.POST("/connections", save)
		group.PUT("/connections/:id", save)
		group.DELETE("/connections/:id", func(c *gin.Context) {
			actor, err := currentUser(c, svc)
			if err != nil {
				failService(c, err)
				return
			}
			if err := svc.DeleteMCPConnection(actor, c.Param("id"), admin); err != nil {
				failService(c, err)
				return
			}
			ok(c, gin.H{"deleted": true})
		})
		group.POST("/connections/:id/test", func(c *gin.Context) {
			actor, err := currentUser(c, svc)
			if err != nil {
				failService(c, err)
				return
			}
			if !enforceServiceRateLimit(c, svc, "mcp-test:"+actor.ID, 10, time.Minute) {
				return
			}
			view, err := svc.TestMCPConnection(c.Request.Context(), actor, c.Param("id"), admin)
			if err != nil {
				failService(c, err)
				return
			}
			ok(c, view)
		})
		if !admin {
			continue
		}
		saveTemplate := func(c *gin.Context) {
			actor, err := currentUser(c, svc)
			if err != nil {
				failService(c, err)
				return
			}
			var input service.MCPTemplateInput
			if err := decodeAgentJSON(c, &input, 64<<10); err != nil {
				fail(c, http.StatusBadRequest, err)
				return
			}
			view, err := svc.SaveMCPTemplate(actor, c.Param("id"), input)
			if err != nil {
				failService(c, err)
				return
			}
			ok(c, view)
		}
		group.POST("/catalog", saveTemplate)
		group.PUT("/catalog/:id", saveTemplate)
		group.DELETE("/catalog/:id", func(c *gin.Context) {
			actor, err := currentUser(c, svc)
			if err != nil {
				failService(c, err)
				return
			}
			if err := svc.DeleteMCPTemplate(actor, c.Param("id")); err != nil {
				failService(c, err)
				return
			}
			ok(c, gin.H{"deleted": true})
		})
	}
}
