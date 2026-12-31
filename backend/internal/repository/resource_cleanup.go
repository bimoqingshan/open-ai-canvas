package repository

import (
	"errors"
	"sort"
	"strings"
	"time"

	"yingce/backend/internal/assets"
	"yingce/backend/internal/model"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var ErrResourceCleanupSetChanged = errors.New("待清理的资源已变化，请刷新后重试")
var ErrResourceCleanupStillReferenced = errors.New("资源仍被引用，暂不清理")

// DeleteDetachedResources removes Resource rows and enqueues physical deletion in one transaction.
// JSON references are checked by the service before this call; direct foreign-key-like references
// are checked again while the candidate rows are locked to avoid deleting a newly attached object.
func (r *Repository) DeleteDetachedResources(resources []model.Resource, deletionJobs []model.ResourceDeletionJob) error {
	if len(resources) == 0 {
		return nil
	}
	resourceIDs := make([]string, 0, len(resources))
	for _, resource := range resources {
		resourceIDs = append(resourceIDs, resource.ID)
	}
	return r.db.Transaction(func(tx *gorm.DB) error {
		userSet := make(map[string]struct{}, len(resources))
		for _, resource := range resources {
			if strings.TrimSpace(resource.UserID) != "" {
				userSet[resource.UserID] = struct{}{}
			}
		}
		sortedUsers := make([]string, 0, len(userSet))
		for uid := range userSet {
			sortedUsers = append(sortedUsers, uid)
		}
		sort.Strings(sortedUsers)
		if tx.Dialector.Name() == "postgres" {
			for _, uid := range sortedUsers {
				if err := lockUploadStorage(tx, uid); err != nil {
					return err
				}
			}
		}
		var current []model.Resource
		query := tx.Where("id IN ?", resourceIDs).Order("id")
		if r.Dialect() == "postgres" {
			query = query.Clauses(clause.Locking{Strength: "UPDATE"})
		}
		if err := query.Find(&current).Error; err != nil {
			return err
		}
		if len(current) != len(resources) {
			return ErrResourceCleanupSetChanged
		}
		if err := requireNoDeleteResourceReferences(tx, current, resourceIDs, true, ErrResourceCleanupStillReferenced); err != nil {
			return err
		}
		if err := tx.Where("resource_id IN ?", resourceIDs).Delete(&model.ArkPrivateAssetBinding{}).Error; err != nil {
			return err
		}
		if len(deletionJobs) > 0 {
			if err := tx.Create(&deletionJobs).Error; err != nil {
				return err
			}
		}
		deleted := tx.Where("id IN ?", resourceIDs).Delete(&model.Resource{})
		if deleted.Error != nil {
			return deleted.Error
		}
		if deleted.RowsAffected != int64(len(resourceIDs)) {
			return ErrResourceCleanupSetChanged
		}
		return nil
	})
}

func requireNoDeleteResourceReferences(tx *gorm.DB, current []model.Resource, resourceIDs []string, includeAnnouncementDrafts bool, stillReferencedErr error) error {
	txRepo := New(tx)
	if err := txRepo.requireNoTaskResourceReferences(current); err != nil {
		if errors.Is(err, ErrResourceCleanupStillReferenced) {
			return stillReferencedErr
		}
		return err
	}
	// The service performs exact JSON parsing before entering this transaction.
	// This conservative second check closes the common race where an Asset,
	// canvas, feedback attachment, or ecommerce agent artifact is attached after
	// that snapshot but before Resource deletion, without loading all user JSON
	// blobs when SQL pre-filtering finds no candidate match.
	userResourceIDs := make(map[string][]string)
	for _, resource := range current {
		userResourceIDs[resource.UserID] = append(userResourceIDs[resource.UserID], resource.ID)
	}
	userIDs := make([]string, 0, len(userResourceIDs))
	for userID := range userResourceIDs {
		if strings.TrimSpace(userID) != "" {
			userIDs = append(userIDs, userID)
		}
	}
	sort.Strings(userIDs)
	for _, userID := range userIDs {
		idsForUser := userResourceIDs[userID]
		if len(idsForUser) == 0 {
			continue
		}
		matched, err := checkUserDocumentDeleteReferences(tx, userID, idsForUser)
		if err != nil {
			return err
		}
		if matched {
			return stillReferencedErr
		}
	}
	logReferences, err := txRepo.APICallLogResourceReferencesForUsers(userIDs, resourceIDs)
	if err != nil {
		return err
	}
	if len(logReferences) > 0 {
		return stillReferencedErr
	}
	checks := []struct {
		model any
		query string
	}{
		{&model.Announcement{}, "image_resource_id IN ?"},
		{&model.UserAppearance{}, "assistant_resource_id IN ?"},
		{&model.ArkPortraitAsset{}, "resource_id IN ?"},
		{&model.AssetRepresentation{}, "resource_id IN ?"},
		{&model.CreationConversationResource{}, "resource_id IN ?"},
		{&model.VoiceProfile{}, "sample_resource_id IN ?"},
		{&model.ShotArtifact{}, "resource_id IN ?"},
		{&model.CanvasSnapshotResource{}, "resource_id IN ?"},
		{&model.Project{}, "cover_resource_id IN ?"},
	}
	if includeAnnouncementDrafts {
		checks = append(checks, struct {
			model any
			query string
		}{&model.AnnouncementImageDraft{}, "resource_id IN ?"})
	}
	for _, check := range checks {
		if !hasTableCached(tx, check.model) {
			continue
		}
		matched, err := hasAnyMatchingRow(tx.Model(check.model).Where(check.query, resourceIDs))
		if err != nil {
			return err
		}
		if matched {
			return stillReferencedErr
		}
	}
	if hasTableCached(tx, &model.WorkbenchTool{}) {
		matched, err := hasAnyMatchingRow(tx.Model(&model.WorkbenchTool{}).
			Where("(icon_resource_id IN ? OR cover_resource_id IN ?) AND enabled = ?", resourceIDs, resourceIDs, true))
		if err != nil {
			return err
		}
		if matched {
			return stillReferencedErr
		}
	}
	if hasTableCached(tx, &model.CloudAgentResourceLease{}) {
		matched, err := hasAnyMatchingRow(tx.Model(&model.CloudAgentResourceLease{}).
			Where("resource_id IN ? AND expires_at > ?", resourceIDs, time.Now()))
		if err != nil {
			return err
		}
		if matched {
			return stillReferencedErr
		}
	}
	if err := requireNoDramaDeleteResourceReferences(tx, userIDs, resourceIDs, stillReferencedErr); err != nil {
		return err
	}
	linghuaProtected, err := txRepo.ProtectedLinghuaResourceIDs(resourceIDs)
	if err != nil {
		return err
	}
	if len(linghuaProtected) > 0 {
		return stillReferencedErr
	}
	discoverProtected, err := txRepo.DiscoverProtectedResourceIDs(resourceIDs...)
	if err != nil {
		return err
	}
	for _, id := range resourceIDs {
		if _, ok := discoverProtected[id]; ok {
			return stillReferencedErr
		}
	}
	if hasTableCached(tx, &model.SystemSetting{}) {
		var appearanceSetting model.SystemSetting
		if err := tx.Select("value_json").Where("key = ?", "appearance").First(&appearanceSetting).Error; err == nil && appearanceSetting.ValueJSON != "" {
			for _, id := range resourceIDs {
				if strings.Contains(appearanceSetting.ValueJSON, id) {
					return stillReferencedErr
				}
			}
		} else if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
	}
	if hasTableCached(tx, &model.OfficialAssetRecommendation{}) && hasTableCached(tx, &model.OfficialAsset{}) {
		officialProtected, err := txRepo.OfficialRecommendationResourceIDs(resourceIDs...)
		if err != nil {
			return err
		}
		for _, id := range resourceIDs {
			if _, ok := officialProtected[id]; ok {
				return stillReferencedErr
			}
		}
	}
	return nil
}

func hasAnyMatchingRow(query *gorm.DB) (bool, error) {
	var hit int
	if err := query.Select("1").Limit(1).Scan(&hit).Error; err != nil {
		return false, err
	}
	return hit == 1, nil
}

func whereDocumentDeleteIDsMatch(dialect, col string, ids []string) (string, []any) {
	strposExpr := "instr(" + col + ", ?) > 0"
	if dialect == "postgres" {
		strposExpr = col + ` LIKE ? ESCAPE '\'`
	}
	clauses := make([]string, 0, len(ids))
	args := make([]any, 0, len(ids))
	for _, id := range ids {
		clauses = append(clauses, strposExpr)
		if dialect == "postgres" {
			args = append(args, likeContainsPattern(id))
		} else {
			args = append(args, id)
		}
	}
	return "(" + strings.Join(clauses, " OR ") + ")", args
}

func hasVerifiedDocumentDeleteReference(query *gorm.DB, col string, ids []string) (bool, error) {
	if len(ids) == 0 {
		return false, nil
	}
	targetSet := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if id != "" {
			targetSet[id] = struct{}{}
		}
	}
	if len(targetSet) == 0 {
		return false, nil
	}
	rows, err := query.Select(col).Rows()
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var raw *string
		if err := rows.Scan(&raw); err != nil {
			return false, err
		}
		if raw == nil || *raw == "" {
			continue
		}
		if assets.DocumentReferences(*raw, targetSet) {
			return true, nil
		}
		if strings.Contains(*raw, "/workspace/resources/") {
			for id := range targetSet {
				prefix := "/workspace/resources/" + id
				if strings.Contains(*raw, prefix+"/") || strings.Contains(*raw, prefix+"?") || strings.Contains(*raw, prefix+`"`) || strings.HasSuffix(*raw, prefix) {
					return true, nil
				}
			}
		}
	}
	return false, rows.Err()
}

func checkUserDocumentDeleteReferences(tx *gorm.DB, userID string, resourceIDs []string) (bool, error) {
	const chunkSize = 16
	dialect := tx.Dialector.Name()
	for start := 0; start < len(resourceIDs); start += chunkSize {
		end := start + chunkSize
		if end > len(resourceIDs) {
			end = len(resourceIDs)
		}
		chunk := resourceIDs[start:end]

		cond, args := whereDocumentDeleteIDsMatch(dialect, "payload_json", chunk)
		if matched, err := hasVerifiedDocumentDeleteReference(tx.Model(&model.Asset{}).Where("user_id = ?", userID).Where(cond, args...), "payload_json", chunk); err != nil || matched {
			return matched, err
		}
		if matched, err := hasVerifiedDocumentDeleteReference(tx.Model(&model.CanvasProject{}).Where("user_id = ?", userID).Where(cond, args...), "payload_json", chunk); err != nil || matched {
			return matched, err
		}
		if hasTableCached(tx, &model.UserFeedback{}) {
			fbCond, fbArgs := whereDocumentDeleteIDsMatch(dialect, "attachments", chunk)
			if matched, err := hasVerifiedDocumentDeleteReference(tx.Model(&model.UserFeedback{}).Where("user_id = ? AND attachments <> ? AND attachments <> ?", userID, "", "[]").Where(fbCond, fbArgs...), "attachments", chunk); err != nil || matched {
				return matched, err
			}
		}
		if hasTableCached(tx, &model.EcommerceAgentRun{}) {
			canvasCol := "CAST(canvas_json AS TEXT)"
			if dialect == "postgres" {
				canvasCol = "(canvas_json::text)"
			}
			runCond, runArgs := whereDocumentDeleteIDsMatch(dialect, canvasCol, chunk)
			if matched, err := hasVerifiedDocumentDeleteReference(tx.Model(&model.EcommerceAgentRun{}).Where("user_id = ?", userID).Where(runCond, runArgs...), canvasCol, chunk); err != nil || matched {
				return matched, err
			}
		}
		if hasTableCached(tx, &model.EcommerceAgentPage{}) && hasTableCached(tx, &model.EcommerceAgentRun{}) {
			pageCond, pageArgs := whereDocumentDeleteIDsMatch(dialect, "ecommerce_agent_pages.url", chunk)
			if matched, err := hasVerifiedDocumentDeleteReference(tx.Table("ecommerce_agent_pages").
				Joins("JOIN ecommerce_agent_runs ON ecommerce_agent_runs.id = ecommerce_agent_pages.run_id").
				Where("ecommerce_agent_runs.user_id = ? AND ecommerce_agent_pages.url <> ?", userID, "").
				Where(pageCond, pageArgs...), "ecommerce_agent_pages.url", chunk); err != nil || matched {
				return matched, err
			}
		}
		if hasTableCached(tx, &model.EcommerceAgentCanvasVersion{}) {
			canvasCol := "CAST(canvas_json AS TEXT)"
			if dialect == "postgres" {
				canvasCol = "(canvas_json::text)"
			}
			verCond, verArgs := whereDocumentDeleteIDsMatch(dialect, canvasCol, chunk)
			if matched, err := hasVerifiedDocumentDeleteReference(tx.Model(&model.EcommerceAgentCanvasVersion{}).Where("user_id = ?", userID).Where(verCond, verArgs...), canvasCol, chunk); err != nil || matched {
				return matched, err
			}
		}
	}
	return false, nil
}

// affected owners' indexed project_id values whenever drama/project ownership
// rows exist, skipping unindexed full scans for users without any drama project
// while falling back safely if standalone drama rows exist without parent rows.
func requireNoDramaDeleteResourceReferences(tx *gorm.DB, userIDs []string, resourceIDs []string, stillReferencedErr error) error {
	if len(resourceIDs) == 0 {
		return nil
	}
	hasProductionTable := hasTableCached(tx, &model.DramaProduction{})
	hasProjectTable := hasTableCached(tx, &model.Project{})
	if (hasProductionTable || hasProjectTable) && len(userIDs) > 0 {
		var anyParent int64
		if hasProductionTable {
			var probe int
			if err := tx.Model(&model.DramaProduction{}).Select("1").Limit(1).Scan(&probe).Error; err != nil {
				return err
			}
			if probe == 1 {
				anyParent = 1
			}
		}
		if anyParent == 0 && hasProjectTable {
			var probe int
			if err := tx.Model(&model.Project{}).Select("1").Limit(1).Scan(&probe).Error; err != nil {
				return err
			}
			if probe == 1 {
				anyParent = 1
			}
		}
		if anyParent > 0 {
			seenProjects := map[string]struct{}{}
			var projectIDs []string
			appendIDs := func(ids []string) {
				for _, id := range ids {
					if id == "" {
						continue
					}
					if _, ok := seenProjects[id]; !ok {
						seenProjects[id] = struct{}{}
						projectIDs = append(projectIDs, id)
					}
				}
			}
			if hasProductionTable {
				var ids []string
				if err := tx.Model(&model.DramaProduction{}).Where("user_id IN ?", userIDs).Pluck("project_id", &ids).Error; err != nil {
					return err
				}
				appendIDs(ids)
			}
			if hasProjectTable {
				var ids []string
				if err := tx.Model(&model.Project{}).Where("user_id IN ?", userIDs).Pluck("id", &ids).Error; err != nil {
					return err
				}
				appendIDs(ids)
			}
			if len(projectIDs) == 0 {
				return nil
			}
			const projectChunkSize = 500
			for start := 0; start < len(projectIDs); start += projectChunkSize {
				end := min(start+projectChunkSize, len(projectIDs))
				chunk := projectIDs[start:end]
				if hasTableCached(tx, &model.DramaCast{}) {
					matched, err := hasAnyMatchingRow(tx.Model(&model.DramaCast{}).
						Where("project_id IN ? AND (image_resource_id IN ? OR voice_sample_resource_id IN ?)", chunk, resourceIDs, resourceIDs))
					if err != nil {
						return err
					}
					if matched {
						return stillReferencedErr
					}
				}
				if hasTableCached(tx, &model.DramaSegment{}) {
					matched, err := hasAnyMatchingRow(tx.Model(&model.DramaSegment{}).
						Where("project_id IN ? AND (video_resource_id IN ? OR tail_frame_resource_id IN ?)", chunk, resourceIDs, resourceIDs))
					if err != nil {
						return err
					}
					if matched {
						return stillReferencedErr
					}
				}
				if hasTableCached(tx, &model.DramaEpisode{}) {
					matched, err := hasAnyMatchingRow(tx.Model(&model.DramaEpisode{}).
						Where("project_id IN ? AND final_resource_id IN ?", chunk, resourceIDs))
					if err != nil {
						return err
					}
					if matched {
						return stillReferencedErr
					}
				}
				if hasTableCached(tx, &model.DramaTake{}) {
					matched, err := hasAnyMatchingRow(tx.Model(&model.DramaTake{}).
						Where("project_id IN ? AND resource_id IN ?", chunk, resourceIDs))
					if err != nil {
						return err
					}
					if matched {
						return stillReferencedErr
					}
				}
			}
			return nil
		}
	}
	fallbackChecks := []struct {
		model any
		query string
	}{
		{&model.DramaCast{}, "image_resource_id IN ?"},
		{&model.DramaCast{}, "voice_sample_resource_id IN ?"},
		{&model.DramaSegment{}, "video_resource_id IN ?"},
		{&model.DramaSegment{}, "tail_frame_resource_id IN ?"},
		{&model.DramaEpisode{}, "final_resource_id IN ?"},
		{&model.DramaTake{}, "resource_id IN ?"},
	}
	for _, check := range fallbackChecks {
		if !hasTableCached(tx, check.model) {
			continue
		}
		matched, err := hasAnyMatchingRow(tx.Model(check.model).Where(check.query, resourceIDs))
		if err != nil {
			return err
		}
		if matched {
			return stillReferencedErr
		}
	}
	return nil
}
