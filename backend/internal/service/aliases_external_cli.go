package service

import "yingce/backend/internal/app"

const (
	ExternalScopeRead     = app.ExternalScopeRead
	ExternalScopeGenerate = app.ExternalScopeGenerate
	ExternalScopeAssets   = app.ExternalScopeAssets
	ExternalScopeCanvas   = app.ExternalScopeCanvas
	ExternalScopeDrama    = app.ExternalScopeDrama
	ExternalScopeSkills   = app.ExternalScopeSkills
)

type (
	ExternalAccessTokenView            = app.ExternalAccessTokenView
	CreateExternalAccessTokenRequest   = app.CreateExternalAccessTokenRequest
	CreateExternalAccessTokenResult    = app.CreateExternalAccessTokenResult
	ExternalCLIWhoAmIResponse          = app.ExternalCLIWhoAmIResponse
	ExternalCLIModelsResponse          = app.ExternalCLIModelsResponse
	ExternalCLIGenerateRequest         = app.ExternalCLIGenerateRequest
	ExternalCLITaskView                = app.ExternalCLITaskView
	ExternalCLICanvasSummary           = app.ExternalCLICanvasSummary
	ExternalCLICanvasQuery             = app.ExternalCLICanvasQuery
	ExternalCLIResourceQuery           = app.ExternalCLIResourceQuery
	ExternalCLICanvasDetail            = app.ExternalCLICanvasDetail
	ExternalCLICanvasBatchRequest      = app.ExternalCLICanvasBatchRequest
	ExternalCLICanvasNodeInput         = app.ExternalCLICanvasNodeInput
	ExternalCLICanvasConnectionInput   = app.ExternalCLICanvasConnectionInput
	ExternalCLICreateCanvasRequest     = app.ExternalCLICreateCanvasRequest
	ExternalCLIUpdateCanvasNodeRequest = app.ExternalCLIUpdateCanvasNodeRequest
	ExternalCLICanvasMutationResult    = app.ExternalCLICanvasMutationResult
	ExternalCLICreateDramaRequest      = app.ExternalCLICreateDramaRequest
	ExternalCLISkillDetail             = app.ExternalCLISkillDetail
)
