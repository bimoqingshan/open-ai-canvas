package repository

import (
	"errors"
	"sort"
	"strings"
	"time"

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
		patterns := uniqueReferenceDocPatterns(idsForUser, false)
		if len(patterns) == 0 {
			continue
		}
		matched, err := checkUserDocumentDeleteReferences(tx, userID, idsForUser, patterns)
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
		var count int64
		if err := tx.Model(check.model).Where(check.query, resourceIDs).Count(&count).Error; err != nil {
			return err
		}
		if count > 0 {
			return stillReferencedErr
		}
	}
	if hasTableCached(tx, &model.WorkbenchTool{}) {
		var toolCount int64
		if err := tx.Model(&model.WorkbenchTool{}).
			Where("(icon_resource_id IN ? OR cover_resource_id IN ?) AND enabled = ?", resourceIDs, resourceIDs, true).
			Count(&toolCount).Error; err != nil {
			return err
		}
		if toolCount > 0 {
			return stillReferencedErr
		}
	}
	if hasTableCached(tx, &model.CloudAgentResourceLease{}) {
		var leaseCount int64
		if err := tx.Model(&model.CloudAgentResourceLease{}).
			Where("resource_id IN ? AND expires_at > ?", resourceIDs, time.Now()).
			Count(&leaseCount).Error; err != nil {
			return err
		}
		if leaseCount > 0 {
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

func documentMatchesAnyDeleteReference(doc string, resourceIDs []string) bool {
	if doc == "" {
		return false
	}
	for _, id := range resourceIDs {
		bareStorageKey := "resource:" + id
		storageKey := bareStorageKey + `"`
		fileURL := "/api/resources/" + id + "/"
		teamFileURL := "/workspace/resources/" + id + "/"
		if doc == bareStorageKey || strings.Contains(doc, storageKey) || strings.Contains(doc, fileURL) || strings.Contains(doc, teamFileURL) {
			return true
		}
	}
	return false
}

func checkUserDocumentDeleteReferences(tx *gorm.DB, userID string, resourceIDs []string, patterns []string) (bool, error) {
	hasMatch := func(docs []string) bool {
		for _, doc := range docs {
			if documentMatchesAnyDeleteReference(doc, resourceIDs) {
				return true
			}
		}
		return false
	}
	var errMatched = errors.New("matched")
	err := forEachPatternChunk(patterns, func(chunk []string) error {
		cond, args := whereColumnsLikePatterns([]string{"payload_json"}, chunk)
		var assetDocs []string
		if err := tx.Model(&model.Asset{}).Where("user_id = ?", userID).Where(cond, args...).Pluck("payload_json", &assetDocs).Error; err != nil {
			return err
		}
		if hasMatch(assetDocs) {
			return errMatched
		}
		var canvasDocs []string
		if err := tx.Model(&model.CanvasProject{}).Where("user_id = ?", userID).Where(cond, args...).Pluck("payload_json", &canvasDocs).Error; err != nil {
			return err
		}
		if hasMatch(canvasDocs) {
			return errMatched
		}
		if hasTableCached(tx, &model.UserFeedback{}) {
			fbCond, fbArgs := whereColumnsLikePatterns([]string{"attachments"}, chunk)
			var fbDocs []string
			if err := tx.Model(&model.UserFeedback{}).Where("user_id = ? AND attachments <> ? AND attachments <> ?", userID, "", "[]").Where(fbCond, fbArgs...).Pluck("attachments", &fbDocs).Error; err != nil {
				return err
			}
			if hasMatch(fbDocs) {
				return errMatched
			}
		}
		if hasTableCached(tx, &model.EcommerceAgentRun{}) {
			runCond, runArgs := whereColumnsLikePatterns([]string{"CAST(canvas_json AS TEXT)"}, chunk)
			var runDocs []string
			if err := tx.Model(&model.EcommerceAgentRun{}).Where("user_id = ?", userID).Where(runCond, runArgs...).Pluck("CAST(canvas_json AS TEXT)", &runDocs).Error; err != nil {
				return err
			}
			if hasMatch(runDocs) {
				return errMatched
			}
		}
		if hasTableCached(tx, &model.EcommerceAgentPage{}) && hasTableCached(tx, &model.EcommerceAgentRun{}) {
			pageCond, pageArgs := whereColumnsLikePatterns([]string{"ecommerce_agent_pages.url"}, chunk)
			var pageURLs []string
			if err := tx.Table("ecommerce_agent_pages").
				Joins("JOIN ecommerce_agent_runs ON ecommerce_agent_runs.id = ecommerce_agent_pages.run_id").
				Where("ecommerce_agent_runs.user_id = ? AND ecommerce_agent_pages.url <> ?", userID, "").
				Where(pageCond, pageArgs...).
				Pluck("ecommerce_agent_pages.url", &pageURLs).Error; err != nil {
				return err
			}
			if hasMatch(pageURLs) {
				return errMatched
			}
		}
		if hasTableCached(tx, &model.EcommerceAgentCanvasVersion{}) {
			verCond, verArgs := whereColumnsLikePatterns([]string{"CAST(canvas_json AS TEXT)"}, chunk)
			var verDocs []string
			if err := tx.Model(&model.EcommerceAgentCanvasVersion{}).Where("user_id = ?", userID).Where(verCond, verArgs...).Pluck("CAST(canvas_json AS TEXT)", &verDocs).Error; err != nil {
				return err
			}
			if hasMatch(verDocs) {
				return errMatched
			}
		}
		return nil
	})
	if errors.Is(err, errMatched) {
		return true, nil
	}
	return false, err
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
					var count int64
					if err := tx.Model(&model.DramaCast{}).
						Where("project_id IN ? AND (image_resource_id IN ? OR voice_sample_resource_id IN ?)", chunk, resourceIDs, resourceIDs).
						Count(&count).Error; err != nil {
						return err
					}
					if count > 0 {
						return stillReferencedErr
					}
				}
				if hasTableCached(tx, &model.DramaSegment{}) {
					var count int64
					if err := tx.Model(&model.DramaSegment{}).
						Where("project_id IN ? AND (video_resource_id IN ? OR tail_frame_resource_id IN ?)", chunk, resourceIDs, resourceIDs).
						Count(&count).Error; err != nil {
						return err
					}
					if count > 0 {
						return stillReferencedErr
					}
				}
				if hasTableCached(tx, &model.DramaEpisode{}) {
					var count int64
					if err := tx.Model(&model.DramaEpisode{}).
						Where("project_id IN ? AND final_resource_id IN ?", chunk, resourceIDs).
						Count(&count).Error; err != nil {
						return err
					}
					if count > 0 {
						return stillReferencedErr
					}
				}
				if hasTableCached(tx, &model.DramaTake{}) {
					var count int64
					if err := tx.Model(&model.DramaTake{}).
						Where("project_id IN ? AND resource_id IN ?", chunk, resourceIDs).
						Count(&count).Error; err != nil {
						return err
					}
					if count > 0 {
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
		var count int64
		if err := tx.Model(check.model).Where(check.query, resourceIDs).Count(&count).Error; err != nil {
			return err
		}
		if count > 0 {
			return stillReferencedErr
		}
	}
	return nil
}
