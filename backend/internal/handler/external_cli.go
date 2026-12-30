package handler

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"yingce/backend/internal/kernel"
	"yingce/backend/internal/model"
	"yingce/backend/internal/service"

	"github.com/gin-gonic/gin"
)

const externalBundleCacheMaxEntries = 32

var externalBundleCache = struct {
	mu      sync.Mutex
	entries map[string][]byte
	order   []string
}{
	entries: make(map[string][]byte),
}

func cachedExternalSkillBundleZip(origin string, brand string) ([]byte, error) {
	key := origin + "\x00" + brand
	externalBundleCache.mu.Lock()
	if payload, ok := externalBundleCache.entries[key]; ok {
		externalBundleCache.mu.Unlock()
		return payload, nil
	}
	externalBundleCache.mu.Unlock()

	payload, err := buildExternalSkillBundleZip(origin, brand)
	if err != nil {
		return nil, err
	}

	externalBundleCache.mu.Lock()
	if _, exists := externalBundleCache.entries[key]; !exists {
		if len(externalBundleCache.order) >= externalBundleCacheMaxEntries {
			oldest := externalBundleCache.order[0]
			externalBundleCache.order = externalBundleCache.order[1:]
			delete(externalBundleCache.entries, oldest)
		}
		externalBundleCache.order = append(externalBundleCache.order, key)
	}
	externalBundleCache.entries[key] = payload
	externalBundleCache.mu.Unlock()
	return payload, nil
}

func RegisterExternalCLIRoutes(r *gin.RouterGroup, svc *service.Service) {
	group := r.Group("/linghua/cli")

	// 1. 可公开下载的 CLI 脚本、安装脚本与标准 Agent Skill 包（动态注入当前站点域名与品牌名）。
	downloads := group.Group("/download", func(c *gin.Context) {
		if !enforceServiceRateLimit(c, svc, "external-cli-download:"+c.ClientIP(), 120, time.Minute) {
			c.Abort()
			return
		}
		c.Next()
	})
	downloads.GET("/cli.mjs", func(c *gin.Context) {
		origin := requestOrigin(c)
		addVaryHeader(c, "Host")
		c.Header("Cache-Control", "private, no-store")
		c.Header("Content-Disposition", `attachment; filename="linghua.mjs"`)
		c.Data(http.StatusOK, "text/javascript; charset=utf-8", renderExternalCLIScript(origin))
	})
	downloads.GET("/install.sh", func(c *gin.Context) {
		origin := requestOrigin(c)
		brand := externalBrandName(svc)
		addVaryHeader(c, "Host")
		c.Header("Cache-Control", "private, no-store")
		c.Data(http.StatusOK, "text/x-shellscript; charset=utf-8", []byte(renderExternalInstallSh(origin, brand)))
	})
	downloads.GET("/install.ps1", func(c *gin.Context) {
		origin := requestOrigin(c)
		brand := externalBrandName(svc)
		addVaryHeader(c, "Host")
		c.Header("Cache-Control", "private, no-store")
		c.Data(http.StatusOK, "text/plain; charset=utf-8", []byte(renderExternalInstallPs1(origin, brand)))
	})
	downloads.GET("/skill.md", func(c *gin.Context) {
		origin := requestOrigin(c)
		brand := externalBrandName(svc)
		addVaryHeader(c, "Host")
		c.Header("Cache-Control", "private, no-store")
		if c.Query("download") == "1" {
			c.Header("Content-Disposition", `attachment; filename="SKILL.md"`)
		}
		c.Data(http.StatusOK, "text/markdown; charset=utf-8", []byte(renderExternalSkillMarkdown(origin, brand)))
	})
	downloads.GET("/api.md", func(c *gin.Context) {
		origin := requestOrigin(c)
		brand := externalBrandName(svc)
		addVaryHeader(c, "Host")
		c.Header("Cache-Control", "private, no-store")
		c.Data(http.StatusOK, "text/markdown; charset=utf-8", []byte(renderExternalAPIReference(origin, brand)))
	})
	downloads.GET("/skill-bundle.zip", func(c *gin.Context) {
		origin := requestOrigin(c)
		brand := externalBrandName(svc)
		payload, err := cachedExternalSkillBundleZip(origin, brand)
		if err != nil {
			failInternal(c, http.StatusInternalServerError, err)
			return
		}
		addVaryHeader(c, "Host")
		c.Header("Cache-Control", "private, no-store")
		c.Header("Content-Disposition", `attachment; filename="linghua-tv-skill.zip"`)
		c.Data(http.StatusOK, "application/zip", payload)
	})

	// 2. 个人接入密钥管理：严格要求浏览器登录态（Session Cookie），禁止使用 PAT 管理 PAT。
	group.GET("/tokens", func(c *gin.Context) {
		user, err := currentUser(c, svc)
		if err != nil {
			failService(c, err)
			return
		}
		items, err := svc.ListExternalAccessTokens(user)
		if err != nil {
			failService(c, err)
			return
		}
		ok(c, gin.H{"items": items})
	})
	group.POST("/tokens", func(c *gin.Context) {
		user, err := currentUser(c, svc)
		if err != nil {
			failService(c, err)
			return
		}
		if !enforceRateLimit(c, "external-cli-token-create:"+user.ID, 20, time.Hour) {
			return
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 16<<10)
		var req service.CreateExternalAccessTokenRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			fail(c, http.StatusBadRequest, errors.New("密钥创建请求格式错误"))
			return
		}
		result, err := svc.CreateExternalAccessToken(user, req)
		if err != nil {
			failService(c, err)
			return
		}
		ok(c, result)
	})
	group.POST("/tokens/:id/revoke", func(c *gin.Context) {
		user, err := currentUser(c, svc)
		if err != nil {
			failService(c, err)
			return
		}
		token, err := svc.RevokeExternalAccessToken(user, c.Param("id"))
		if err != nil {
			failService(c, err)
			return
		}
		ok(c, gin.H{"token": token})
	})
	group.DELETE("/tokens/:id", func(c *gin.Context) {
		user, err := currentUser(c, svc)
		if err != nil {
			failService(c, err)
			return
		}
		if err := svc.DeleteExternalAccessToken(user, c.Param("id")); err != nil {
			failService(c, err)
			return
		}
		ok(c, gin.H{"deleted": true})
	})

	// 3. 外部 Agent / CLI 业务接口：支持 Bearer PAT（按 scope 校验）与页面在线联调时的 Session Cookie。
	group.GET("/whoami", func(c *gin.Context) {
		user, token, err := currentExternalCLIActor(c, svc, service.ExternalScopeRead)
		if err != nil {
			failService(c, err)
			return
		}
		rawInclude := strings.TrimSpace(c.Query("includeModelCounts"))
		includeModelCounts := rawInclude != "0" && !strings.EqualFold(rawInclude, "false")
		result, err := svc.ExternalCLIWhoAmIWithOptions(user, token, requestOrigin(c), includeModelCounts)
		if err != nil {
			failService(c, err)
			return
		}
		ok(c, result)
	})

	group.GET("/models", func(c *gin.Context) {
		user, _, err := currentExternalCLIActor(c, svc, service.ExternalScopeRead)
		if err != nil {
			failService(c, err)
			return
		}
		result, err := svc.ExternalCLISearchModels(user, c.Query("type"), c.Query("q"), c.Query("channelId"))
		if err != nil {
			failService(c, err)
			return
		}
		ok(c, result)
	})

	group.GET("/models/:id", func(c *gin.Context) {
		user, _, err := currentExternalCLIActor(c, svc, service.ExternalScopeRead)
		if err != nil {
			failService(c, err)
			return
		}
		item, err := svc.ExternalCLIModel(user, c.Param("id"), c.Query("channelId"))
		if err != nil {
			failService(c, err)
			return
		}
		ok(c, gin.H{"model": item})
	})

	group.POST("/generate", func(c *gin.Context) {
		user, _, err := currentExternalCLIActor(c, svc, service.ExternalScopeGenerate)
		if err != nil {
			failService(c, err)
			return
		}
		policy, available := loadRuntimePolicy(c, svc)
		if !available || !enforceRateLimit(c, "tasks:"+user.ID, policy.Request.TaskCreatePerMinute, time.Minute) {
			return
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4<<20)
		var req service.ExternalCLIGenerateRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			fail(c, http.StatusBadRequest, errors.New("生成请求格式错误"))
			return
		}
		req.TraceID = TraceID(c)
		req.RequestID = RequestID(c)
		task, err := svc.ExternalCLIGenerate(user, req)
		if err != nil {
			failService(c, err)
			return
		}
		ok(c, gin.H{"task": task})
	})

	group.GET("/tasks", func(c *gin.Context) {
		user, _, err := currentExternalCLIActor(c, svc, service.ExternalScopeRead)
		if err != nil {
			failService(c, err)
			return
		}
		limit, err := parsePositiveQueryInt(c.Query("limit"), 20)
		if err != nil {
			fail(c, http.StatusBadRequest, err)
			return
		}
		items, err := svc.ExternalCLITasks(user, limit, c.Query("activeOnly") == "true", c.Query("projectId"))
		if err != nil {
			failService(c, err)
			return
		}
		ok(c, gin.H{"items": items})
	})

	group.GET("/tasks/:id", func(c *gin.Context) {
		user, _, err := currentExternalCLIActor(c, svc, service.ExternalScopeRead)
		if err != nil {
			failService(c, err)
			return
		}
		task, err := svc.ExternalCLITask(user, c.Param("id"))
		if err != nil {
			failService(c, err)
			return
		}
		ok(c, gin.H{"task": task})
	})

	group.POST("/tasks/:id/cancel", func(c *gin.Context) {
		user, _, err := currentExternalCLIActor(c, svc, service.ExternalScopeGenerate)
		if err != nil {
			failService(c, err)
			return
		}
		task, err := svc.CancelTask(c.Request.Context(), user.ID, c.Param("id"))
		if err != nil {
			failService(c, err)
			return
		}
		ok(c, gin.H{"task": task})
	})

	group.GET("/assets", func(c *gin.Context) {
		user, _, err := currentExternalCLIActor(c, svc, service.ExternalScopeRead)
		if err != nil {
			failService(c, err)
			return
		}
		page, pageSize, err := parsePaginationQuery(c, 20)
		if err != nil {
			fail(c, http.StatusBadRequest, err)
			return
		}
		result, err := svc.UserAssetsPage(user.ID, page, pageSize, service.UserAssetPageFilter{
			Kind:  c.Query("kind"),
			Query: c.Query("q"),
		})
		if err != nil {
			failService(c, err)
			return
		}
		ok(c, result)
	})

	group.POST("/assets/upload", func(c *gin.Context) {
		user, _, err := currentExternalCLIActor(c, svc, service.ExternalScopeAssets)
		if err != nil {
			failService(c, err)
			return
		}
		policy, available := loadRuntimePolicy(c, svc)
		if !available || !enforceRateLimit(c, "resources-upload:"+user.ID, policy.Request.ResourceUploadPerMinute, time.Minute) {
			return
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, (policy.Resource.ResourceUploadMB<<20)+(1<<20))
		file, err := c.FormFile("file")
		defer func() {
			if c.Request.MultipartForm != nil {
				_ = c.Request.MultipartForm.RemoveAll()
			}
		}()
		if err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				fail(c, http.StatusBadRequest, fmt.Errorf("单个上传文件必须小于 %dMB", policy.Resource.ResourceUploadMB))
				return
			}
			fail(c, http.StatusBadRequest, errors.New("请使用 multipart/form-data 上传 file 字段"))
			return
		}
		width, _ := strconv.Atoi(c.PostForm("width"))
		height, _ := strconv.Atoi(c.PostForm("height"))
		durationMs, _ := strconv.ParseInt(c.PostForm("durationMs"), 10, 64)
		resource, err := svc.UploadResource(user.ID, file, c.PostForm("kind"), width, height, durationMs, c.GetHeader("X-Idempotency-Key"))
		if err != nil {
			failService(c, err)
			return
		}
		ok(c, gin.H{"resource": resource})
	})

	group.GET("/resources", func(c *gin.Context) {
		user, _, err := currentExternalCLIActor(c, svc, service.ExternalScopeRead)
		if err != nil {
			failService(c, err)
			return
		}
		var query service.ExternalCLIResourceQuery
		if err := c.ShouldBindQuery(&query); err != nil {
			failService(c, service.BadAuthRequest("分页参数无效"))
			return
		}
		result, err := svc.ExternalCLIListResources(user, query)
		if err != nil {
			failService(c, err)
			return
		}
		ok(c, result)
	})

	group.GET("/resources/:id", func(c *gin.Context) {
		user, _, err := currentExternalCLIActor(c, svc, service.ExternalScopeRead)
		if err != nil {
			failService(c, err)
			return
		}
		result, err := svc.ExternalCLIGetResource(user, c.Param("id"))
		if err != nil {
			failService(c, err)
			return
		}
		ok(c, result)
	})

	group.GET("/resources/:id/file", func(c *gin.Context) {
		user, _, err := currentExternalCLIActor(c, svc, service.ExternalScopeRead)
		if err != nil {
			failService(c, err)
			return
		}
		delivery, err := svc.PrepareResourceDeliveryContext(c.Request.Context(), user.ID, c.Param("id"), resourceAccessOptions(c), c.GetHeader("Range"))
		if err != nil {
			failService(c, err)
			return
		}
		serveResourceDelivery(c, delivery, "private, no-cache", "")
	})

	group.GET("/canvases", func(c *gin.Context) {
		user, _, err := currentExternalCLIActor(c, svc, service.ExternalScopeCanvas)
		if err != nil {
			failService(c, err)
			return
		}
		var query service.ExternalCLICanvasQuery
		if err := c.ShouldBindQuery(&query); err != nil {
			failService(c, service.BadAuthRequest("分页参数无效"))
			return
		}
		result, err := svc.ExternalCLIListCanvases(user, query)
		if err != nil {
			failService(c, err)
			return
		}
		ok(c, result)
	})

	group.POST("/canvases", func(c *gin.Context) {
		user, _, err := currentExternalCLIActor(c, svc, service.ExternalScopeCanvas)
		if err != nil {
			failService(c, err)
			return
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4<<20)
		var req service.ExternalCLICreateCanvasRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			fail(c, http.StatusBadRequest, errors.New("创建画布请求格式错误"))
			return
		}
		result, err := svc.ExternalCLICreateCanvas(user, req)
		if err != nil {
			failService(c, err)
			return
		}
		ok(c, result)
	})

	group.GET("/canvases/:id", func(c *gin.Context) {
		user, _, err := currentExternalCLIActor(c, svc, service.ExternalScopeCanvas)
		if err != nil {
			failService(c, err)
			return
		}
		canvas, err := svc.ExternalCLIReadCanvas(user, c.Param("id"), c.Query("mode"), c.Query("nodeId"))
		if err != nil {
			failService(c, err)
			return
		}
		ok(c, gin.H{"canvas": canvas})
	})

	group.POST("/canvases/:id/batch", func(c *gin.Context) {
		user, _, err := currentExternalCLIActor(c, svc, service.ExternalScopeCanvas)
		if err != nil {
			failService(c, err)
			return
		}
		var req service.ExternalCLICanvasBatchRequest
		if err := decodeStrictJSON(c, &req, 4<<20); err != nil {
			failBind(c, err)
			return
		}
		result, err := svc.ExternalCLIBatchCanvas(user, c.Param("id"), req)
		if err != nil {
			failService(c, err)
			return
		}
		ok(c, result)
	})

	group.DELETE("/canvases/:id", func(c *gin.Context) {
		user, _, err := currentExternalCLIActor(c, svc, service.ExternalScopeCanvas)
		if err != nil {
			failService(c, err)
			return
		}
		if err := svc.DeleteUserCanvasProject(user.ID, c.Param("id")); err != nil {
			failService(c, err)
			return
		}
		ok(c, gin.H{"deleted": true})
	})

	group.POST("/canvases/:id/nodes", func(c *gin.Context) {
		user, _, err := currentExternalCLIActor(c, svc, service.ExternalScopeCanvas)
		if err != nil {
			failService(c, err)
			return
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 2<<20)
		var req service.ExternalCLICanvasNodeInput
		if err := c.ShouldBindJSON(&req); err != nil {
			fail(c, http.StatusBadRequest, errors.New("创建画布节点请求格式错误"))
			return
		}
		result, err := svc.ExternalCLIAddCanvasNode(user, c.Param("id"), req)
		if err != nil {
			failService(c, err)
			return
		}
		ok(c, result)
	})

	group.PATCH("/canvases/:id/nodes/:nodeId", func(c *gin.Context) {
		user, _, err := currentExternalCLIActor(c, svc, service.ExternalScopeCanvas)
		if err != nil {
			failService(c, err)
			return
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 2<<20)
		var req service.ExternalCLIUpdateCanvasNodeRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			fail(c, http.StatusBadRequest, errors.New("编辑画布节点请求格式错误"))
			return
		}
		result, err := svc.ExternalCLIUpdateCanvasNode(user, c.Param("id"), c.Param("nodeId"), req)
		if err != nil {
			failService(c, err)
			return
		}
		ok(c, result)
	})

	group.DELETE("/canvases/:id/nodes/:nodeId", func(c *gin.Context) {
		user, _, err := currentExternalCLIActor(c, svc, service.ExternalScopeCanvas)
		if err != nil {
			failService(c, err)
			return
		}
		result, err := svc.ExternalCLIDeleteCanvasNode(user, c.Param("id"), c.Param("nodeId"))
		if err != nil {
			failService(c, err)
			return
		}
		ok(c, result)
	})

	group.POST("/canvases/:id/connections", func(c *gin.Context) {
		user, _, err := currentExternalCLIActor(c, svc, service.ExternalScopeCanvas)
		if err != nil {
			failService(c, err)
			return
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10)
		var req service.ExternalCLICanvasConnectionInput
		if err := c.ShouldBindJSON(&req); err != nil {
			fail(c, http.StatusBadRequest, errors.New("创建画布连线请求格式错误"))
			return
		}
		result, err := svc.ExternalCLIAddCanvasConnection(user, c.Param("id"), req)
		if err != nil {
			failService(c, err)
			return
		}
		ok(c, result)
	})

	group.DELETE("/canvases/:id/connections/:connectionId", func(c *gin.Context) {
		user, _, err := currentExternalCLIActor(c, svc, service.ExternalScopeCanvas)
		if err != nil {
			failService(c, err)
			return
		}
		result, err := svc.ExternalCLIDeleteCanvasConnection(user, c.Param("id"), c.Param("connectionId"))
		if err != nil {
			failService(c, err)
			return
		}
		ok(c, result)
	})

	// 短剧项目操作（复用短剧核心服务与 FeatureShortDrama 开关）
	dramaGroup := group.Group("/dramas")
	dramaExternal := func(bodyLimit int64, fn func(c *gin.Context, user *model.User) (any, error)) gin.HandlerFunc {
		return func(c *gin.Context) {
			user, _, err := currentExternalCLIActor(c, svc, service.ExternalScopeDrama)
			if err != nil {
				failService(c, err)
				return
			}
			if err := svc.RequireFeature(service.FeatureShortDrama); err != nil {
				failService(c, err)
				return
			}
			if bodyLimit > 0 {
				c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, bodyLimit)
			}
			data, err := fn(c, user)
			if err != nil {
				failService(c, err)
				return
			}
			ok(c, data)
		}
	}
	dramaGroup.GET("", dramaExternal(0, func(c *gin.Context, user *model.User) (any, error) {
		page, pageSize, err := parsePaginationQuery(c, 20)
		if err != nil {
			return nil, service.BadAuthRequest("分页参数无效")
		}
		return svc.ListDramas(user.ID, service.DramaListRequest{
			Page:     page,
			PageSize: pageSize,
			Query:    c.Query("q"),
			Status:   c.Query("status"),
		})
	}))
	dramaGroup.POST("", dramaExternal(16<<20, func(c *gin.Context, user *model.User) (any, error) {
		var req service.ExternalCLICreateDramaRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			return nil, service.BadAuthRequest("创建短剧请求格式错误")
		}
		return svc.ExternalCLICreateDrama(user, req)
	}))
	dramaGroup.GET("/:id", dramaExternal(0, func(c *gin.Context, user *model.User) (any, error) {
		return svc.DramaSummary(user.ID, c.Param("id"))
	}))
	dramaGroup.PATCH("/:id/settings", dramaExternal(64<<10, func(c *gin.Context, user *model.User) (any, error) {
		var req service.UpdateDramaSettingsRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			return nil, service.BadAuthRequest("更新短剧设置请求格式错误")
		}
		return svc.UpdateDramaSettings(user.ID, c.Param("id"), req)
	}))
	dramaGroup.POST("/:id/start", dramaExternal(0, func(c *gin.Context, user *model.User) (any, error) {
		return svc.SetDramaRunning(user.ID, c.Param("id"), true)
	}))
	dramaGroup.POST("/:id/pause", dramaExternal(0, func(c *gin.Context, user *model.User) (any, error) {
		return svc.SetDramaRunning(user.ID, c.Param("id"), false)
	}))
	dramaGroup.POST("/:id/retry-failed", dramaExternal(16<<10, func(c *gin.Context, user *model.User) (any, error) {
		scope := strings.TrimSpace(c.Query("scope"))
		if scope == "" {
			var body struct {
				Scope string `json:"scope"`
			}
			_ = c.ShouldBindJSON(&body)
			scope = strings.TrimSpace(body.Scope)
		}
		if scope == "" {
			scope = "all"
		}
		return svc.RetryFailedDrama(user.ID, c.Param("id"), scope)
	}))
	dramaGroup.DELETE("/:id", dramaExternal(0, func(c *gin.Context, user *model.User) (any, error) {
		return gin.H{"deleted": true}, svc.DeleteDrama(user.ID, c.Param("id"))
	}))
	dramaGroup.GET("/:id/jobs", dramaExternal(0, func(c *gin.Context, user *model.User) (any, error) {
		limit, err := parsePositiveQueryInt(c.Query("limit"), 40)
		if err != nil {
			return nil, service.BadAuthRequest("数量无效")
		}
		jobs, err := svc.DramaJobs(user.ID, c.Param("id"), limit)
		return gin.H{"jobs": jobs}, err
	}))
	dramaGroup.POST("/:id/episodes", dramaExternal(1<<20, func(c *gin.Context, user *model.User) (any, error) {
		var req service.AddDramaEpisodeRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			return nil, service.BadAuthRequest("新增剧集请求格式错误")
		}
		return svc.AddDramaEpisode(user.ID, c.Param("id"), req)
	}))
	dramaGroup.GET("/:id/episodes/:episodeId", dramaExternal(0, func(c *gin.Context, user *model.User) (any, error) {
		return svc.ExternalCLIDramaEpisodeDetail(user.ID, c.Param("id"), c.Param("episodeId"))
	}))
	dramaGroup.PATCH("/:id/episodes/:episodeId", dramaExternal(16<<10, func(c *gin.Context, user *model.User) (any, error) {
		var req service.UpdateDramaEpisodeRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			return nil, service.BadAuthRequest("修改剧集请求格式错误")
		}
		episode, err := svc.UpdateDramaEpisode(user.ID, c.Param("id"), c.Param("episodeId"), req)
		return gin.H{"episode": episode}, err
	}))
	dramaGroup.POST("/:id/episodes/:episodeId/approve", dramaExternal(4<<10, func(c *gin.Context, user *model.User) (any, error) {
		var req service.ApproveDramaEpisodeRequest
		if c.Request.ContentLength != 0 {
			if err := c.ShouldBindJSON(&req); err != nil {
				return nil, service.BadAuthRequest("审批请求格式错误")
			}
		}
		return svc.ApproveDramaEpisode(user.ID, c.Param("id"), c.Param("episodeId"), req)
	}))
	dramaGroup.POST("/:id/episodes/:episodeId/rewrite", dramaExternal(16<<10, func(c *gin.Context, user *model.User) (any, error) {
		var req service.RewriteDramaEpisodeRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			return nil, service.BadAuthRequest("改写请求格式错误")
		}
		return svc.RewriteDramaEpisode(user.ID, c.Param("id"), c.Param("episodeId"), req)
	}))
	dramaGroup.POST("/:id/episodes/:episodeId/shots", dramaExternal(0, func(c *gin.Context, user *model.User) (any, error) {
		shot, err := svc.InsertFirstDramaShot(user.ID, c.Param("id"), c.Param("episodeId"))
		return gin.H{"shot": shot}, err
	}))
	dramaGroup.PATCH("/:id/shots/:shotId", dramaExternal(64<<10, func(c *gin.Context, user *model.User) (any, error) {
		var req service.UpdateDramaShotRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			return nil, service.BadAuthRequest("编辑镜头请求格式错误")
		}
		shot, err := svc.UpdateDramaShot(user.ID, c.Param("id"), c.Param("shotId"), req)
		return gin.H{"shot": shot}, err
	}))
	dramaGroup.DELETE("/:id/shots/:shotId", dramaExternal(0, func(c *gin.Context, user *model.User) (any, error) {
		return gin.H{"deleted": true}, svc.DeleteDramaShot(user.ID, c.Param("id"), c.Param("shotId"))
	}))
	dramaGroup.GET("/:id/cast", dramaExternal(0, func(c *gin.Context, user *model.User) (any, error) {
		cast, err := svc.ExternalCLIDramaCasts(user.ID, c.Param("id"), c.Query("kind"))
		return gin.H{"cast": cast}, err
	}))
	dramaGroup.POST("/:id/cast", dramaExternal(128<<10, func(c *gin.Context, user *model.User) (any, error) {
		var req service.CreateDramaCastRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			return nil, service.BadAuthRequest("创建角色/场景设定请求格式错误")
		}
		cast, err := svc.CreateDramaCast(user.ID, c.Param("id"), req)
		return gin.H{"cast": cast}, err
	}))
	dramaGroup.PATCH("/:id/cast/:castId", dramaExternal(128<<10, func(c *gin.Context, user *model.User) (any, error) {
		var req service.UpdateDramaCastRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			return nil, service.BadAuthRequest("更新角色/场景设定请求格式错误")
		}
		cast, err := svc.UpdateDramaCast(user.ID, c.Param("id"), c.Param("castId"), req)
		return gin.H{"cast": cast}, err
	}))
	dramaGroup.PUT("/:id/cast/:castId/image", dramaExternal(4<<10, func(c *gin.Context, user *model.User) (any, error) {
		var req service.SetDramaCastImageRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			return nil, service.BadAuthRequest("绑定设定参考图请求格式错误")
		}
		return svc.SetDramaCastImage(user.ID, c.Param("id"), c.Param("castId"), req)
	}))

	group.GET("/skills", func(c *gin.Context) {
		user, _, err := currentExternalCLIActor(c, svc, service.ExternalScopeSkills)
		if err != nil {
			failService(c, err)
			return
		}
		page, pageSize, err := parsePaginationQuery(c, 20)
		if err != nil {
			fail(c, http.StatusBadRequest, err)
			return
		}
		result, err := svc.Skills(user.ID, service.SkillListRequest{
			Page:     page,
			PageSize: pageSize,
			Scope:    c.DefaultQuery("scope", "public"),
			Search:   c.Query("search"),
			Tag:      c.Query("tag"),
			Sort:     c.DefaultQuery("sort", "popular"),
		})
		if err != nil {
			failService(c, err)
			return
		}
		ok(c, result)
	})

	group.GET("/skills/:id", func(c *gin.Context) {
		user, _, err := currentExternalCLIActor(c, svc, service.ExternalScopeSkills)
		if err != nil {
			failService(c, err)
			return
		}
		detail, err := svc.ExternalCLISkillDetail(user, c.Param("id"))
		if err != nil {
			failService(c, err)
			return
		}
		ok(c, detail)
	})

	group.GET("/skills/:id/bundle", func(c *gin.Context) {
		user, _, err := currentExternalCLIActor(c, svc, service.ExternalScopeSkills)
		if err != nil {
			failService(c, err)
			return
		}
		bundle, err := svc.SkillPackageBundle(user.ID, c.Param("id"))
		if err != nil {
			failService(c, err)
			return
		}
		c.Header("Cache-Control", "private, no-store")
		ok(c, gin.H{"bundle": bundle})
	})
}

func extractExternalBearerToken(c *gin.Context) string {
	authHeader := strings.TrimSpace(c.GetHeader("Authorization"))
	if len(authHeader) > 7 && strings.EqualFold(authHeader[:7], "Bearer ") {
		return strings.TrimSpace(authHeader[7:])
	}
	return strings.TrimSpace(c.GetHeader("X-Linghua-Token"))
}

func currentExternalCLIActor(c *gin.Context, svc *service.Service, requiredScope string) (*model.User, *service.ExternalAccessTokenView, error) {
	var user *model.User
	var token *service.ExternalAccessTokenView
	var err error
	if rawToken := extractExternalBearerToken(c); rawToken != "" {
		if svc != nil {
			allowed, rlErr := svc.AllowRequest(c.Request.Context(), "external-pat-ip:"+c.ClientIP(), 240, time.Minute)
			if rlErr != nil {
				return nil, nil, kernel.NewAppError(http.StatusServiceUnavailable, "请求协调服务暂时不可用")
			}
			if !allowed {
				return nil, nil, kernel.NewAppError(http.StatusTooManyRequests, "请求过于频繁，请稍后重试")
			}
		}
		user, token, err = svc.AuthenticateExternalAccessToken(rawToken, c.ClientIP())
		if err != nil {
			return nil, nil, err
		}
		if requiredScope != "" && !token.HasScope(requiredScope) {
			return nil, nil, service.Forbidden(fmt.Sprintf("当前接入密钥缺少 %s 权限，请在网页端重新创建包含该权限的密钥", requiredScope))
		}
	} else {
		user, err = currentUser(c, svc)
		if err != nil {
			return nil, nil, err
		}
	}
	if externalCLIRequiresWritableStorage(c.Request.Method, c.FullPath()) {
		if writeErr := svc.RequireStorageWritable(user.ID); writeErr != nil {
			return nil, nil, writeErr
		}
	}
	return user, token, nil
}

func externalCLIRequiresWritableStorage(method, fullPath string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodDelete:
		return false
	}
	route := strings.TrimPrefix(fullPath, "/api")
	// Streamable HTTP MCP 所有 JSON-RPC（含 initialize、tools/list、只读工具与取消/暂停）均走 POST /linghua/mcp，
	// 写权限由 dispatchExternalMCPTool 按 isExternalMCPWriteTool 精细校验，此处不得一刀切拦截。
	if route == "/linghua/mcp" || strings.HasSuffix(route, "/cancel") || strings.HasSuffix(route, "/pause") {
		return false
	}
	return true
}

func externalBrandName(svc *service.Service) string {
	if svc != nil {
		if appearance, err := svc.Appearance(); err == nil && appearance != nil && strings.TrimSpace(appearance.BrandName) != "" {
			return strings.TrimSpace(appearance.BrandName)
		}
	}
	return "LingHuaTV"
}
