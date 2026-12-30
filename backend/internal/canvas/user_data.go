package canvas

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
	canvasdoc "yingce/backend/internal/canvas/document"
	"yingce/backend/internal/kernel"

	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"

	"gorm.io/gorm"
)

type AssetsSyncRequest struct {
	Assets []json.RawMessage `json:"assets"`
}

type UserDataSummary struct {
	ID               string           `json:"id"`
	FolderID         string           `json:"folderId,omitempty"`
	Kind             string           `json:"kind,omitempty"`
	Category         string           `json:"category,omitempty"`
	Status           string           `json:"status,omitempty"`
	Title            string           `json:"title"`
	CreatedAt        time.Time        `json:"createdAt"`
	UpdatedAt        time.Time        `json:"updatedAt"`
	Revision         int64            `json:"revision,omitempty"`
	CleanLinearWrite bool             `json:"cleanLinearWrite,omitempty"`
	SaveAudit        *CanvasSaveAudit `json:"-"`
}

type CanvasSaveAudit struct {
	NodesBefore int
	NodesAfter  int
}

func canvasNodeCount(payload string) int {
	var document struct {
		Nodes []json.RawMessage `json:"nodes"`
	}
	_ = json.Unmarshal([]byte(payload), &document)
	return len(document.Nodes)
}

type UserDataSnapshot struct {
	Assets   []json.RawMessage `json:"assets"`
	Projects []json.RawMessage `json:"projects"`
}

func (s *Service) UserDataSnapshot(userID string) (UserDataSnapshot, error) {
	assets, err := s.UserAssets(userID)
	if err != nil {
		return UserDataSnapshot{}, err
	}
	projects, err := s.UserCanvasProjects(userID)
	if err != nil {
		return UserDataSnapshot{}, err
	}
	return UserDataSnapshot{Assets: assets, Projects: projects}, nil
}

const snapshotByteLimit = 256 << 20

type snapshotWriter struct {
	out       io.Writer
	remaining int
}

func (w *snapshotWriter) Write(p []byte) (int, error) {
	if len(p) > w.remaining {
		return 0, kernel.NewAppError(http.StatusRequestEntityTooLarge, "快照超过 256 MiB，请分页读取")
	}
	n, err := w.out.Write(p)
	w.remaining -= n
	return n, err
}

// StreamUserDataSnapshot 以分批读取方式流式写出用户全部素材与画布 JSON，
// 避免一次把数百 MB payload_json 全部装入切片后再整体序列化造成双倍堆内存峰值。
func (s *Service) StreamUserDataSnapshot(ctx context.Context, w io.Writer, userID string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	repo := s.repo.WithContext(ctx)
	usage, err := repo.UserStructuredStorageUsage(userID)
	if err != nil {
		return err
	}
	if usage.CanvasBytes+usage.AssetBytes > snapshotByteLimit {
		return kernel.NewAppError(http.StatusRequestEntityTooLarge, "快照超过 256 MiB，请分页读取")
	}
	w = &snapshotWriter{w, snapshotByteLimit}
	if _, err := io.WriteString(w, `{"code":0,"data":{"assets":[`); err != nil {
		return err
	}
	firstAsset := true
	if err := repo.ForEachAsset(userID, 32, func(asset model.Asset) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		payload := ClientAssetPayload(asset)
		if len(payload) == 0 {
			return nil
		}
		if !firstAsset {
			if _, err := io.WriteString(w, ","); err != nil {
				return err
			}
		}
		firstAsset = false
		_, err := w.Write(payload)
		return err
	}); err != nil {
		return err
	}
	if _, err := io.WriteString(w, `],"projects":[`); err != nil {
		return err
	}
	firstProject := true
	if err := repo.ForEachCanvasProject(userID, 16, func(project model.CanvasProject) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if strings.TrimSpace(project.PayloadJSON) == "" {
			return nil
		}
		payload, err := canvasProjectPayload(project)
		if err != nil {
			return err
		}
		if !firstProject {
			if _, err := io.WriteString(w, ","); err != nil {
				return err
			}
		}
		firstProject = false
		_, err = w.Write(payload)
		return err
	}); err != nil {
		return err
	}
	_, err = io.WriteString(w, `]},"msg":"ok"}`)
	return err
}

func (s *Service) UserAssetSummaries(userID, after string, limit int) ([]UserDataSummary, error) {
	assets, err := s.repo.AssetSummaries(userID, after, limit)
	if err != nil {
		return nil, err
	}
	result := make([]UserDataSummary, 0, len(assets))
	for _, asset := range assets {
		result = append(result, UserDataSummary{ID: asset.ID, FolderID: asset.FolderID, Kind: asset.Kind, Category: string(asset.Category), Status: string(asset.Status), Title: asset.Title, CreatedAt: asset.CreatedAt, UpdatedAt: asset.UpdatedAt})
	}
	return result, nil
}

func (s *Service) UserAsset(userID string, id string) (json.RawMessage, error) {
	asset, err := s.repo.AssetForUser(userID, id)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, kernel.WrapAppError(kernel.CodeNotFound, "素材不存在", err)
	}
	if err != nil {
		return nil, err
	}
	return ClientAssetPayload(*asset), nil
}

func (s *Service) UpsertUserAsset(userID string, raw json.RawMessage) (UserDataSummary, error) {
	return s.UpsertAssetAs(userID, raw, userID, true)
}

func (s *Service) UpsertAssetAs(userID string, raw json.RawMessage, actorID string, manageAll bool) (UserDataSummary, error) {
	asset, err := AssetFromJSON(userID, raw)
	if err != nil {
		return UserDataSummary{}, err
	}
	err = s.host.WithStorageLock(userID, func() error {
		asset.CreatedBy = actorID
		if asset.FolderID != "" {
			if _, err := s.repo.AssetFolderForUser(userID, asset.FolderID); err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return kernel.BadAuthRequest("素材分类不存在")
				}
				return err
			}
		}
		existing, existingErr := s.repo.AssetForUser(userID, asset.ID)
		if existingErr != nil && !errors.Is(existingErr, gorm.ErrRecordNotFound) {
			return existingErr
		}
		if !manageAll && existing != nil && existing.CreatedBy != actorID && (existing.Status == model.AssetVersionStatusArchived) != (asset.Status == model.AssetVersionStatusArchived) {
			return kernel.Forbidden("仅素材贡献者或空间所有者可以归档和恢复此素材")
		}
		// 方舟认证分类只由服务端写入认证结果时设置；客户端只能保留已在该分类的素材。
		if asset.Category == model.AssetCategoryArk && (existing == nil || existing.Category != model.AssetCategoryArk) {
			return kernel.BadAuthRequest("方舟认证分类由认证结果自动设置，不能手动选择")
		}
		if err := s.validateAssetResourceOwnership(userID, asset, existing); err != nil {
			return err
		}
		if existing != nil && existing.PayloadJSON != asset.PayloadJSON {
			if err := s.ValidateAssetCanvasReferences(userID, asset); err != nil {
				return err
			}
		}
		existingBytes := int64(0)
		if existing != nil {
			existingBytes = int64(len([]byte(existing.PayloadJSON)))
		}
		creating := errors.Is(existingErr, gorm.ErrRecordNotFound)
		deltaBytes := int64(len(raw)) - existingBytes
		if err := s.host.StructuredQuota(userID, "asset", creating, deltaBytes); err != nil {
			return err
		}
		if err := s.repo.UpsertAsset(&asset); err != nil {
			return err
		}
		countDelta := int64(0)
		if creating {
			countDelta = 1
		}
		s.host.RecordStructuredStorageMutation(userID, "asset", countDelta, deltaBytes)
		if existingErr != nil {
			s.host.RecordActivity(userID, "asset", 1)
		}
		return nil
	})
	if err != nil {
		return UserDataSummary{}, err
	}
	return UserDataSummary{ID: asset.ID, FolderID: asset.FolderID, Kind: asset.Kind, Category: string(asset.Category), Status: string(asset.Status), Title: asset.Title, CreatedAt: asset.CreatedAt, UpdatedAt: asset.UpdatedAt}, nil
}

func (s *Service) DeleteUserAsset(userID string, id string) error {
	return s.host.DeleteUserAssetWithResources(userID, id, false)
}

func (s *Service) PurgeUserAsset(userID string, id string) error {
	return s.PurgeUserAssets(userID, []string{id})
}

func (s *Service) PurgeUserAssets(userID string, ids []string) error {
	return s.host.PurgeUserAssetsWithResources(userID, ids)
}

func (s *Service) UserAssets(userID string) ([]json.RawMessage, error) {
	assets, err := s.repo.Assets(userID)
	if err != nil {
		return nil, err
	}
	result := make([]json.RawMessage, 0, len(assets))
	for _, asset := range assets {
		if payload := ClientAssetPayload(asset); len(payload) > 0 {
			result = append(result, payload)
		}
	}
	return result, nil
}

func (s *Service) ReplaceUserAssets(userID string, req AssetsSyncRequest) ([]json.RawMessage, error) {
	assets := make([]model.Asset, 0, len(req.Assets))
	var totalBytes int64
	for _, raw := range req.Assets {
		item, err := AssetFromJSON(userID, raw)
		if err != nil {
			return nil, err
		}
		assets = append(assets, item)
		totalBytes += int64(len(raw))
	}
	err := s.host.WithStorageLock(userID, func() error {
		existingRows, err := s.repo.Assets(userID)
		if err != nil {
			return err
		}
		existingByID := make(map[string]*model.Asset, len(existingRows))
		for i := range existingRows {
			existingByID[existingRows[i].ID] = &existingRows[i]
		}
		for _, item := range assets {
			if err := s.validateAssetResourceOwnership(userID, item, existingByID[item.ID]); err != nil {
				return err
			}
		}
		if err := s.ValidateAssetReplacementCanvasReferences(userID, assets); err != nil {
			return err
		}
		if err := s.host.StructuredReplacementQuota(userID, "asset", len(assets), totalBytes); err != nil {
			return err
		}
		if err := s.repo.ReplaceAssets(userID, assets); err != nil {
			return err
		}
		s.host.InvalidateStorageUsage(userID)
		if len(assets) > 0 {
			s.host.RecordActivity(userID, "asset", len(assets))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.UserAssets(userID)
}

func (s *Service) UserCanvasProjects(userID string) ([]json.RawMessage, error) {
	projects, err := s.repo.CanvasProjects(userID)
	if err != nil {
		return nil, err
	}
	result := make([]json.RawMessage, 0, len(projects))
	for _, project := range projects {
		if strings.TrimSpace(project.PayloadJSON) != "" {
			payload, err := canvasProjectPayload(project)
			if err != nil {
				return nil, err
			}
			result = append(result, payload)
		}
	}
	return result, nil
}

func (s *Service) UserCanvasProjectSummaries(userID, after string, limit int) ([]UserDataSummary, error) {
	projects, err := s.repo.CanvasProjectSummaries(userID, after, limit)
	if err != nil {
		return nil, err
	}
	result := make([]UserDataSummary, 0, len(projects))
	for _, project := range projects {
		result = append(result, UserDataSummary{ID: project.ID, Title: project.Title, CreatedAt: project.CreatedAt, UpdatedAt: project.UpdatedAt, Revision: project.Revision})
	}
	return result, nil
}

func (s *Service) UserCanvasProjectMetadata(userID string, id string) (*model.CanvasProject, error) {
	project, err := s.repo.CanvasProjectMetadataForUser(userID, id)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, kernel.WrapAppError(kernel.CodeNotFound, "画布不存在", err)
	}
	return project, err
}

func (s *Service) UserCanvasProject(userID string, id string) (json.RawMessage, error) {
	raw, _, err := s.UserCanvasProjectWithMetadata(userID, id)
	return raw, err
}

func (s *Service) UserCanvasProjectWithMetadata(userID string, id string) (json.RawMessage, *model.CanvasProject, error) {
	project, err := s.repo.CanvasProjectForUser(userID, id)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil, kernel.WrapAppError(kernel.CodeNotFound, "画布不存在", err)
	}
	if err != nil {
		return nil, nil, err
	}
	raw, err := canvasProjectPayload(*project)
	if err != nil {
		return nil, nil, kernel.WrapAppError(http.StatusInternalServerError, "读取画布数据失败，请稍后重试", err)
	}
	return raw, project, nil
}

func (s *Service) UpsertUserCanvasProject(userID string, raw json.RawMessage) (UserDataSummary, error) {
	return s.upsertUserCanvasProjectWithHistory(userID, raw, "automatic")
}

// 回执只保存重放需要的摘要。每次 operations 都会写一条回执，写入整份画布会让表随编辑次数线性膨胀；
// 早期回执里残留的 document 字段在解码时被忽略，并随保留期过期清理。
type canvasMutationReceiptResult struct {
	Summary UserDataSummary `json:"summary"`
}

func decodeCanvasMutationReceipt(raw string, result *UserDataSummary) error {
	var stored canvasMutationReceiptResult
	if err := json.Unmarshal([]byte(raw), &stored); err == nil && stored.Summary.ID != "" {
		*result = stored.Summary
		return nil
	}
	return json.Unmarshal([]byte(raw), result)
}

// ApplyUserCanvasOperations applies only the objects changed by the caller to the
// latest server document. The request is idempotent by mutation ID and commits
// the canvas row plus its receipt in one database transaction.
func (s *Service) ApplyUserCanvasOperations(userID, canvasID string, req CanvasOperationsRequest) (UserDataSummary, error) {
	if canvasID == "" || len(canvasID) > 80 || req.MutationID == "" || len(req.MutationID) > 160 || len(req.Operations) == 0 || len(req.Operations) > 500 {
		return UserDataSummary{}, kernel.BadAuthRequest("画布操作请求 ID、操作内容或批次大小无效")
	}
	if req.BaseRevision != nil && (*req.BaseRevision < 0 || *req.BaseRevision >= 9007199254740991) {
		return UserDataSummary{}, kernel.BadAuthRequest("画布基线版本无效")
	}
	if len(req.EditProofs) > 500 {
		return UserDataSummary{}, kernel.BadAuthRequest("画布编辑凭据数量超出限制")
	}
	seenProofs := make(map[string]bool, len(req.EditProofs))
	for _, proof := range req.EditProofs {
		if proof.NodeID == "" || len(proof.NodeID) > 160 || proof.SessionID == "" || len(proof.SessionID) > 160 || proof.Token == "" || len(proof.Token) > 80 || seenProofs[proof.NodeID] {
			return UserDataSummary{}, kernel.BadAuthRequest("画布编辑凭据无效或重复")
		}
		seenProofs[proof.NodeID] = true
	}
	quota, onQuotaCommitted, err := s.host.CanvasQuotaCheck(userID)
	if err != nil {
		return UserDataSummary{}, err
	}
	digest := CanvasOperationsDigest(req)
	var result UserDataSummary
	var committedCountDelta, committedBytesDelta int64
	var committedMutation bool
	err = s.host.WithStorageLock(userID, func() error {
		txErr := s.repo.Transaction(func(tx *repository.Repository) error {
			tx = tx.WithCanvasEditProofs(req.EditProofs)
			if err := tx.LockCanvasMutation(userID, canvasID); err != nil {
				return err
			}
			candidate := &model.CanvasMutationReceipt{ID: kernel.NewID(), UserID: userID, CanvasID: canvasID, MutationID: req.MutationID, PayloadDigest: digest}
			created, err := tx.TryCreateCanvasMutationReceipt(candidate)
			if err != nil {
				return err
			}
			if !created {
				receipt, err := tx.CanvasMutationReceiptForUser(userID, canvasID, req.MutationID)
				if err != nil {
					return err
				}
				if receipt.PayloadDigest != digest {
					return canvasMutationError("canvas_mutation_id_reused", "同一画布请求 ID 对应的操作内容不一致")
				}
				return decodeCanvasMutationReceipt(receipt.ResultJSON, &result)
			}
			existing, err := tx.CanvasProjectForUser(userID, canvasID)
			if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}
			if errors.Is(err, gorm.ErrRecordNotFound) {
				existing = nil
			}
			isCreate := existing == nil
			if isCreate && (len(req.Operations) == 0 || req.Operations[0].Type != "create_canvas") {
				return kernel.NotFound("画布不存在或已删除")
			}
			if !isCreate {
				// 编辑器允许无冲突的字段合并。按指定版本执行的批量操作必须在持锁后重新核对快照。
				if req.RequireBaseRevision && (req.BaseRevision == nil || *req.BaseRevision != existing.Revision) {
					return canvasMutationError("canvas_field_conflict", "画布版本已变化，请重新读取画布后再提交")
				}
				for _, operation := range req.Operations {
					if operation.Type == "create_canvas" {
						return canvasOperationConflict("画布 %q 已存在，不能重复创建", canvasID)
					}
				}
			}
			if req.BaseRevision != nil && *req.BaseRevision > 0 && isCreate {
				return canvasMutationError("canvas_invalid_base", "新画布不能使用已有版本作为基线")
			}
			now := time.Now().UTC()
			var payload map[string]json.RawMessage
			var operations []CanvasOperation
			if isCreate {
				create := req.Operations[0]
				if create.ID != "" && create.ID != canvasID {
					return kernel.BadAuthRequest("画布创建操作的 ID 与请求路径不一致")
				}
				payload = map[string]json.RawMessage{
					"id":          jsonRawValue(canvasID),
					"nodes":       json.RawMessage(`[]`),
					"connections": json.RawMessage(`[]`),
				}
				for field, value := range create.Patch {
					if !allowedCanvasOperationField(field) {
						return kernel.BadAuthRequest(fmt.Sprintf("不支持的新画布字段: 字段 %q", field))
					}
					payload[field] = append(json.RawMessage(nil), value...)
				}
				operations = req.Operations[1:]
			} else {
				// 客户端的 beforeValue 来自 GET 返回的投影（title/projectId 等以数据库列为准），
				// 字段基线校验必须对同一份投影进行，否则 projectId 列为 "" 而 payload 缺省时会误判冲突。
				if err := json.Unmarshal([]byte(existing.PayloadJSON), &payload); err != nil {
					return err
				}
				payload["id"] = jsonRawValue(existing.ID)
				payload["title"] = jsonRawValue(existing.Title)
				payload["projectId"] = jsonRawValue(existing.ProjectID)
				payload["revision"] = jsonRawValue(existing.Revision)
				payload["createdAt"] = jsonRawValue(existing.CreatedAt)
				payload["updatedAt"] = jsonRawValue(existing.UpdatedAt)
				operations = req.Operations
			}
			nodesBefore, nodesAfter, err := applyCanvasOperationsWithCounts(payload, operations)
			if err != nil {
				if errors.Is(err, ErrCanvasObjectMissing) || errors.Is(err, ErrCanvasOperationConflict) {
					return err
				}
				return kernel.BadAuthRequest(err.Error())
			}
			if existing == nil {
				nodesBefore = 0
			}
			delete(payload, "revision")
			delete(payload, "remoteContentHash")
			payload["id"] = jsonRawValue(canvasID)
			payload["updatedAt"] = jsonRawValue(now)
			raw, err := marshalJSONNoEscape(payload)
			if err != nil {
				return err
			}
			repaired := false
			skipMediaAndCanonicalScan := existing != nil && !req.TrustedServerMutation && canvasOperationsTouchOnlyNonMediaFields(operations)
			if !req.TrustedServerMutation && !skipMediaAndCanonicalScan {
				var repairCache *canvasRepairCache
				guard := New(tx, nil)
				if existing != nil {
					var repairedRaw json.RawMessage
					repairedRaw, repairCache, err = guard.repairPurgedCanvasMediaReferencesWithCache(userID, json.RawMessage(existing.PayloadJSON), raw)
					if err != nil {
						return err
					}
					repaired = !bytes.Equal(raw, repairedRaw)
					raw = repairedRaw
				}
				if err := guard.validateNewWorkspaceBindings(userID, existing, raw); err != nil {
					return err
				}
				var existingPayloadHint string
				if existing != nil {
					existingPayloadHint = existing.PayloadJSON
				}
				if err := guard.validateCanvasMediaAssetsWithCache(userID, raw, canvasID, existingPayloadHint, repairCache); err != nil {
					return err
				}
			}
			var project model.CanvasProject
			var serverNormalized bool
			if skipMediaAndCanonicalScan {
				// 仅修改非媒体几何/展示属性时，已有画布已在入库时完成规范化，直接校验内嵌 dataURL 并投影列字段即可。
				if err := ValidateSyncedPayload(raw, "画布"); err != nil {
					return err
				}
				title := existing.Title
				if rawTitle, ok := payload["title"]; ok {
					var parsedTitle string
					if err := json.Unmarshal(rawTitle, &parsedTitle); err != nil {
						return kernel.WrapAppError(http.StatusBadRequest, "画布标题格式错误", err)
					}
					trimmedTitle := strings.TrimSpace(parsedTitle)
					if trimmedTitle != parsedTitle {
						serverNormalized = true
					}
					title = trimmedTitle
				}
				project = model.CanvasProject{
					ID:          existing.ID,
					UserID:      userID,
					ProjectID:   existing.ProjectID,
					Title:       title,
					PayloadJSON: string(raw),
					CreatedAt:   existing.CreatedAt,
					UpdatedAt:   now,
				}
			} else {
				project, serverNormalized, err = canvasProjectFromJSONWithValidationDetail(userID, raw, !req.TrustedServerMutation)
				if err != nil {
					return err
				}
			}
			if project.ID != canvasID {
				return kernel.BadAuthRequest("画布 ID 与请求路径不一致")
			}
			cleanLinear := existing != nil && req.BaseRevision != nil && *req.BaseRevision == existing.Revision && !repaired && !serverNormalized
			if existing != nil {
				project.ID, project.CreatedAt, project.Revision, project.UpdatedAt = existing.ID, existing.CreatedAt, existing.Revision, now
			} else {
				project.CreatedAt, project.Revision, project.UpdatedAt = now, 0, now
			}
			var existingPayload string
			if existing != nil {
				existingPayload = existing.PayloadJSON
			}
			creating := existing == nil
			deltaBytes := int64(len(project.PayloadJSON) - len(existingPayload))
			if err := quota(tx, creating, deltaBytes); err != nil {
				return err
			}
			if err := tx.UpsertCanvasProjectWithOptions(&project, repository.UpsertCanvasProjectOptions{
				SkipCanonicalize: true,
				KnownBefore:      existing,
				SkipLock:         true,
			}); err != nil {
				return err
			}
			result = UserDataSummary{
				ID:               project.ID,
				Title:            project.Title,
				CreatedAt:        project.CreatedAt,
				UpdatedAt:        project.UpdatedAt,
				Revision:         project.Revision,
				CleanLinearWrite: cleanLinear,
				SaveAudit:        &CanvasSaveAudit{NodesBefore: nodesBefore, NodesAfter: nodesAfter},
			}
			encoded, err := json.Marshal(canvasMutationReceiptResult{Summary: result})
			if err != nil {
				return err
			}
			candidate.ResultJSON, candidate.Revision = string(encoded), project.Revision
			if err := tx.FinalizeCanvasMutationReceipt(candidate); err != nil {
				return err
			}
			committedMutation = true
			if creating {
				committedCountDelta = 1
			}
			committedBytesDelta = deltaBytes
			return nil
		})
		if txErr == nil && committedMutation {
			onQuotaCommitted(committedCountDelta, committedBytesDelta)
		}
		return txErr
	})
	if errors.Is(err, ErrCanvasObjectMissing) {
		return UserDataSummary{}, canvasMutationError("canvas_object_missing", err.Error())
	}
	if errors.Is(err, ErrCanvasOperationConflict) {
		return UserDataSummary{}, canvasMutationError("canvas_field_conflict", err.Error())
	}
	if errors.Is(err, repository.ErrCanvasRevisionConflict) {
		retry := canvasMutationError("canvas_concurrent_write", "画布正在更新，将自动重放原请求")
		retry.Retryable = true
		return UserDataSummary{}, retry
	}
	if errors.Is(err, repository.ErrCanvasEditLease) {
		return UserDataSummary{}, canvasMutationError("canvas_edit_lease_conflict", err.Error())
	}
	return result, err
}

func canvasMutationError(reason kernel.ErrorReason, message string) *kernel.AppError {
	err := kernel.NewAppError(http.StatusConflict, message)
	err.Reason = reason
	return err
}

func (s *Service) upsertUserCanvasProjectWithHistory(userID string, raw json.RawMessage, reason string) (UserDataSummary, error) {
	var version struct {
		Revision *int64 `json:"revision"`
	}
	if err := json.Unmarshal(raw, &version); err != nil {
		return UserDataSummary{}, kernel.BadAuthRequest("画布版本格式错误")
	}
	if version.Revision == nil {
		return UserDataSummary{}, kernel.NewAppError(http.StatusPreconditionRequired, "缺少画布版本，请保留本地草稿后重新加载画布")
	}
	if *version.Revision < 0 || *version.Revision >= 9007199254740991 {
		return UserDataSummary{}, kernel.BadAuthRequest("画布版本无效")
	}
	project, err := canvasProjectFromJSON(userID, raw)
	if err != nil {
		return UserDataSummary{}, err
	}
	raw = json.RawMessage(project.PayloadJSON)
	var audit CanvasSaveAudit
	err = s.host.WithStorageLock(userID, func() error {
		if err := s.ValidateCanvasMediaAssets(userID, raw); err != nil {
			return err
		}
		existing, existingErr := s.repo.CanvasProjectForUser(userID, project.ID)
		if existingErr != nil && !errors.Is(existingErr, gorm.ErrRecordNotFound) {
			return existingErr
		}
		if err := s.validateNewWorkspaceBindings(userID, existing, raw); err != nil {
			return err
		}
		existingBytes := int64(0)
		project.Revision = *version.Revision
		project.UpdatedAt = time.Now().UTC()
		if existing != nil {
			existingBytes = int64(len([]byte(existing.PayloadJSON)))
			project.CreatedAt = existing.CreatedAt
		}
		if (existing == nil && project.Revision != 0) || (existing != nil && project.Revision != existing.Revision) {
			return canvasRevisionConflict()
		}
		var payload map[string]json.RawMessage
		if err := json.Unmarshal(raw, &payload); err != nil {
			return err
		}
		delete(payload, "revision")
		delete(payload, "remoteContentHash")
		payload["viewport"] = json.RawMessage(`{"x":0,"y":0,"k":1}`)
		if existing != nil {
			var previous map[string]json.RawMessage
			if json.Unmarshal([]byte(existing.PayloadJSON), &previous) == nil && previous["viewport"] != nil {
				payload["viewport"] = previous["viewport"]
			}
		}
		payload["createdAt"], _ = json.Marshal(project.CreatedAt)
		payload["updatedAt"], _ = json.Marshal(project.UpdatedAt)
		cleaned, err := marshalJSONNoEscape(payload)
		if err != nil {
			return err
		}
		project.PayloadJSON = string(cleaned)
		creating := errors.Is(existingErr, gorm.ErrRecordNotFound)
		deltaBytes := int64(len(cleaned)) - existingBytes
		if err := s.host.StructuredQuota(userID, "canvas", creating, deltaBytes); err != nil {
			return err
		}
		if err := SaveDocumentWithHistory(s.repo, existing, &project, reason); err != nil {
			if errors.Is(err, repository.ErrCanvasEditLease) {
				return canvasMutationError("canvas_edit_lease_conflict", err.Error())
			}
			if errors.Is(err, repository.ErrCanvasRevisionConflict) {
				return canvasRevisionConflict()
			}
			var missing *repository.CanvasHistoryResourceMissingError
			if errors.As(err, &missing) {
				return canvasResourcesMissingError(missing.References)
			}
			return err
		}
		countDelta := int64(0)
		if creating {
			countDelta = 1
		}
		s.host.RecordStructuredStorageMutation(userID, "canvas", countDelta, deltaBytes)
		audit.NodesAfter = canvasNodeCount(project.PayloadJSON)
		if existing != nil {
			audit.NodesBefore = canvasNodeCount(existing.PayloadJSON)
		}
		if existingErr != nil || existing.PayloadJSON != project.PayloadJSON || existing.Title != project.Title {
			s.host.RecordActivity(userID, "canvas", 1)
		}
		return nil
	})
	if err != nil {
		return UserDataSummary{}, err
	}
	return UserDataSummary{ID: project.ID, Title: project.Title, CreatedAt: project.CreatedAt, UpdatedAt: project.UpdatedAt, Revision: project.Revision, SaveAudit: &audit}, nil
}

func (s *Service) DeleteUserCanvasProject(userID string, id string) error {
	err := s.repo.DeleteCanvasProject(userID, id)
	if err == nil {
		s.host.InvalidateStorageUsage(userID)
		return nil
	}
	var busy *repository.CanvasAgentBusyError
	if errors.As(err, &busy) {
		return &kernel.AppError{Status: 409, Code: 409, Reason: "canvas_agent_busy", Message: "画布 Agent 仍在执行或收尾，请先停止并等待任务完成后再删除",
			Details: map[string]any{"canvasId": id, "agent": busy.Activity}}
	}
	if errors.Is(err, repository.ErrCanvasEditLease) {
		return canvasMutationError("canvas_edit_lease_conflict", err.Error())
	}
	return err
}

func AssetFromJSON(userID string, raw json.RawMessage) (model.Asset, error) {
	if len(raw) > 4<<20 {
		return model.Asset{}, kernel.BadAuthRequest("素材数据超过 4MB，请先把媒体文件保存到资源存储")
	}
	if err := ValidateSyncedPayload(raw, "素材"); err != nil {
		return model.Asset{}, err
	}
	var payload struct {
		ID               string `json:"id"`
		FolderID         string `json:"folderId"`
		Kind             string `json:"kind"`
		Category         string `json:"category"`
		Status           string `json:"status"`
		PrimaryVersionID string `json:"primaryVersionId"`
		Title            string `json:"title"`
		CreatedAt        string `json:"createdAt"`
		UpdatedAt        string `json:"updatedAt"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return model.Asset{}, kernel.BadAuthRequest("素材数据格式错误")
	}
	now := time.Now()
	createdAt := parseClientTime(payload.CreatedAt, now)
	updatedAt := parseClientTime(payload.UpdatedAt, createdAt)
	id := strings.TrimSpace(payload.ID)
	if id == "" {
		id = kernel.NewID()
	}
	if utf8.RuneCountInString(id) > model.AssetIDMaxLength {
		return model.Asset{}, kernel.BadAuthRequest("素材 ID 不能超过 80 个字符")
	}
	primaryVersionID := strings.TrimSpace(payload.PrimaryVersionID)
	if utf8.RuneCountInString(primaryVersionID) > 36 {
		return model.Asset{}, kernel.BadAuthRequest("素材主版本 ID 不能超过 36 个字符")
	}
	if err := validateUserAssetDocument(raw); err != nil {
		return model.Asset{}, err
	}
	category := model.NormalizeAssetCategory(model.AssetCategory(payload.Category), payload.Kind)
	status := model.AssetVersionStatus(strings.TrimSpace(payload.Status))
	if status == "" {
		status = model.AssetVersionStatusConfirmed
	}
	return model.Asset{
		ID:               id,
		UserID:           userID,
		FolderID:         strings.TrimSpace(payload.FolderID),
		Kind:             strings.TrimSpace(payload.Kind),
		Category:         category,
		Status:           status,
		PrimaryVersionID: primaryVersionID,
		Title:            strings.TrimSpace(payload.Title),
		PayloadJSON:      string(raw),
		CreatedAt:        createdAt,
		UpdatedAt:        updatedAt,
	}, nil
}

func canvasProjectFromJSON(userID string, raw json.RawMessage) (model.CanvasProject, error) {
	return canvasProjectFromJSONWithValidation(userID, raw, true)
}

func canvasProjectFromJSONWithValidation(userID string, raw json.RawMessage, validate bool) (model.CanvasProject, error) {
	project, _, err := canvasProjectFromJSONWithValidationDetail(userID, raw, validate)
	return project, err
}

func canvasProjectFromJSONWithValidationDetail(userID string, raw json.RawMessage, validate bool) (model.CanvasProject, bool, error) {
	canonical, canonicalChanged, err := canvasdoc.Canonicalize(raw)
	if err != nil {
		return model.CanvasProject{}, false, kernel.BadAuthRequest(err.Error())
	}
	raw = canonical
	if validate {
		if err := ValidateSyncedPayload(raw, "画布"); err != nil {
			return model.CanvasProject{}, false, err
		}
	}
	var payload struct {
		ID        string `json:"id"`
		Title     string `json:"title"`
		ProjectID string `json:"projectId"`
		CreatedAt string `json:"createdAt"`
		UpdatedAt string `json:"updatedAt"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return model.CanvasProject{}, false, kernel.WrapAppError(http.StatusBadRequest, "画布数据格式错误", err)
	}
	if _, team := model.TeamIDFromContentKey(userID); team && strings.TrimSpace(payload.ProjectID) != "" {
		return model.CanvasProject{}, false, kernel.BadAuthRequest("团队空间不能关联个人项目")
	}
	now := time.Now()
	createdAt := parseClientTime(payload.CreatedAt, now)
	updatedAt := parseClientTime(payload.UpdatedAt, createdAt)
	id := strings.TrimSpace(payload.ID)
	if id == "" {
		id = kernel.NewID()
	}
	trimmedProjectID := strings.TrimSpace(payload.ProjectID)
	trimmedTitle := strings.TrimSpace(payload.Title)
	normalized := canonicalChanged || trimmedProjectID != payload.ProjectID || trimmedTitle != payload.Title
	return model.CanvasProject{
		ID:          id,
		UserID:      userID,
		ProjectID:   trimmedProjectID,
		Title:       trimmedTitle,
		PayloadJSON: string(raw),
		CreatedAt:   createdAt,
		UpdatedAt:   updatedAt,
	}, normalized, nil
}

func ValidateSyncedPayload(raw json.RawMessage, label string) error {
	// Skip full-document unmarshal unless raw text contains literal "data:" or
	// any JSON unicode escape that could spell "data:" (e.g. "d\u0061ta:").
	if !bytesContainsASCIIFold(raw, "data:") && !bytes.Contains(raw, []byte(`\u`)) && !bytes.Contains(raw, []byte(`\U`)) {
		return nil
	}
	var payload interface{}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return kernel.BadAuthRequest(label + "数据格式错误")
	}
	if ContainsInlineMediaDataURL(payload) {
		return kernel.BadAuthRequest(label + "数据包含内嵌媒体，请先上传到资源存储")
	}
	return nil
}

func canvasRawNodesCount(raw json.RawMessage) int {
	if len(raw) == 0 {
		return 0
	}
	var nodes []json.RawMessage
	if json.Unmarshal(raw, &nodes) != nil {
		return 0
	}
	return len(nodes)
}

func bytesContainsASCIIFold(haystack []byte, lowerNeedle string) bool {
	if len(lowerNeedle) == 0 || len(haystack) < len(lowerNeedle) {
		return false
	}
	firstLower := lowerNeedle[0]
	firstUpper := firstLower
	if firstLower >= 'a' && firstLower <= 'z' {
		firstUpper = firstLower - 'a' + 'A'
	}
	limit := len(haystack) - len(lowerNeedle)
	for i := 0; i <= limit; i++ {
		if haystack[i] != firstLower && haystack[i] != firstUpper {
			continue
		}
		matched := true
		for j := 1; j < len(lowerNeedle); j++ {
			b := haystack[i+j]
			if b >= 'A' && b <= 'Z' {
				b += 'a' - 'A'
			}
			if b != lowerNeedle[j] {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}

// 同步数据只禁止作为字段值存在的媒体 Data URL；提示词和上游错误文案可能合法提到相同字符串。
func ContainsInlineMediaDataURL(value interface{}) bool {
	switch item := value.(type) {
	case string:
		text := strings.ToLower(strings.TrimSpace(item))
		return strings.HasPrefix(text, "data:image/") || strings.HasPrefix(text, "data:video/") || strings.HasPrefix(text, "data:audio/")
	case []interface{}:
		for _, child := range item {
			if ContainsInlineMediaDataURL(child) {
				return true
			}
		}
	case map[string]interface{}:
		for _, child := range item {
			if ContainsInlineMediaDataURL(child) {
				return true
			}
		}
	}
	return false
}

func parseClientTime(value string, fallback time.Time) time.Time {
	value = strings.TrimSpace(value)
	if value == "" {
		return fallback
	}
	if parsed, err := time.Parse(time.RFC3339Nano, value); err == nil {
		return parsed
	}
	return fallback
}
