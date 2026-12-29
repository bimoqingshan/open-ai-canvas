package handler

import (
	"errors"
	"net/http"
	"os"
	"strings"
	"time"

	"yingce/backend/internal/service"

	"github.com/gin-gonic/gin"
)

// RegisterCanvasAPI 注册当前公开 HTTP API。main 把它挂在 /api。前后端一起发布，不做路径版本前缀。
func RegisterCanvasAPI(api *gin.RouterGroup, svc *service.Service) {
	// 必须先于所有业务路由挂载；Gin 只把中间件应用到之后注册的路由。
	api.Use(DefaultRequestBodyLimitMiddleware(2 << 20))
	api.Use(StorageReadOnlyGuard(svc))
	api.Use(AdminRouteGuard(svc))
	RegisterOpenAPIRoutes(api)
	RegisterAuthRoutes(api, svc)
	RegisterAppearanceRoutes(api, svc)
	RegisterHomeCarouselRoutes(api, svc)
	RegisterNavigationMenuRoutes(api, svc)
	RegisterCommunityRoutes(api, svc)
	RegisterAcademyRoutes(api, svc)
	RegisterExternalCLIRoutes(api, svc)
	RegisterExternalMCPRoutes(api, svc)
	RegisterFeatureAvailabilityRoutes(api, svc)
	RegisterAgentRoutes(api, svc)
	RegisterAgentMemoryRoutes(api, svc)
	RegisterMCPRoutes(api, svc)
	RegisterResponseInterceptionRoutes(api, svc)
	RegisterAdminRoutes(api, svc)
	RegisterOfficialAssetRoutes(api, svc)
	RegisterOfficialAssetRecommendationRoutes(api, svc)
	RegisterAgentLessonAdminRoutes(api, svc)
	RegisterAdminAnalyticsRoutes(api, svc)
	RegisterSiteTrafficRoutes(api, svc)
	RegisterAdminStorageRoutes(api, svc)
	RegisterAdminUpdateRoutes(api, svc)
	RegisterAdminDatabaseBackupRoutes(api, svc)
	RegisterAdminSystemPerformanceRoutes(api, svc)
	RegisterAnnouncementRoutes(api, svc)
	RegisterFinanceRoutes(api, svc)
	RegisterCreationRoutes(api, svc)
	RegisterPaymentRoutes(api, svc)
	RegisterReferralRoutes(api, svc)
	RegisterTeamWorkspaceRoutes(api, svc)
	RegisterLibTVRoutes(api, svc)
	RegisterTapNowRoutes(api, svc)
	RegisterJimengRoutes(api, svc)
	RegisterChannelModelRoutes(api, svc)
	RegisterAudioTranscriptionRoutes(api, svc)
	RegisterLogicalModelRoutes(api, svc)
	RegisterModelCatalogRoutes(api, svc)
	RegisterSystemProxyRoutes(api, svc)
	RegisterCustomRelayRoutes(api, svc)
	RegisterTaskRoutes(api, svc)
	RegisterWorkbenchRoutes(api, svc)
	RegisterEcommerceRoutes(api, svc)
	RegisterEcommerceAgentRoutes(api, svc)
	RegisterRunningHubRoutes(api, svc)
	RegisterSkillRoutes(api, svc)
	RegisterAdminSkillRoutes(api, svc)
	RegisterToolRoutes(api, svc)
	RegisterPoseLibraryRoutes(api, svc)
	RegisterInspirationFeedRoutes(api, svc)
	RegisterDiscoverCanvasRoutes(api, svc)
	RegisterUserDataRoutes(api, svc)
	RegisterCanvasRealtimeRoutes(api, svc)
	RegisterChunkedUploadRoutes(api, svc)
	RegisterDiagnosticsRoutes(api, svc)
	RegisterPluginRoutes(api, svc)
	RegisterLibraryRoutes(api, svc)
	RegisterFeedbackRoutes(api, svc)
	RegisterFeishuFeedbackRoutes(api, svc)
	RegisterStorageGrantRoutes(api, svc)
	RegisterArkPortraitRoutes(api, svc)
	projectAPI := api.Group("")
	projectAPI.Use(RequireFeature(svc, service.FeatureShortDrama))
	RegisterProjectRoutes(projectAPI, svc)
	RegisterCanvasShareRoutes(api, svc)
}

func RegisterOpenAPIRoutes(api *gin.RouterGroup) {
	api.GET("/openapi.yaml", func(c *gin.Context) {
		if raw := strings.TrimSpace(os.Getenv("CANVAS_EXPOSE_OPENAPI")); strings.EqualFold(raw, "false") || raw == "0" {
			fail(c, http.StatusNotFound, errors.New("接口文档未公开"))
			return
		}
		c.Header("Cache-Control", "no-store")
		c.Header("X-Robots-Tag", "noindex, nofollow")
		c.Data(http.StatusOK, "application/yaml; charset=utf-8", openAPISpec)
	})
}

const defaultJSONBodyLimit = 2 << 20
const defaultAdminJSONBodyLimit = 16 << 20

// DefaultRequestBodyLimitMiddleware caps request bodies on standard endpoints
// unless the route itself enforces a larger/upload payload cap.
func DefaultRequestBodyLimitMiddleware(defaultLimit int64) gin.HandlerFunc {
	if defaultLimit <= 0 {
		defaultLimit = defaultJSONBodyLimit
	}
	return func(c *gin.Context) {
		switch c.Request.Method {
		case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
			fullPath := c.FullPath()
			if fullPath == "" {
				c.Next()
				return
			}
			route := strings.TrimPrefix(fullPath, "/api")
			if strings.HasPrefix(route, "/admin/") || isLargeBodyHandlerRoute(c.Request.Method, route) {
				c.Next()
				return
			}
			c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, defaultLimit)
			rc := http.NewResponseController(c.Writer)
			_ = rc.SetReadDeadline(time.Now().Add(30 * time.Second))
			defer func() { _ = rc.SetReadDeadline(time.Time{}) }()
		}
		c.Next()
	}
}

func isLargeBodyHandlerRoute(method string, route string) bool {
	switch {
	case method == http.MethodPost && route == "/plugins",
		method == http.MethodPost && route == "/plugins/eagle/items",
		method == http.MethodPost && route == "/projects/:id/units/import",
		method == http.MethodPost && route == "/creation-runs/:id/canvas-commit",
		method == http.MethodPut && route == "/assets/:id":
		return true
	}
	for _, prefix := range []string{
		"/resources",
		"/teams/",
		"/canvas-projects",
		"/canvas-transfer",
		"/ai/",
		"/tasks",
		"/agent",
		"/workbench",
		"/dramas",
		"/ecommerce",
		"/pose-library",
		"/appearance",
		"/skills",
		"/style-profiles",
		"/auth/profile/avatar",
		"/feedbacks/attachments",
		"/linghua/cli/assets/upload",
		"/linghua/cli/generate",
		"/linghua/cli/canvases",
		"/linghua/cli/dramas",
		"/diagnostics",
		"/linghua/mcp",
	} {
		if strings.HasPrefix(route, prefix) {
			return true
		}
	}
	return false
}

func isAdminUploadRoute(route string) bool {
	switch route {
	case "/admin/ecommerce/skills/install",
		"/admin/settings/appearance/assets/:slot",
		"/admin/settings/appearance/live2d",
		"/admin/settings/appearance/avatar-bundles",
		"/admin/announcement-images",
		"/admin/pose-library/import",
		"/admin/pose-library/items",
		"/admin/skills/:id/files":
		return true
	default:
		return false
	}
}

// AdminRouteGuard enforces administrator authentication before any /admin/* handler
// decodes a request body (except the unauthenticated LibTV OAuth callback), and
// applies a default 16 MiB cap to non-upload admin requests so an ordinary user
// or spoofed Content-Type cannot bypass body limits via large JSON bodies.
func AdminRouteGuard(svc *service.Service) gin.HandlerFunc {
	return func(c *gin.Context) {
		route := strings.TrimPrefix(c.FullPath(), "/api")
		if !strings.HasPrefix(route, "/admin/") || route == "/admin/settings/libtv/oauth/callback" {
			c.Next()
			return
		}
		user, err := currentUser(c, svc)
		if err != nil {
			failService(c, err)
			c.Abort()
			return
		}
		if err := svc.RequireAdmin(user); err != nil {
			failService(c, err)
			c.Abort()
			return
		}
		switch c.Request.Method {
		case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
			if !isAdminUploadRoute(route) {
				c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, defaultAdminJSONBodyLimit)
			}
		}
		c.Next()
	}
}
