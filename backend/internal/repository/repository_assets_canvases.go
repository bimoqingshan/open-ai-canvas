// 素材与画布项目的基础读写。
//
// 素材的彻底删除（含引用、Outbox）在 resource_reference.go 的 DeleteAssetsAndResources。

package repository

import (
	"encoding/json"
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	canvasdoc "yingce/backend/internal/canvas/document"
	"yingce/backend/internal/model"
)

func (r *Repository) Assets(userID string) ([]model.Asset, error) {
	var assets []model.Asset
	err := r.db.Order("updated_at desc").Find(&assets, "user_id = ?", userID).Error
	return assets, err
}

func (r *Repository) AssetSummaries(userID string) ([]model.Asset, error) {
	var assets []model.Asset
	err := r.db.Select("id", "folder_id", "kind", "category", "status", "primary_version_id", "title", "created_at", "updated_at").Order("updated_at desc").Find(&assets, "user_id = ?", userID).Error
	return assets, err
}

func (r *Repository) AssetForUser(userID string, id string) (*model.Asset, error) {
	var asset model.Asset
	if err := r.db.First(&asset, "id = ? AND user_id = ?", id, userID).Error; err != nil {
		return nil, err
	}
	return &asset, nil
}

func (r *Repository) AssetsForUserIDs(userID string, ids []string) ([]model.Asset, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var assets []model.Asset
	err := r.db.Find(&assets, "user_id = ? AND id IN ?", userID, ids).Error
	return assets, err
}

// AssetsContainingAnyText 按关键词 chunk SQL 预筛用户素材，避免恢复缺失引用时全量加载所有 payload_json。
func (r *Repository) AssetsContainingAnyText(userID string, needles []string) ([]model.Asset, error) {
	cleaned := make([]string, 0, len(needles))
	seen := make(map[string]struct{}, len(needles))
	for _, needle := range needles {
		needle = strings.TrimSpace(needle)
		if needle == "" {
			continue
		}
		if _, ok := seen[needle]; ok {
			continue
		}
		seen[needle] = struct{}{}
		cleaned = append(cleaned, needle)
	}
	if len(cleaned) == 0 {
		return nil, nil
	}
	byID := make(map[string]model.Asset)
	err := forEachPatternChunk(cleaned, func(chunk []string) error {
		cond, args := whereColumnsLikePatterns([]string{"payload_json"}, chunk)
		var batch []model.Asset
		if err := r.db.Where("user_id = ?", userID).Where(cond, args...).Find(&batch).Error; err != nil {
			return err
		}
		for _, item := range batch {
			byID[item.ID] = item
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	result := make([]model.Asset, 0, len(byID))
	for _, item := range byID {
		result = append(result, item)
	}
	return result, nil
}

type CanvasSummaryMeta struct {
	ID        string
	Title     string
	Revision  int64
	UpdatedAt time.Time
	NodeCount int
	EdgeCount int
}

// CanvasSummaryMetaList 优先在数据库侧计算节点与连线数量，避免列表接口传输并反序列化多 MB payload_json。
func (r *Repository) CanvasSummaryMetaList(userID string) ([]CanvasSummaryMeta, error) {
	var rows []CanvasSummaryMeta
	dialect := r.Dialect()
	if dialect == "postgres" {
		sql := `SELECT id, title, revision, updated_at,
			CASE WHEN doc IS NOT NULL AND jsonb_typeof(doc->'nodes') = 'array' THEN jsonb_array_length(doc->'nodes') ELSE 0 END AS node_count,
			CASE
				WHEN doc IS NOT NULL AND jsonb_typeof(doc->'connections') = 'array' AND jsonb_array_length(doc->'connections') > 0 THEN jsonb_array_length(doc->'connections')
				WHEN doc IS NOT NULL AND jsonb_typeof(doc->'edges') = 'array' THEN jsonb_array_length(doc->'edges')
				ELSE 0
			END AS edge_count
		FROM (
			SELECT id, title, revision, updated_at,
				CASE WHEN payload_json IS NOT NULL AND payload_json <> '' AND pg_input_is_valid(payload_json, 'jsonb') THEN payload_json::jsonb ELSE NULL END AS doc
			FROM canvas_projects
			WHERE user_id = ?
		) AS canvases
		ORDER BY updated_at DESC`
		if err := r.db.Raw(sql, userID).Scan(&rows).Error; err == nil {
			return rows, nil
		}
		return r.canvasSummaryMetaListFallback(userID)
	}
	expr := `id, title, revision, updated_at,
		CASE WHEN json_valid(payload_json) AND json_type(payload_json, '$.nodes') = 'array' THEN json_array_length(payload_json, '$.nodes') ELSE 0 END AS node_count,
		CASE
			WHEN json_valid(payload_json) AND json_type(payload_json, '$.connections') = 'array' AND json_array_length(payload_json, '$.connections') > 0 THEN json_array_length(payload_json, '$.connections')
			WHEN json_valid(payload_json) AND json_type(payload_json, '$.edges') = 'array' THEN json_array_length(payload_json, '$.edges')
			ELSE 0
		END AS edge_count`
	if err := r.db.Model(&model.CanvasProject{}).
		Select(expr).
		Where("user_id = ?", userID).
		Order("updated_at desc").
		Scan(&rows).Error; err == nil {
		return rows, nil
	}
	return r.canvasSummaryMetaListFallback(userID)
}

func (r *Repository) canvasSummaryMetaListFallback(userID string) ([]CanvasSummaryMeta, error) {
	var rows []CanvasSummaryMeta
	var batch []model.CanvasProject
	err := r.db.Select("id, title, revision, updated_at, payload_json").
		Where("user_id = ?", userID).
		Order("updated_at desc, id asc").
		FindInBatches(&batch, 50, func(_ *gorm.DB, _ int) error {
			for _, project := range batch {
				meta := CanvasSummaryMeta{
					ID:        project.ID,
					Title:     project.Title,
					Revision:  project.Revision,
					UpdatedAt: project.UpdatedAt,
				}
				if strings.TrimSpace(project.PayloadJSON) != "" {
					var doc struct {
						Nodes       []json.RawMessage `json:"nodes"`
						Connections []json.RawMessage `json:"connections"`
						Edges       []json.RawMessage `json:"edges"`
					}
					if json.Unmarshal([]byte(project.PayloadJSON), &doc) == nil {
						meta.NodeCount = len(doc.Nodes)
						if len(doc.Connections) > 0 {
							meta.EdgeCount = len(doc.Connections)
						} else {
							meta.EdgeCount = len(doc.Edges)
						}
					}
				}
				rows = append(rows, meta)
			}
			return nil
		}).Error
	return rows, err
}

func (r *Repository) UpsertAsset(asset *model.Asset) error {
	result := r.db.Model(&model.Asset{}).
		Where("id = ? AND user_id = ?", asset.ID, asset.UserID).
		Updates(map[string]any{"folder_id": asset.FolderID, "kind": asset.Kind, "category": asset.Category, "status": asset.Status, "primary_version_id": asset.PrimaryVersionID, "title": asset.Title, "payload_json": asset.PayloadJSON, "updated_at": asset.UpdatedAt})
	if result.Error != nil || result.RowsAffected > 0 {
		return result.Error
	}
	return r.db.Create(asset).Error
}

func (r *Repository) DeleteAsset(userID string, id string) error {
	return r.DeleteAssetAndResources(userID, id, nil, nil, false)
}

func (r *Repository) FindExpiredArchivedAssets(cutoff time.Time, limit int) ([]model.Asset, error) {
	var assets []model.Asset
	if limit <= 0 {
		limit = 100
	}
	err := r.db.Where("status = ? AND updated_at <= ? AND user_id NOT LIKE ?", model.AssetVersionStatusArchived, cutoff, model.TeamContentKey("%")).
		Order("updated_at asc, id asc").
		Limit(limit).
		Find(&assets).Error
	return assets, err
}

func (r *Repository) ReplaceAssets(userID string, assets []model.Asset) error {
	return r.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Delete(&model.Asset{}, "user_id = ?", userID).Error; err != nil {
			return err
		}
		if len(assets) == 0 {
			return nil
		}
		return tx.Create(&assets).Error
	})
}

func (r *Repository) CanvasProjects(userID string) ([]model.CanvasProject, error) {
	var projects []model.CanvasProject
	err := r.db.Order("updated_at desc").Find(&projects, "user_id = ?", userID).Error
	return projects, err
}

// CanvasProjectsContainingText 仅读取 payload_json 文本中包含 needle 的画布，
// 避免单素材校验时把同一用户全部画布的多 MB JSON 一次性加载进内存。
func (r *Repository) CanvasProjectsContainingText(userID string, needle string) ([]model.CanvasProject, error) {
	needle = strings.TrimSpace(needle)
	if needle == "" {
		return r.CanvasProjects(userID)
	}
	escaped := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(needle)
	var projects []model.CanvasProject
	err := r.db.Where("user_id = ? AND payload_json LIKE ? ESCAPE '\\'", userID, "%"+escaped+"%").
		Order("updated_at desc").
		Find(&projects).Error
	return projects, err
}

func (r *Repository) CanvasProjectSummaries(userID string) ([]model.CanvasProject, error) {
	var projects []model.CanvasProject
	err := r.db.Select("id", "title", "revision", "created_at", "updated_at").Order("updated_at desc").Find(&projects, "user_id = ?", userID).Error
	return projects, err
}

// ForEachCanvasProject 按更新时间倒序分批读取用户画布，避免列表统计把该用户全部多 MB payload_json 一次读入内存。
func (r *Repository) ForEachCanvasProject(userID string, batchSize int, fn func(model.CanvasProject) error) error {
	if batchSize <= 0 {
		batchSize = 16
	}
	summaries, err := r.CanvasProjectSummaries(userID)
	if err != nil || len(summaries) == 0 {
		return err
	}
	for start := 0; start < len(summaries); start += batchSize {
		end := start + batchSize
		if end > len(summaries) {
			end = len(summaries)
		}
		ids := make([]string, 0, end-start)
		for _, item := range summaries[start:end] {
			ids = append(ids, item.ID)
		}
		var batch []model.CanvasProject
		if err := r.db.Where("user_id = ? AND id IN ?", userID, ids).Find(&batch).Error; err != nil {
			return err
		}
		byID := make(map[string]model.CanvasProject, len(batch))
		for _, p := range batch {
			byID[p.ID] = p
		}
		for _, id := range ids {
			project, ok := byID[id]
			if !ok {
				continue
			}
			if err := fn(project); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r *Repository) CanvasProjectForUser(userID string, id string) (*model.CanvasProject, error) {
	var project model.CanvasProject
	if err := r.db.First(&project, "id = ? AND user_id = ?", id, userID).Error; err != nil {
		return nil, err
	}
	return &project, nil
}

type UpsertCanvasProjectOptions struct {
	SkipCanonicalize bool
	KnownBefore      *model.CanvasProject
	SkipLock         bool
}

func (r *Repository) UpsertCanvasProject(project *model.CanvasProject) error {
	return r.UpsertCanvasProjectWithOptions(project, UpsertCanvasProjectOptions{})
}

func (r *Repository) UpsertCanvasProjectWithOptions(project *model.CanvasProject, opts UpsertCanvasProjectOptions) error {
	if !opts.SkipCanonicalize {
		canonical, changed, err := canvasdoc.Canonicalize([]byte(project.PayloadJSON))
		if err != nil {
			return err
		}
		if changed {
			project.PayloadJSON = string(canonical)
		}
	}
	return r.Transaction(func(tx *Repository) error {
		if project.Revision > 0 {
			if !opts.SkipLock {
				if err := tx.LockCanvasMutation(project.UserID, project.ID); err != nil {
					return err
				}
			}
			before := opts.KnownBefore
			if before == nil {
				var err error
				before, err = tx.CanvasProjectForUser(project.UserID, project.ID)
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return ErrCanvasRevisionConflict
				}
				if err != nil {
					return err
				}
			}
			if err := tx.checkCanvasEditLeases(before, project); err != nil {
				return err
			}
		}
		return tx.upsertCanvasProject(project)
	})
}

func (r *Repository) upsertCanvasProject(project *model.CanvasProject) error {
	expected := project.Revision
	if expected < 0 {
		return ErrCanvasRevisionConflict
	}
	nodeCount, previewJSON := model.ComputeCanvasProjectSummary(project.PayloadJSON)
	project.NodeCount = nodeCount
	project.PreviewNodesJSON = previewJSON
	if expected == 0 {
		created := *project
		created.Revision = 1
		result := r.db.Clauses(clause.OnConflict{DoNothing: true}).Create(&created)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrCanvasRevisionConflict
		}
		project.Revision = 1
		r.canvasChanged(project.UserID, project.ID)
		return nil
	}
	// The revision predicate and increment must be in the same SQL statement.
	// A missing row is a conflict, never an invitation to recreate a deleted canvas.
	result := r.db.Model(&model.CanvasProject{}).
		Where("id = ? AND user_id = ? AND revision = ?", project.ID, project.UserID, expected).
		Updates(map[string]any{"project_id": project.ProjectID, "title": project.Title, "payload_json": project.PayloadJSON, "node_count": nodeCount, "preview_nodes_json": previewJSON, "updated_at": project.UpdatedAt, "revision": expected + 1})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return ErrCanvasRevisionConflict
	}
	project.Revision = expected + 1
	r.canvasChanged(project.UserID, project.ID)
	return nil
}

func (r *Repository) DeleteCanvasProject(userID string, id string) error {
	return r.Transaction(func(repo *Repository) error {
		tx := repo.db
		// Serialize deletion with saves before reading the history IDs to remove.
		if err := tx.Model(&model.CanvasProject{}).Where("user_id = ? AND id = ?", userID, id).UpdateColumn("revision", gorm.Expr("revision")).Error; err != nil {
			return err
		}
		var snapshotIDs []string
		before, err := New(tx).CanvasProjectForUser(userID, id)
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		// Admission locks this same canvas before reserving a root task. Include
		// text_replay carriers, approval waits and terminal runs still cleaning up.
		activity, err := repo.CanvasAgentActivity(userID, id)
		if err != nil {
			return err
		}
		if activity != nil {
			return &CanvasAgentBusyError{Activity: *activity}
		}
		if err := New(tx).checkCanvasEditLeases(before, nil); err != nil {
			return err
		}
		if err := tx.Where("user_id = ? AND canvas_id = ?", userID, id).Delete(&model.CanvasEditLease{}).Error; err != nil {
			return err
		}
		if err := tx.Model(&model.CanvasSnapshot{}).Where("user_id = ? AND canvas_id = ?", userID, id).Pluck("id", &snapshotIDs).Error; err != nil {
			return err
		}
		if err := deleteCanvasSnapshots(tx, snapshotIDs); err != nil {
			return err
		}
		if err := tx.Where("user_id = ? AND project_id = ?", userID, id).Delete(&model.CanvasShare{}).Error; err != nil {
			return err
		}
		if err := tx.Where("canvas_id = ?", id).Delete(&model.CanvasUnitLink{}).Error; err != nil {
			return err
		}
		// Agent 根任务的画布 ID 是冻结请求身份的一部分；保留它才能查询历史、
		// 核对原幂等请求和在其他画布续轮。已删除的实体不能由该 ID 重新创建。
		if err := tx.Model(&model.Task{}).Where("user_id = ? AND project_id = ? AND operation <> ?", userID, id, "cloud_agent").Update("project_id", "").Error; err != nil {
			return err
		}
		if err := tx.Delete(&model.CanvasProject{}, "id = ? AND user_id = ?", id, userID).Error; err != nil {
			return err
		}
		repo.canvasChanged(userID, id)
		return nil
	})
}
