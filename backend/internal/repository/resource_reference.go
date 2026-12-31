package repository

import (
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"yingce/backend/internal/model"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var (
	ErrDiscoverResourceReferenced = errors.New("resource is referenced by discover canvas")
	ErrLinghuaResourceReferenced  = errors.New("resource is referenced by community or activity")
	ErrSiteResourceReferenced     = errors.New("resource is referenced by site configuration")
)

// ResourceReferenceDocument 是资源删除校验使用的只读业务文档快照。
// repository 只按用户范围读取记录；JSON 中的资源引用合同由 service 统一解释。
type ResourceReferenceDocument struct {
	Kind          string
	ID            string
	Title         string
	PrimaryJSON   string
	SecondaryJSON string
	TaskStatus    model.TaskStatus
}

type ResourceDirectReference struct {
	Kind             string
	ID               string
	Title            string
	ResourceID       string
	TaskStatus       model.TaskStatus
	TaskResourceRole string
}

type ResourceReferenceSnapshot struct {
	Documents []ResourceReferenceDocument
	Direct    []ResourceDirectReference
}

func (r *Repository) AssetResourceRecords(assetID string) ([]model.AssetVersion, []model.AssetRepresentation, error) {
	return r.AssetsResourceRecords([]string{assetID})
}

func (r *Repository) AssetVersionsForAssets(assetIDs []string) ([]model.AssetVersion, error) {
	if len(assetIDs) == 0 {
		return nil, nil
	}
	const chunkSize = 500
	versions := make([]model.AssetVersion, 0, len(assetIDs))
	for start := 0; start < len(assetIDs); start += chunkSize {
		end := min(start+chunkSize, len(assetIDs))
		var chunk []model.AssetVersion
		if err := r.db.Where("asset_id IN ?", assetIDs[start:end]).Find(&chunk).Error; err != nil {
			return nil, err
		}
		versions = append(versions, chunk...)
	}
	return versions, nil
}

func (r *Repository) AssetsResourceRecords(assetIDs []string) ([]model.AssetVersion, []model.AssetRepresentation, error) {
	versions, err := r.AssetVersionsForAssets(assetIDs)
	if err != nil {
		return nil, nil, err
	}
	if len(versions) == 0 {
		return versions, nil, nil
	}
	versionIDs := make([]string, 0, len(versions))
	for _, version := range versions {
		versionIDs = append(versionIDs, version.ID)
	}
	const chunkSize = 500
	representations := make([]model.AssetRepresentation, 0, len(versionIDs))
	for start := 0; start < len(versionIDs); start += chunkSize {
		end := min(start+chunkSize, len(versionIDs))
		var chunk []model.AssetRepresentation
		if err := r.db.Where("asset_version_id IN ?", versionIDs[start:end]).Find(&chunk).Error; err != nil {
			return nil, nil, err
		}
		representations = append(representations, chunk...)
	}
	return versions, representations, nil
}

// AssetPurgeReferences 个人空间彻底删除时，任务用于判断占用，其他素材、短剧和调用日志用于保留共享文件。
func (r *Repository) AssetPurgeReferences(userID string, assetIDs, resourceIDs []string) (ResourceReferenceSnapshot, error) {
	snapshot, err := r.OtherAssetResourceReferences(userID, assetIDs, resourceIDs...)
	if err != nil {
		return snapshot, err
	}
	for _, lookup := range []func(string, []string) ([]ResourceDirectReference, error){
		r.taskResourceReferences, r.DramaResourceReferences, r.APICallLogResourceReferences, r.assistantResourceReferences,
	} {
		refs, err := lookup(userID, resourceIDs)
		if err != nil {
			return snapshot, err
		}
		snapshot.Direct = append(snapshot.Direct, refs...)
	}
	return snapshot, nil
}

// OtherAssetResourceReferences 只查询整批删除范围之外的素材，不扫描任务和画布。
// 传入待删资源 ID 时在 SQL 层以 LIKE 预筛与列投影缩小扫描范围，避免把用户全部资产 JSON 拉进内存。
func (r *Repository) OtherAssetResourceReferences(userID string, excludedAssetIDs []string, resourceIDs ...string) (ResourceReferenceSnapshot, error) {
	snapshot := ResourceReferenceSnapshot{}
	patterns := uniqueReferenceDocPatterns(resourceIDs, nil)
	if len(resourceIDs) > 0 && len(patterns) == 0 {
		return snapshot, nil
	}
	if len(patterns) == 0 {
		var assets []model.Asset
		if err := r.db.Select("id", "payload_json").Where("user_id = ? AND id NOT IN ?", userID, excludedAssetIDs).Find(&assets).Error; err != nil {
			return snapshot, err
		}
		ids := make([]string, 0, len(assets))
		for _, asset := range assets {
			ids = append(ids, asset.ID)
			snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "素材", ID: asset.ID, PrimaryJSON: asset.PayloadJSON})
		}
		if len(ids) == 0 {
			return snapshot, nil
		}
		versions, representations, err := r.AssetsResourceRecords(ids)
		if err != nil {
			return snapshot, err
		}
		for _, version := range versions {
			snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "素材", ID: version.ID, PrimaryJSON: version.DefinitionJSON})
		}
		for _, representation := range representations {
			snapshot.Direct = append(snapshot.Direct, ResourceDirectReference{Kind: "素材", ID: representation.ID, ResourceID: representation.ResourceID})
			snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "素材", ID: representation.ID, PrimaryJSON: representation.MetadataJSON})
		}
		return snapshot, nil
	}

	seenAssets := make(map[string]struct{})
	seenVersions := make(map[string]struct{})
	seenReps := make(map[string]struct{})
	if err := forEachPatternChunkSize(patterns, 2, func(chunk []string) error {
		var assets []model.Asset
		cond, args := r.whereColumnsLikePatterns([]string{"payload_json"}, chunk)
		if err := r.db.Select("id", "payload_json").Where("user_id = ? AND id NOT IN ? AND "+cond, append([]any{userID, excludedAssetIDs}, args...)...).Find(&assets).Error; err != nil {
			return err
		}
		for _, asset := range assets {
			if _, ok := seenAssets[asset.ID]; ok {
				continue
			}
			seenAssets[asset.ID] = struct{}{}
			snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "素材", ID: asset.ID, PrimaryJSON: asset.PayloadJSON})
		}
		return nil
	}); err != nil {
		return snapshot, err
	}
	if err := forEachPatternChunkSize(patterns, 5, func(chunk []string) error {
		var versions []model.AssetVersion
		vCond, vArgs := r.whereColumnsLikePatterns([]string{"asset_versions.definition_json"}, chunk)
		if err := r.db.Table("asset_versions").
			Select("asset_versions.id", "asset_versions.definition_json").
			Joins("JOIN assets ON assets.id = asset_versions.asset_id").
			Where("assets.user_id = ? AND assets.id NOT IN ? AND "+vCond, append([]any{userID, excludedAssetIDs}, vArgs...)...).
			Find(&versions).Error; err != nil {
			return err
		}
		for _, version := range versions {
			if _, ok := seenVersions[version.ID]; ok {
				continue
			}
			seenVersions[version.ID] = struct{}{}
			snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "素材", ID: version.ID, PrimaryJSON: version.DefinitionJSON})
		}

		var reps []model.AssetRepresentation
		if err := r.db.Table("asset_representations").
			Select("asset_representations.id", "asset_representations.resource_id", "asset_representations.metadata_json").
			Joins("JOIN asset_versions ON asset_versions.id = asset_representations.asset_version_id").
			Joins("JOIN assets ON assets.id = asset_versions.asset_id").
			Where("assets.user_id = ? AND assets.id NOT IN ? AND asset_representations.resource_id IN ?", userID, excludedAssetIDs, chunk).
			Find(&reps).Error; err != nil {
			return err
		}
		for _, rep := range reps {
			if _, ok := seenReps[rep.ID]; ok {
				continue
			}
			seenReps[rep.ID] = struct{}{}
			snapshot.Direct = append(snapshot.Direct, ResourceDirectReference{Kind: "素材", ID: rep.ID, ResourceID: rep.ResourceID})
			snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "素材", ID: rep.ID, PrimaryJSON: rep.MetadataJSON})
		}

		var metaReps []model.AssetRepresentation
		rCond, rArgs := r.whereColumnsLikePatterns([]string{"asset_representations.metadata_json"}, chunk)
		if err := r.db.Table("asset_representations").
			Select("asset_representations.id", "asset_representations.resource_id", "asset_representations.metadata_json").
			Joins("JOIN asset_versions ON asset_versions.id = asset_representations.asset_version_id").
			Joins("JOIN assets ON assets.id = asset_versions.asset_id").
			Where("assets.user_id = ? AND assets.id NOT IN ? AND "+rCond, append([]any{userID, excludedAssetIDs}, rArgs...)...).
			Find(&metaReps).Error; err != nil {
			return err
		}
		for _, rep := range metaReps {
			if _, ok := seenReps[rep.ID]; ok {
				continue
			}
			seenReps[rep.ID] = struct{}{}
			snapshot.Direct = append(snapshot.Direct, ResourceDirectReference{Kind: "素材", ID: rep.ID, ResourceID: rep.ResourceID})
			snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "素材", ID: rep.ID, PrimaryJSON: rep.MetadataJSON})
		}
		return nil
	}); err != nil {
		return snapshot, err
	}
	return snapshot, nil
}

func (r *Repository) ResourcesForUserIDs(userID string, resourceIDs []string) ([]model.Resource, error) {
	if len(resourceIDs) == 0 {
		return []model.Resource{}, nil
	}
	var resources []model.Resource
	err := r.db.Where("user_id = ? AND id IN ?", userID, resourceIDs).Find(&resources).Error
	return resources, err
}

func (r *Repository) ResourcesByIDs(resourceIDs []string) ([]model.Resource, error) {
	if len(resourceIDs) == 0 {
		return []model.Resource{}, nil
	}
	var resources []model.Resource
	err := r.db.Where("id IN ?", resourceIDs).Find(&resources).Error
	return resources, err
}

// ResourceStorageReferenceCount 返回未包含在 excludedResourceIDs 中、但指向同一物理对象的资源记录数。
// 这用于兼容历史数据中多个 Resource 行复用一个对象路径的情况。
func (r *Repository) ResourceStorageReferenceCount(resource *model.Resource, excludedResourceIDs []string) (int64, error) {
	if resource == nil {
		return 0, nil
	}
	query := r.db.Model(&model.Resource{}).
		Where("endpoint = ? AND bucket = ? AND object_key = ?", resource.Endpoint, resource.Bucket, resource.ObjectKey)
	if strings.TrimSpace(resource.Provider) == "" || strings.EqualFold(strings.TrimSpace(resource.Provider), "local") {
		query = query.Where("provider IN ?", []string{"", "local"})
	} else {
		query = query.Where("provider = ?", resource.Provider)
	}
	if len(excludedResourceIDs) > 0 {
		query = query.Where("id NOT IN ?", excludedResourceIDs)
	}
	if resource.ObjectID != "" {
		// 全局对象引用不受账号归属限制，接收方的独立资源同样保护原始文件。
		provider := resource.Provider
		if provider == "" {
			provider = "local"
		}
		query = r.db.Model(&model.Resource{}).Where("(object_id = ? OR (endpoint = ? AND bucket = ? AND object_key = ? AND COALESCE(NULLIF(provider, ''), 'local') = ?))", resource.ObjectID, resource.Endpoint, resource.Bucket, resource.ObjectKey, provider)
		if len(excludedResourceIDs) > 0 {
			query = query.Where("id NOT IN ?", excludedResourceIDs)
		}
	}
	var count int64
	err := query.Count(&count).Error
	return count, err
}

// ResourceStorageReferenceCounts 批量统计一组资源在 excludedResourceIDs 之外是否仍被其他资源记录共享同一物理对象。
// 避免清理 worker 持有全局 storageMu 时对每条资源执行一次独立的 COUNT 查询。
func (r *Repository) ResourceStorageReferenceCounts(resources []model.Resource, excludedResourceIDs []string) (map[string]int64, error) {
	counts := make(map[string]int64, len(resources))
	if len(resources) == 0 {
		return counts, nil
	}
	excluded := make(map[string]struct{}, len(excludedResourceIDs))
	for _, id := range excludedResourceIDs {
		excluded[id] = struct{}{}
	}
	normalizeProvider := func(provider string) string {
		trimmed := strings.TrimSpace(provider)
		if trimmed == "" || strings.EqualFold(trimmed, "local") {
			return "local"
		}
		return trimmed
	}
	type storageTuple struct {
		provider  string
		endpoint  string
		bucket    string
		objectKey string
	}
	objectIDSet := make(map[string]struct{})
	objectKeySet := make(map[string]struct{})
	for index := range resources {
		res := &resources[index]
		if res.ObjectID != "" {
			objectIDSet[res.ObjectID] = struct{}{}
		}
		if res.ObjectKey != "" {
			objectKeySet[res.ObjectKey] = struct{}{}
		}
	}
	type matchedRow struct {
		ID        string
		ObjectID  string
		Provider  string
		Endpoint  string
		Bucket    string
		ObjectKey string
	}
	seenRows := make(map[string]matchedRow)
	queryChunk := func(column string, values []string) error {
		const chunkSize = 200
		for start := 0; start < len(values); start += chunkSize {
			end := start + chunkSize
			if end > len(values) {
				end = len(values)
			}
			var rows []matchedRow
			if err := r.db.Model(&model.Resource{}).
				Select("id, object_id, provider, endpoint, bucket, object_key").
				Where(column+" IN ?", values[start:end]).
				Find(&rows).Error; err != nil {
				return err
			}
			for _, row := range rows {
				if _, skip := excluded[row.ID]; skip {
					continue
				}
				seenRows[row.ID] = row
			}
		}
		return nil
	}
	if len(objectIDSet) > 0 {
		objectIDs := make([]string, 0, len(objectIDSet))
		for id := range objectIDSet {
			objectIDs = append(objectIDs, id)
		}
		if err := queryChunk("object_id", objectIDs); err != nil {
			return nil, err
		}
	}
	if len(objectKeySet) > 0 {
		objectKeys := make([]string, 0, len(objectKeySet))
		for key := range objectKeySet {
			objectKeys = append(objectKeys, key)
		}
		if err := queryChunk("object_key", objectKeys); err != nil {
			return nil, err
		}
	}
	byObjectID := make(map[string]map[string]struct{})
	byTuple := make(map[storageTuple]map[string]struct{})
	for _, row := range seenRows {
		if row.ObjectID != "" {
			set := byObjectID[row.ObjectID]
			if set == nil {
				set = make(map[string]struct{})
				byObjectID[row.ObjectID] = set
			}
			set[row.ID] = struct{}{}
		}
		tuple := storageTuple{
			provider:  normalizeProvider(row.Provider),
			endpoint:  row.Endpoint,
			bucket:    row.Bucket,
			objectKey: row.ObjectKey,
		}
		set := byTuple[tuple]
		if set == nil {
			set = make(map[string]struct{})
			byTuple[tuple] = set
		}
		set[row.ID] = struct{}{}
	}
	for index := range resources {
		res := &resources[index]
		tuple := storageTuple{
			provider:  normalizeProvider(res.Provider),
			endpoint:  res.Endpoint,
			bucket:    res.Bucket,
			objectKey: res.ObjectKey,
		}
		tupleMatches := byTuple[tuple]
		if res.ObjectID == "" {
			counts[res.ID] = int64(len(tupleMatches))
			continue
		}
		objectMatches := byObjectID[res.ObjectID]
		if len(objectMatches) == 0 {
			counts[res.ID] = int64(len(tupleMatches))
			continue
		}
		if len(tupleMatches) == 0 {
			counts[res.ID] = int64(len(objectMatches))
			continue
		}
		union := make(map[string]struct{}, len(tupleMatches)+len(objectMatches))
		for id := range tupleMatches {
			union[id] = struct{}{}
		}
		for id := range objectMatches {
			union[id] = struct{}{}
		}
		counts[res.ID] = int64(len(union))
	}
	return counts, nil
}

func (r *Repository) ResourceReferenceSnapshot(userID string, excludingAssetID string, resourceIDs []string) (ResourceReferenceSnapshot, error) {
	return r.ResourceReferenceSnapshotExcludingAssets(userID, []string{excludingAssetID}, resourceIDs)
}

func likeContainsPattern(token string) string {
	replacer := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + replacer.Replace(token) + "%"
}

func (r *Repository) whereColumnsLikePatterns(columns []string, patterns []string) (string, []any) {
	dialect := ""
	if r != nil && r.db != nil && r.db.Dialector != nil {
		dialect = r.db.Dialector.Name()
	}
	return whereColumnsLikePatternsForDialect(dialect, columns, patterns)
}

func whereColumnsLikePatterns(columns []string, patterns []string) (string, []any) {
	return whereColumnsLikePatternsForDialect("", columns, patterns)
}

func whereColumnsLikePatternsForDialect(dialect string, columns []string, patterns []string) (string, []any) {
	if len(columns) == 0 || len(patterns) == 0 {
		return "", nil
	}
	if dialect == "postgres" {
		placeholders := strings.Repeat("?,", len(patterns)-1) + "?"
		parts := make([]string, 0, len(columns))
		args := make([]any, 0, len(columns)*len(patterns))
		for _, column := range columns {
			parts = append(parts, column+" LIKE ANY(ARRAY["+placeholders+"])")
			for _, pattern := range patterns {
				args = append(args, likeContainsPattern(pattern))
			}
		}
		return "(" + strings.Join(parts, " OR ") + ")", args
	}
	parts := make([]string, 0, len(columns)*len(patterns))
	args := make([]any, 0, len(columns)*len(patterns))
	for _, pattern := range patterns {
		like := likeContainsPattern(pattern)
		for _, column := range columns {
			parts = append(parts, column+` LIKE ? ESCAPE '\'`)
			args = append(args, like)
		}
	}
	return "(" + strings.Join(parts, " OR ") + ")", args
}

func uniqueReferenceDocPatterns(resourceIDs []string, teamAssetIDs []string) []string {
	seen := make(map[string]struct{}, len(resourceIDs)+len(teamAssetIDs))
	patterns := make([]string, 0, len(resourceIDs)+len(teamAssetIDs))
	add := func(value string) {
		trimmed := strings.TrimSpace(value)
		if trimmed == "" {
			return
		}
		if _, exists := seen[trimmed]; exists {
			return
		}
		seen[trimmed] = struct{}{}
		patterns = append(patterns, trimmed)
	}
	for _, id := range resourceIDs {
		add(id)
	}
	for _, assetID := range teamAssetIDs {
		add(assetID)
	}
	return patterns
}

func forEachPatternChunkSize(patterns []string, chunkSize int, fn func(chunk []string) error) error {
	if chunkSize <= 0 {
		chunkSize = 1
	}
	if len(patterns) == 0 {
		return fn(nil)
	}
	for start := 0; start < len(patterns); start += chunkSize {
		end := min(start+chunkSize, len(patterns))
		if err := fn(patterns[start:end]); err != nil {
			return err
		}
	}
	return nil
}

// Keep LIKE ANY(ARRAY[...]) chunks small so PostgreSQL's pg_trgm GIN cost
// estimate stays below Seq Scan / user_id bitmap scans.
func forEachPatternChunk(patterns []string, fn func(chunk []string) error) error {
	return forEachPatternChunkSize(patterns, 5, fn)
}

func (r *Repository) ResourceReferenceSnapshotExcludingAssets(userID string, excludingAssetIDs []string, resourceIDs []string) (ResourceReferenceSnapshot, error) {
	snapshot := ResourceReferenceSnapshot{Documents: []ResourceReferenceDocument{}, Direct: []ResourceDirectReference{}}
	_, team := model.TeamIDFromContentKey(userID)
	var teamAssetIDs []string
	if team {
		teamAssetIDs = excludingAssetIDs
	}
	docPatterns := uniqueReferenceDocPatterns(resourceIDs, teamAssetIDs)
	if len(docPatterns) == 0 {
		return snapshot, nil
	}
	history, err := r.CanvasHistoryResourceReferences(resourceIDs)
	if err != nil {
		return snapshot, err
	}
	snapshot.Direct = append(snapshot.Direct, history...)
	if len(resourceIDs) > 0 {
		var links []model.CreationConversationResource
		if err := r.db.Where("user_id = ? AND resource_id IN ?", userID, resourceIDs).Find(&links).Error; err != nil {
			return snapshot, err
		}
		for _, link := range links {
			snapshot.Direct = append(snapshot.Direct, ResourceDirectReference{Kind: "创作对话", ID: link.ConversationID, Title: "创作历史中的媒体", ResourceID: link.ResourceID})
		}
	}
	dramaReferences, err := r.DramaResourceReferences(userID, resourceIDs)
	if err != nil {
		return snapshot, err
	}
	snapshot.Direct = append(snapshot.Direct, dramaReferences...)
	linghuaProtected, err := r.ProtectedLinghuaResourceIDs(resourceIDs)
	if err != nil {
		return snapshot, err
	}
	for resourceID := range linghuaProtected {
		snapshot.Direct = append(snapshot.Direct, ResourceDirectReference{Kind: "社区与活动作品", ID: resourceID, Title: "社区作品或活动海报引用", ResourceID: resourceID})
	}
	logReferences, err := r.APICallLogResourceReferences(userID, resourceIDs)
	if err != nil {
		return snapshot, err
	}
	snapshot.Direct = append(snapshot.Direct, logReferences...)
	if len(resourceIDs) > 0 {
		var leases []model.CloudAgentResourceLease
		if err := r.db.Where("user_id = ? AND resource_id IN ? AND expires_at > ?", userID, resourceIDs, time.Now()).Find(&leases).Error; err != nil {
			return snapshot, err
		}
		for _, lease := range leases {
			snapshot.Direct = append(snapshot.Direct, ResourceDirectReference{Kind: "Agent 待执行引用", ID: lease.OwnerID, Title: "已准备的生成输入", ResourceID: lease.ResourceID})
		}
	}

	seenTools := make(map[int64]struct{})
	if err := forEachPatternChunk(docPatterns, func(chunk []string) error {
		var toolRecords []model.Tool
		toolQuery := r.db.Select("id", "label", "cover", "media_url", "extra_info_json").Where("owner_id = ?", userID)
		if len(chunk) > 0 {
			cond, args := r.whereColumnsLikePatterns([]string{"cover", "media_url", "extra_info_json"}, chunk)
			toolQuery = toolQuery.Where(cond, args...)
		}
		if err := toolQuery.Find(&toolRecords).Error; err != nil {
			return err
		}
		for _, tool := range toolRecords {
			if _, dup := seenTools[tool.ID]; dup {
				continue
			}
			seenTools[tool.ID] = struct{}{}
			var extra []string
			if tool.ExtraInfoJSON != "" {
				if err := json.Unmarshal([]byte(tool.ExtraInfoJSON), &extra); err != nil {
					return err
				}
			}
			payload, err := json.Marshal(map[string]any{"coverUrl": tool.Cover, "url": tool.MediaURL, "referenceUrls": extra})
			if err != nil {
				return err
			}
			snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "工具", ID: strconv.FormatInt(tool.ID, 10), Title: tool.Label, PrimaryJSON: string(payload)})
		}
		return nil
	}); err != nil {
		return snapshot, err
	}
	if len(resourceIDs) > 0 {
		var workbenchTools []model.WorkbenchTool
		if err := r.db.Select("id", "name", "icon_resource_id", "cover_resource_id").Where("(icon_resource_id IN ? OR cover_resource_id IN ?) AND enabled = ?", resourceIDs, resourceIDs, true).Find(&workbenchTools).Error; err != nil {
			return snapshot, err
		}
		for _, tool := range workbenchTools {
			if tool.IconResourceID != "" && slices.Contains(resourceIDs, tool.IconResourceID) {
				snapshot.Direct = append(snapshot.Direct, ResourceDirectReference{Kind: "工作台工具图标", ID: tool.ID, Title: tool.Name, ResourceID: tool.IconResourceID})
			}
			if tool.CoverResourceID != "" && slices.Contains(resourceIDs, tool.CoverResourceID) {
				snapshot.Direct = append(snapshot.Direct, ResourceDirectReference{Kind: "工作台工具封面", ID: tool.ID, Title: tool.Name, ResourceID: tool.CoverResourceID})
			}
		}
	}

	seenAssets := make(map[string]struct{})
	if err := forEachPatternChunkSize(docPatterns, 2, func(chunk []string) error {
		var assets []model.Asset
		assetQuery := r.db.Select("id", "title", "payload_json").Where("user_id = ?", userID)
		if len(excludingAssetIDs) > 0 {
			assetQuery = assetQuery.Where("id NOT IN ?", excludingAssetIDs)
		}
		if len(chunk) > 0 {
			cond, args := r.whereColumnsLikePatterns([]string{"payload_json"}, chunk)
			assetQuery = assetQuery.Where(cond, args...)
		}
		if err := assetQuery.Find(&assets).Error; err != nil {
			return err
		}
		for _, asset := range assets {
			if _, dup := seenAssets[asset.ID]; dup {
				continue
			}
			seenAssets[asset.ID] = struct{}{}
			snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "素材", ID: asset.ID, Title: asset.Title, PrimaryJSON: asset.PayloadJSON})
		}
		return nil
	}); err != nil {
		return snapshot, err
	}

	seenCanvases := make(map[string]struct{})
	if err := forEachPatternChunk(docPatterns, func(chunk []string) error {
		var canvases []model.CanvasProject
		canvasQuery := r.db.Select("id", "title", "payload_json").Where("user_id = ?", userID)
		if len(chunk) > 0 {
			cond, args := r.whereColumnsLikePatterns([]string{"payload_json"}, chunk)
			canvasQuery = canvasQuery.Where(cond, args...)
		}
		if err := canvasQuery.Find(&canvases).Error; err != nil {
			return err
		}
		for _, canvas := range canvases {
			if _, dup := seenCanvases[canvas.ID]; dup {
				continue
			}
			seenCanvases[canvas.ID] = struct{}{}
			snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "画布", ID: canvas.ID, Title: canvas.Title, PrimaryJSON: canvas.PayloadJSON})
		}
		return nil
	}); err != nil {
		return snapshot, err
	}
	if team && len(excludingAssetIDs) != 0 {
		seenSnapshots := make(map[string]struct{})
		if err := forEachPatternChunk(docPatterns, func(chunk []string) error {
			var snapshots []model.CanvasSnapshot
			query := r.db.Select("id", "title", "payload_json").Where("user_id = ?", userID)
			if len(chunk) > 0 {
				cond, args := r.whereColumnsLikePatterns([]string{"payload_json"}, chunk)
				query = query.Where(cond, args...)
			}
			if err := query.Find(&snapshots).Error; err != nil {
				return err
			}
			for _, row := range snapshots {
				if _, dup := seenSnapshots[row.ID]; dup {
					continue
				}
				seenSnapshots[row.ID] = struct{}{}
				snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "画布历史", ID: row.ID, Title: row.Title, PrimaryJSON: row.PayloadJSON})
			}
			return nil
		}); err != nil {
			return snapshot, err
		}

		seenMessages := make(map[string]struct{})
		if err := forEachPatternChunk(docPatterns, func(chunk []string) error {
			msgQuery := r.db.Table("creation_conversation_messages AS m").
				Select("m.id, m.conversation_id AS conv_id, c.title, m.payload_json AS primary_json").
				Joins("JOIN creation_conversations AS c ON c.user_id = m.user_id AND c.id = m.conversation_id").
				Where("m.user_id = ? AND c.deleted = ? AND m.deleted = ?", userID, false, false)
			if len(chunk) > 0 {
				cond, args := r.whereColumnsLikePatterns([]string{"m.payload_json"}, chunk)
				msgQuery = msgQuery.Where(cond, args...)
			}
			type convMessageRow struct {
				ID          string
				ConvID      string
				Title       string
				PrimaryJSON string
			}
			var rows []convMessageRow
			if err := msgQuery.Scan(&rows).Error; err != nil {
				return err
			}
			for _, row := range rows {
				if _, dup := seenMessages[row.ID]; dup {
					continue
				}
				seenMessages[row.ID] = struct{}{}
				snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{
					Kind:        "创作对话",
					ID:          row.ConvID,
					Title:       row.Title,
					PrimaryJSON: row.PrimaryJSON,
				})
			}
			return nil
		}); err != nil {
			return snapshot, err
		}
	}

	if team && len(excludingAssetIDs) > 0 && excludingAssetIDs[0] != "" {
		// Team asset deletion also needs assetId references in the task documents.
		seenTasks := make(map[string]struct{})
		if err := forEachPatternChunk(docPatterns, func(chunk []string) error {
			var tasks []model.Task
			taskQuery := r.db.Select("id", "prompt", "status", "input_json", "result_json").Where("user_id = ?", userID)
			if len(chunk) > 0 {
				cond, args := r.whereColumnsLikePatterns([]string{"input_json", "result_json"}, chunk)
				taskQuery = taskQuery.Where(cond, args...)
			}
			if err := taskQuery.Find(&tasks).Error; err != nil {
				return err
			}
			for _, task := range tasks {
				if _, dup := seenTasks[task.ID]; dup {
					continue
				}
				seenTasks[task.ID] = struct{}{}
				snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "任务", ID: task.ID, Title: task.Prompt, PrimaryJSON: task.InputJSON, SecondaryJSON: task.ResultJSON, TaskStatus: task.Status})
			}
			return nil
		}); err != nil {
			return snapshot, err
		}
	} else {
		references, err := r.taskResourceReferences(userID, resourceIDs)
		if err != nil {
			return snapshot, err
		}
		snapshot.Direct = append(snapshot.Direct, references...)
	}

	seenRuns := make(map[string]struct{})
	if err := forEachPatternChunk(docPatterns, func(chunk []string) error {
		var runs []model.CreationRun
		runQuery := r.db.Select("id", "state_json", "approved_operations_json").Where("user_id = ?", userID)
		if len(chunk) > 0 {
			cond, args := r.whereColumnsLikePatterns([]string{"state_json", "approved_operations_json"}, chunk)
			runQuery = runQuery.Where(cond, args...)
		}
		if err := runQuery.Find(&runs).Error; err != nil {
			return err
		}
		for _, run := range runs {
			if _, dup := seenRuns[run.ID]; dup {
				continue
			}
			seenRuns[run.ID] = struct{}{}
			snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "创作会话", ID: run.ID, Title: "智能创作", PrimaryJSON: run.StateJSON, SecondaryJSON: run.ApprovedOperationsJSON})
		}
		return nil
	}); err != nil {
		return snapshot, err
	}
	seenSubmissions := make(map[string]struct{})
	if err := forEachPatternChunk(docPatterns, func(chunk []string) error {
		var submissions []model.CreationSubmission
		subQuery := r.db.Select("id", "item_key", "request_json").Where("user_id = ? AND revoked_at IS NULL", userID)
		if len(chunk) > 0 {
			cond, args := r.whereColumnsLikePatterns([]string{"request_json"}, chunk)
			subQuery = subQuery.Where(cond, args...)
		}
		if err := subQuery.Find(&submissions).Error; err != nil {
			return err
		}
		for _, submission := range submissions {
			if _, dup := seenSubmissions[submission.ID]; dup {
				continue
			}
			seenSubmissions[submission.ID] = struct{}{}
			snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "创作执行项", ID: submission.ID, Title: submission.ItemKey, PrimaryJSON: submission.RequestJSON})
		}
		return nil
	}); err != nil {
		return snapshot, err
	}

	type taskLogRow struct {
		model.TaskLog
		TaskStatus model.TaskStatus
	}
	seenTaskLogIDs := make(map[string]struct{})
	scanTaskLogs := func(batch []string) error {
		var rows []taskLogRow
		q := r.db.Table("task_logs").
			Select("task_logs.id, task_logs.message, task_logs.payload, COALESCE(tasks.status, '') AS task_status").
			Joins("LEFT JOIN tasks ON tasks.id = task_logs.task_id AND tasks.user_id = task_logs.user_id").
			Where("task_logs.user_id = ?", userID)
		if len(batch) > 0 {
			cond, args := r.whereColumnsLikePatterns([]string{"task_logs.payload"}, batch)
			q = q.Where(cond, args...)
		}
		if err := q.Scan(&rows).Error; err != nil {
			return err
		}
		for _, taskLog := range rows {
			if _, dup := seenTaskLogIDs[taskLog.ID]; dup {
				continue
			}
			seenTaskLogIDs[taskLog.ID] = struct{}{}
			snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "任务日志", ID: taskLog.ID, Title: taskLog.Message, PrimaryJSON: taskLog.Payload, TaskStatus: taskLog.TaskStatus})
		}
		return nil
	}
	if err := forEachPatternChunk(docPatterns, scanTaskLogs); err != nil {
		return snapshot, err
	}

	seenResults := make(map[string]struct{})
	if err := forEachPatternChunk(docPatterns, func(chunk []string) error {
		var results []struct {
			model.Result
			TaskStatus model.TaskStatus
		}
		q := r.db.Table("results").
			Select("results.id, results.kind, results.url, results.payload, COALESCE(tasks.status, '') AS task_status").
			Joins("LEFT JOIN tasks ON tasks.id = results.task_id AND tasks.user_id = results.user_id").
			Where("results.user_id = ?", userID)
		if len(chunk) > 0 {
			cond, args := r.whereColumnsLikePatterns([]string{"results.url", "results.payload"}, chunk)
			q = q.Where(cond, args...)
		}
		if err := q.Scan(&results).Error; err != nil {
			return err
		}
		for _, result := range results {
			if _, dup := seenResults[result.ID]; dup {
				continue
			}
			seenResults[result.ID] = struct{}{}
			snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "任务结果", ID: result.ID, Title: result.Kind, PrimaryJSON: result.URL, SecondaryJSON: result.Payload, TaskStatus: result.TaskStatus})
		}
		return nil
	}); err != nil {
		return snapshot, err
	}

	seenProjects := make(map[string]struct{})
	if err := forEachPatternChunk(docPatterns, func(chunk []string) error {
		var projects []model.Project
		projectQuery := r.db.Select("id", "name", "cover_resource_id", "style_profile_json").Where("user_id = ?", userID)
		if len(chunk) > 0 {
			cond, args := r.whereColumnsLikePatterns([]string{"style_profile_json"}, chunk)
			if len(resourceIDs) > 0 {
				projectQuery = projectQuery.Where("(cover_resource_id IN ? OR "+cond+")", append([]any{resourceIDs}, args...)...)
			} else {
				projectQuery = projectQuery.Where(cond, args...)
			}
		}
		if err := projectQuery.Find(&projects).Error; err != nil {
			return err
		}
		for _, project := range projects {
			if _, dup := seenProjects[project.ID]; dup {
				continue
			}
			seenProjects[project.ID] = struct{}{}
			snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "项目", ID: project.ID, Title: project.Name, PrimaryJSON: project.StyleProfileJSON})
			if project.CoverResourceID != "" && slices.Contains(resourceIDs, project.CoverResourceID) {
				snapshot.Direct = append(snapshot.Direct, ResourceDirectReference{Kind: "项目主图", ID: project.ID, Title: project.Name, ResourceID: project.CoverResourceID})
			}
		}
		return nil
	}); err != nil {
		return snapshot, err
	}

	seenEcommerceProjects := make(map[string]struct{})
	if err := forEachPatternChunk(docPatterns, func(chunk []string) error {
		var ecommerceProjects []model.EcommerceProject
		ecQuery := r.db.Select("id", "name", "draft_json", "plan_json").Where("user_id = ?", userID)
		if len(chunk) > 0 {
			cond, args := r.whereColumnsLikePatterns([]string{"draft_json", "plan_json"}, chunk)
			ecQuery = ecQuery.Where(cond, args...)
		}
		if err := ecQuery.Find(&ecommerceProjects).Error; err != nil {
			return err
		}
		for _, project := range ecommerceProjects {
			if _, dup := seenEcommerceProjects[project.ID]; dup {
				continue
			}
			seenEcommerceProjects[project.ID] = struct{}{}
			snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "电商项目", ID: project.ID, Title: project.Name, PrimaryJSON: project.DraftJSON, SecondaryJSON: project.PlanJSON})
		}
		return nil
	}); err != nil {
		return snapshot, err
	}

	seenStyles := make(map[string]struct{})
	if err := forEachPatternChunk(docPatterns, func(chunk []string) error {
		var styles []model.StyleProfile
		styleQuery := r.db.Select("id", "name", "cover_url", "profile_json").Where("user_id = ?", userID)
		if len(chunk) > 0 {
			cond, args := r.whereColumnsLikePatterns([]string{"cover_url", "profile_json"}, chunk)
			styleQuery = styleQuery.Where(cond, args...)
		}
		if err := styleQuery.Find(&styles).Error; err != nil {
			return err
		}
		for _, style := range styles {
			if _, dup := seenStyles[style.ID]; dup {
				continue
			}
			seenStyles[style.ID] = struct{}{}
			snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "风格", ID: style.ID, Title: style.Name, PrimaryJSON: style.CoverURL, SecondaryJSON: style.ProfileJSON})
		}
		return nil
	}); err != nil {
		return snapshot, err
	}

	type joinedDocument struct {
		ID            string
		Title         string
		PrimaryJSON   string
		SecondaryJSON string
	}
	seenVersions := make(map[string]struct{})
	if err := forEachPatternChunk(docPatterns, func(chunk []string) error {
		var versions []joinedDocument
		versionQuery := r.db.Table("asset_versions").
			Select("asset_versions.id, assets.title, asset_versions.definition_json AS primary_json").
			Joins("JOIN assets ON assets.id = asset_versions.asset_id").
			Where("assets.user_id = ?", userID)
		if len(excludingAssetIDs) > 0 {
			versionQuery = versionQuery.Where("assets.id NOT IN ?", excludingAssetIDs)
		}
		if len(chunk) > 0 {
			cond, args := r.whereColumnsLikePatterns([]string{"asset_versions.definition_json"}, chunk)
			versionQuery = versionQuery.Where(cond, args...)
		}
		if err := versionQuery.Scan(&versions).Error; err != nil {
			return err
		}
		for _, version := range versions {
			if _, dup := seenVersions[version.ID]; dup {
				continue
			}
			seenVersions[version.ID] = struct{}{}
			snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "素材", ID: version.ID, Title: version.Title, PrimaryJSON: version.PrimaryJSON})
		}
		return nil
	}); err != nil {
		return snapshot, err
	}

	seenCandidates := make(map[string]struct{})
	if err := forEachPatternChunk(docPatterns, func(chunk []string) error {
		var candidates []joinedDocument
		candidateQuery := r.db.Table("project_asset_candidates").
			Select("project_asset_candidates.id, projects.name AS title, project_asset_candidates.details_json AS primary_json").
			Joins("JOIN projects ON projects.id = project_asset_candidates.project_id").
			Where("projects.user_id = ?", userID)
		if len(chunk) > 0 {
			cond, args := r.whereColumnsLikePatterns([]string{"project_asset_candidates.details_json"}, chunk)
			candidateQuery = candidateQuery.Where(cond, args...)
		}
		if err := candidateQuery.Scan(&candidates).Error; err != nil {
			return err
		}
		for _, candidate := range candidates {
			if _, dup := seenCandidates[candidate.ID]; dup {
				continue
			}
			seenCandidates[candidate.ID] = struct{}{}
			snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "项目", ID: candidate.ID, Title: candidate.Title, PrimaryJSON: candidate.PrimaryJSON})
		}
		return nil
	}); err != nil {
		return snapshot, err
	}

	seenSteps := make(map[string]struct{})
	if err := forEachPatternChunk(docPatterns, func(chunk []string) error {
		var steps []joinedDocument
		stepQuery := r.db.Table("workflow_step_instances").
			Select("workflow_step_instances.id, workflow_step_instances.name AS title, workflow_step_instances.input_json AS primary_json, workflow_step_instances.output_json AS secondary_json").
			Joins("JOIN workflow_instances ON workflow_instances.id = workflow_step_instances.workflow_instance_id").
			Joins("JOIN projects ON projects.id = workflow_instances.project_id").
			Where("projects.user_id = ?", userID)
		if len(chunk) > 0 {
			cond, args := r.whereColumnsLikePatterns([]string{"workflow_step_instances.input_json", "workflow_step_instances.output_json"}, chunk)
			stepQuery = stepQuery.Where(cond, args...)
		}
		if err := stepQuery.Scan(&steps).Error; err != nil {
			return err
		}
		for _, step := range steps {
			if _, dup := seenSteps[step.ID]; dup {
				continue
			}
			seenSteps[step.ID] = struct{}{}
			snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "工作流", ID: step.ID, Title: step.Title, PrimaryJSON: step.PrimaryJSON, SecondaryJSON: step.SecondaryJSON})
		}
		return nil
	}); err != nil {
		return snapshot, err
	}

	type joinedShotArtifactRow struct {
		ID           string
		Title        string
		ResourceID   string
		MetadataJSON string
	}
	seenShotArtifacts := make(map[string]struct{})
	appendShotArtifacts := func(rows []joinedShotArtifactRow) {
		for _, artifact := range rows {
			if _, dup := seenShotArtifacts[artifact.ID]; dup {
				continue
			}
			seenShotArtifacts[artifact.ID] = struct{}{}
			if artifact.ResourceID != "" && slices.Contains(resourceIDs, artifact.ResourceID) {
				snapshot.Direct = append(snapshot.Direct, ResourceDirectReference{Kind: "镜头产物", ID: artifact.ID, Title: artifact.Title, ResourceID: artifact.ResourceID})
			}
			snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "镜头产物", ID: artifact.ID, Title: artifact.Title, PrimaryJSON: artifact.MetadataJSON})
		}
	}
	if len(resourceIDs) > 0 {
		const idChunkSize = 500
		for start := 0; start < len(resourceIDs); start += idChunkSize {
			end := min(start+idChunkSize, len(resourceIDs))
			var shotArtifacts []joinedShotArtifactRow
			if err := r.db.Table("shot_artifacts").
				Select("shot_artifacts.id, shots.title, shot_artifacts.resource_id, shot_artifacts.metadata_json").
				Joins("JOIN shots ON shots.id = shot_artifacts.shot_id").
				Joins("JOIN projects ON projects.id = shots.project_id").
				Where("projects.user_id = ? AND shot_artifacts.resource_id IN ?", userID, resourceIDs[start:end]).
				Scan(&shotArtifacts).Error; err != nil {
				return snapshot, err
			}
			appendShotArtifacts(shotArtifacts)
		}
	}
	if err := forEachPatternChunk(docPatterns, func(chunk []string) error {
		var shotArtifacts []joinedShotArtifactRow
		artifactDocumentQuery := r.db.Table("shot_artifacts").
			Select("shot_artifacts.id, shots.title, shot_artifacts.resource_id, shot_artifacts.metadata_json").
			Joins("JOIN shots ON shots.id = shot_artifacts.shot_id").
			Joins("JOIN projects ON projects.id = shots.project_id").
			Where("projects.user_id = ?", userID)
		if len(chunk) > 0 {
			cond, args := r.whereColumnsLikePatterns([]string{"shot_artifacts.metadata_json"}, chunk)
			artifactDocumentQuery = artifactDocumentQuery.Where(cond, args...)
		}
		if err := artifactDocumentQuery.Scan(&shotArtifacts).Error; err != nil {
			return err
		}
		appendShotArtifacts(shotArtifacts)
		return nil
	}); err != nil {
		return snapshot, err
	}

	type joinedRepresentation struct {
		ID           string
		Title        string
		ResourceID   string
		MetadataJSON string
	}
	seenRepresentations := make(map[string]struct{})
	appendRepresentations := func(rows []joinedRepresentation) {
		for _, representation := range rows {
			if _, dup := seenRepresentations[representation.ID]; dup {
				continue
			}
			seenRepresentations[representation.ID] = struct{}{}
			snapshot.Direct = append(snapshot.Direct, ResourceDirectReference{Kind: "素材", ID: representation.ID, Title: representation.Title, ResourceID: representation.ResourceID})
			snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "素材", ID: representation.ID, Title: representation.Title, PrimaryJSON: representation.MetadataJSON})
		}
	}
	if len(resourceIDs) > 0 {
		const idChunkSize = 500
		for start := 0; start < len(resourceIDs); start += idChunkSize {
			end := min(start+idChunkSize, len(resourceIDs))
			var representations []joinedRepresentation
			representationQuery := r.db.Table("asset_representations").
				Select("asset_representations.id, assets.title, asset_representations.resource_id, asset_representations.metadata_json").
				Joins("JOIN asset_versions ON asset_versions.id = asset_representations.asset_version_id").
				Joins("JOIN assets ON assets.id = asset_versions.asset_id").
				Where("assets.user_id = ? AND asset_representations.resource_id IN ?", userID, resourceIDs[start:end])
			if len(excludingAssetIDs) > 0 {
				representationQuery = representationQuery.Where("assets.id NOT IN ?", excludingAssetIDs)
			}
			if err := representationQuery.Scan(&representations).Error; err != nil {
				return snapshot, err
			}
			appendRepresentations(representations)
		}
	}
	if err := forEachPatternChunk(docPatterns, func(chunk []string) error {
		var representations []joinedRepresentation
		representationQuery := r.db.Table("asset_representations").
			Select("asset_representations.id, assets.title, asset_representations.resource_id, asset_representations.metadata_json").
			Joins("JOIN asset_versions ON asset_versions.id = asset_representations.asset_version_id").
			Joins("JOIN assets ON assets.id = asset_versions.asset_id").
			Where("assets.user_id = ?", userID)
		if len(excludingAssetIDs) > 0 {
			representationQuery = representationQuery.Where("assets.id NOT IN ?", excludingAssetIDs)
		}
		if len(chunk) > 0 {
			cond, args := r.whereColumnsLikePatterns([]string{"asset_representations.metadata_json"}, chunk)
			representationQuery = representationQuery.Where(cond, args...)
		}
		if err := representationQuery.Scan(&representations).Error; err != nil {
			return err
		}
		appendRepresentations(representations)
		return nil
	}); err != nil {
		return snapshot, err
	}

	if len(resourceIDs) > 0 {
		assistant, err := r.assistantResourceReferences(userID, resourceIDs)
		if err != nil {
			return snapshot, err
		}
		snapshot.Direct = append(snapshot.Direct, assistant...)
		var voices []model.VoiceProfile
		if err := r.db.Select("id", "name", "sample_resource_id").Where("user_id = ? AND sample_resource_id IN ?", userID, resourceIDs).Find(&voices).Error; err != nil {
			return snapshot, err
		}
		for _, voice := range voices {
			snapshot.Direct = append(snapshot.Direct, ResourceDirectReference{Kind: "声音", ID: voice.ID, Title: voice.Name, ResourceID: voice.SampleResourceID})
		}

		var announcements []model.Announcement
		if err := r.db.Select("id", "title", "image_resource_id").Where("image_resource_id IN ?", resourceIDs).Find(&announcements).Error; err != nil {
			return snapshot, err
		}
		for _, announcement := range announcements {
			snapshot.Direct = append(snapshot.Direct, ResourceDirectReference{Kind: "公告", ID: announcement.ID, Title: announcement.Title, ResourceID: announcement.ImageResourceID})
		}

		var announcementDrafts []model.AnnouncementImageDraft
		if err := r.db.Select("resource_id").Where("user_id = ? AND resource_id IN ?", userID, resourceIDs).Find(&announcementDrafts).Error; err != nil {
			return snapshot, err
		}
		for _, draft := range announcementDrafts {
			snapshot.Direct = append(snapshot.Direct, ResourceDirectReference{Kind: "公告草稿", ID: draft.ResourceID, ResourceID: draft.ResourceID})
		}
	}

	// 反馈附件只记录在 user_feedbacks.attachments 中，不进入素材或画布；漏掉会被孤儿清理删除，后台收件箱无法查看。
	seenFeedbacks := make(map[string]struct{})
	if err := forEachPatternChunk(docPatterns, func(chunk []string) error {
		var feedbacks []model.UserFeedback
		feedbackQuery := r.db.Select("id", "title", "attachments").Where("user_id = ? AND attachments <> ? AND attachments <> ?", userID, "", "[]")
		if len(chunk) > 0 {
			cond, args := r.whereColumnsLikePatterns([]string{"attachments"}, chunk)
			feedbackQuery = feedbackQuery.Where(cond, args...)
		}
		if err := feedbackQuery.Find(&feedbacks).Error; err != nil {
			return err
		}
		for _, feedback := range feedbacks {
			if _, dup := seenFeedbacks[feedback.ID]; dup {
				continue
			}
			seenFeedbacks[feedback.ID] = struct{}{}
			snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: FeedbackResourceReferenceKind, ID: feedback.ID, Title: feedback.Title, PrimaryJSON: feedback.Attachments})
		}
		return nil
	}); err != nil {
		return snapshot, err
	}

	if hasTableCached(r.db, &model.EcommerceAgentRun{}) {
		seenAgentRuns := make(map[string]struct{})
		if err := forEachPatternChunk(docPatterns, func(chunk []string) error {
			var agentRuns []model.EcommerceAgentRun
			q := r.db.Select("id", "project_id", "canvas_json").Where("user_id = ?", userID)
			if len(chunk) > 0 {
				cond, args := r.whereColumnsLikePatterns([]string{"CAST(canvas_json AS TEXT)"}, chunk)
				q = q.Where(cond, args...)
			}
			if err := q.Find(&agentRuns).Error; err != nil {
				return err
			}
			for _, run := range agentRuns {
				if _, dup := seenAgentRuns[run.ID]; dup {
					continue
				}
				seenAgentRuns[run.ID] = struct{}{}
				if raw := strings.TrimSpace(run.CanvasJSON); raw != "" && raw != "{}" {
					snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "电商出图画布", ID: run.ID, Title: run.ProjectID, PrimaryJSON: raw})
				}
			}
			return nil
		}); err != nil {
			return snapshot, err
		}
	}
	if hasTableCached(r.db, &model.EcommerceAgentPage{}) && hasTableCached(r.db, &model.EcommerceAgentRun{}) {
		type joinedAgentPage struct {
			ID    string
			Title string
			URL   string
		}
		seenAgentPages := make(map[string]struct{})
		if err := forEachPatternChunk(docPatterns, func(chunk []string) error {
			var agentPages []joinedAgentPage
			q := r.db.Table("ecommerce_agent_pages").
				Select("ecommerce_agent_pages.id, ecommerce_agent_pages.title, ecommerce_agent_pages.url").
				Joins("JOIN ecommerce_agent_runs ON ecommerce_agent_runs.id = ecommerce_agent_pages.run_id").
				Where("ecommerce_agent_runs.user_id = ? AND ecommerce_agent_pages.url <> ?", userID, "")
			if len(chunk) > 0 {
				cond, args := r.whereColumnsLikePatterns([]string{"ecommerce_agent_pages.url"}, chunk)
				q = q.Where(cond, args...)
			}
			if err := q.Scan(&agentPages).Error; err != nil {
				return err
			}
			for _, page := range agentPages {
				if _, dup := seenAgentPages[page.ID]; dup {
					continue
				}
				seenAgentPages[page.ID] = struct{}{}
				snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "电商出图页面", ID: page.ID, Title: page.Title, PrimaryJSON: page.URL})
			}
			return nil
		}); err != nil {
			return snapshot, err
		}
	}
	if hasTableCached(r.db, &model.EcommerceAgentCanvasVersion{}) {
		seenVersions := make(map[string]struct{})
		if err := forEachPatternChunk(docPatterns, func(chunk []string) error {
			var versions []model.EcommerceAgentCanvasVersion
			q := r.db.Select("id", "project_id", "canvas_json").Where("user_id = ?", userID)
			if len(chunk) > 0 {
				cond, args := r.whereColumnsLikePatterns([]string{"CAST(canvas_json AS TEXT)"}, chunk)
				q = q.Where(cond, args...)
			}
			if err := q.Find(&versions).Error; err != nil {
				return err
			}
			for _, version := range versions {
				if _, dup := seenVersions[version.ID]; dup {
					continue
				}
				seenVersions[version.ID] = struct{}{}
				if raw := strings.TrimSpace(version.CanvasJSON); raw != "" && raw != "{}" {
					snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "电商画布版本", ID: version.ID, Title: version.ProjectID, PrimaryJSON: raw})
				}
			}
			return nil
		}); err != nil {
			return snapshot, err
		}
	}
	return snapshot, nil
}

func (r *Repository) AssetBusinessReferences(userID string, assetID string) ([]ResourceDirectReference, error) {
	return r.AssetBusinessReferencesBatch(userID, []string{assetID})
}

func (r *Repository) AssetBusinessReferencesBatch(userID string, assetIDs []string) ([]ResourceDirectReference, error) {
	if len(assetIDs) == 0 {
		return nil, nil
	}
	type projectReference struct {
		ID    string
		Title string
	}
	var projects []projectReference
	if err := r.db.Table("project_asset_links").
		Distinct("projects.id, projects.name AS title").
		Joins("JOIN projects ON projects.id = project_asset_links.project_id").
		Where("projects.user_id = ? AND project_asset_links.asset_id IN ?", userID, assetIDs).
		Scan(&projects).Error; err != nil {
		return nil, err
	}
	var shotProjects []projectReference
	if err := r.db.Table("shot_asset_references").
		Distinct("projects.id, projects.name AS title").
		Joins("JOIN asset_versions ON asset_versions.id = shot_asset_references.asset_version_id").
		Joins("JOIN shots ON shots.id = shot_asset_references.shot_id").
		Joins("JOIN projects ON projects.id = shots.project_id").
		Where("projects.user_id = ? AND asset_versions.asset_id IN ?", userID, assetIDs).
		Scan(&shotProjects).Error; err != nil {
		return nil, err
	}
	var candidateProjects []projectReference
	if err := r.db.Table("project_asset_candidates").
		Distinct("projects.id, projects.name AS title").
		Joins("JOIN projects ON projects.id = project_asset_candidates.project_id").
		Where("projects.user_id = ? AND project_asset_candidates.resolved_asset_id IN ?", userID, assetIDs).
		Scan(&candidateProjects).Error; err != nil {
		return nil, err
	}
	result := make([]ResourceDirectReference, 0, len(projects)+len(shotProjects)+len(candidateProjects))
	for _, project := range append(append(projects, shotProjects...), candidateProjects...) {
		result = append(result, ResourceDirectReference{Kind: "项目", ID: project.ID, Title: project.Title})
	}
	return result, nil
}

func (r *Repository) DeleteAssetAndResources(userID string, assetID string, resourceIDs []string, deletionJobs []model.ResourceDeletionJob, deleteReferencedResources bool) error {
	return r.DeleteAssetsAndResources(userID, []string{assetID}, resourceIDs, deletionJobs, deleteReferencedResources)
}

func (r *Repository) DeleteAssetsAndResources(userID string, assetIDs []string, resourceIDs []string, deletionJobs []model.ResourceDeletionJob, deleteReferencedResources bool) error {
	return r.DeleteAssetsAndResourcesBefore(userID, assetIDs, resourceIDs, deletionJobs, deleteReferencedResources, nil)
}

func (r *Repository) DeleteAssetsAndResourcesBefore(userID string, assetIDs []string, resourceIDs []string, deletionJobs []model.ResourceDeletionJob, deleteReferencedResources bool, cutoff *time.Time) error {
	return r.db.Transaction(func(tx *gorm.DB) error {
		if r.Dialect() == "postgres" && strings.TrimSpace(userID) != "" {
			if err := lockUploadStorage(tx, userID); err != nil {
				return err
			}
		}
		logReferences, err := New(tx).APICallLogResourceReferences(userID, resourceIDs)
		if err != nil {
			return err
		}
		if len(logReferences) > 0 {
			return ErrAdminResourceStillReferenced
		}
		var ownedAssets []model.Asset
		query := tx.Where("user_id = ? AND id IN ?", userID, assetIDs).Order("id")
		if cutoff != nil {
			query = query.Where("status = ? AND updated_at <= ?", model.AssetVersionStatusArchived, *cutoff)
		}
		if r.Dialect() == "postgres" {
			query = query.Clauses(clause.Locking{Strength: "UPDATE"})
		}
		if err := query.Find(&ownedAssets).Error; err != nil {
			return err
		}
		if len(assetIDs) == 0 || len(ownedAssets) != len(assetIDs) {
			return gorm.ErrRecordNotFound
		}
		if len(resourceIDs) > 0 && r.Dialect() == "postgres" {
			// 与社区作品创建（validateCommunityWorkMedia）等同样按 ID 升序加行锁，
			// 在检查官方/发现/社区保护引用前串行化资源状态，消除 TOCTOU 竞态。
			var resources []model.Resource
			if err := tx.Select("id").Where("id IN ?", resourceIDs).Order("id").Clauses(clause.Locking{Strength: "UPDATE"}).Find(&resources).Error; err != nil {
				return err
			}
		}
		txRepo := New(tx)
		if len(resourceIDs) > 0 {
			retained, err := txRepo.OfficialRecommendationResourceIDs(resourceIDs...)
			if err != nil {
				return err
			}
			for _, resourceID := range resourceIDs {
				if _, exists := retained[resourceID]; exists {
					return ErrOfficialResourceReferenced
				}
			}
			discoverRetained, err := txRepo.DiscoverProtectedResourceIDs(resourceIDs...)
			if err != nil {
				return err
			}
			for _, resourceID := range resourceIDs {
				if _, exists := discoverRetained[resourceID]; exists {
					return ErrDiscoverResourceReferenced
				}
			}
			linghuaRetained, err := txRepo.ProtectedLinghuaResourceIDs(resourceIDs)
			if err != nil {
				return err
			}
			for _, resourceID := range resourceIDs {
				if _, exists := linghuaRetained[resourceID]; exists {
					return ErrLinghuaResourceReferenced
				}
			}
			if hasTableCached(tx, &model.ArkPortraitAsset{}) {
				matched, err := hasAnyMatchingRow(tx.Model(&model.ArkPortraitAsset{}).Where("resource_id IN ?", resourceIDs))
				if err != nil {
					return err
				}
				if matched {
					return ErrResourceCleanupStillReferenced
				}
			}
			if hasTableCached(tx, &model.UserAppearance{}) {
				matched, err := hasAnyMatchingRow(tx.Model(&model.UserAppearance{}).Where("assistant_resource_id IN ?", resourceIDs))
				if err != nil {
					return err
				}
				if matched {
					return ErrSiteResourceReferenced
				}
			}
			if hasTableCached(tx, &model.Announcement{}) {
				matched, err := hasAnyMatchingRow(tx.Model(&model.Announcement{}).Where("image_resource_id IN ?", resourceIDs))
				if err != nil {
					return err
				}
				if matched {
					return ErrSiteResourceReferenced
				}
			}
			if hasTableCached(tx, &model.WorkbenchTool{}) {
				matched, err := hasAnyMatchingRow(tx.Model(&model.WorkbenchTool{}).
					Where("(icon_resource_id IN ? OR cover_resource_id IN ?) AND enabled = ?", resourceIDs, resourceIDs, true))
				if err != nil {
					return err
				}
				if matched {
					return ErrSiteResourceReferenced
				}
			}
			if hasTableCached(tx, &model.SystemSetting{}) {
				var appearanceSetting model.SystemSetting
				if err := tx.Select("value_json").Where("key = ?", "appearance").First(&appearanceSetting).Error; err == nil && appearanceSetting.ValueJSON != "" {
					for _, resourceID := range resourceIDs {
						if strings.Contains(appearanceSetting.ValueJSON, resourceID) {
							return ErrSiteResourceReferenced
						}
					}
				} else if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
					return err
				}
			}
			if err := requireNoDramaDeleteResourceReferences(tx, []string{userID}, resourceIDs, ErrResourceCleanupStillReferenced); err != nil {
				return err
			}
			if hasTableCached(tx, &model.Asset{}) {
				matched, err := hasAnyRemainingAssetResourceReference(tx, userID, assetIDs, resourceIDs)
				if err != nil {
					return err
				}
				if matched {
					return ErrResourceCleanupStillReferenced
				}
			}
			// 任务可能在首次检查后重新入队，必须在资源锁内复查，再移除历史索引。
			references, err := txRepo.taskResourceReferences(userID, resourceIDs)
			if err != nil {
				return err
			}
			for _, reference := range references {
				if reference.BlocksAssetDelete() {
					return ErrResourceCleanupStillReferenced
				}
			}
			if deleteReferencedResources {
				// 彻底删除只移除历史索引，保留快照正文供恢复时修复失效媒体。
				if err := tx.Where("resource_id IN ?", resourceIDs).Delete(&model.CanvasSnapshotResource{}).Error; err != nil {
					return err
				}
			} else if err := txRepo.RequireNoCanvasHistoryReferences(resourceIDs); err != nil {
				return err
			}
		}
		versionIDs := tx.Model(&model.AssetVersion{}).Select("id").Where("asset_id IN ?", assetIDs)
		if err := tx.Where("asset_version_id IN (?)", versionIDs).Delete(&model.ShotAssetReference{}).Error; err != nil {
			return err
		}
		if err := tx.Where("asset_version_id IN (?)", versionIDs).Delete(&model.CharacterVoiceBinding{}).Error; err != nil {
			return err
		}
		if err := tx.Where("asset_version_id IN (?)", versionIDs).Delete(&model.AssetRepresentation{}).Error; err != nil {
			return err
		}
		if hasTableCached(tx, &model.OfficialAssetImport{}) {
			if err := tx.Where("asset_id IN ?", assetIDs).Delete(&model.OfficialAssetImport{}).Error; err != nil {
				return err
			}
		}
		if err := tx.Where("asset_id IN ?", assetIDs).Delete(&model.ProjectAssetLink{}).Error; err != nil {
			return err
		}
		if err := tx.Where("resolved_asset_id IN ?", assetIDs).Delete(&model.ProjectAssetCandidate{}).Error; err != nil {
			return err
		}
		if err := tx.Where("asset_id IN ?", assetIDs).Delete(&model.AssetVersion{}).Error; err != nil {
			return err
		}
		if err := tx.Delete(&model.Asset{}, "id IN ? AND user_id = ?", assetIDs, userID).Error; err != nil {
			return err
		}
		if len(deletionJobs) > 0 {
			if err := tx.Create(&deletionJobs).Error; err != nil {
				return err
			}
		}
		if len(resourceIDs) == 0 {
			return nil
		}
		if err := tx.Where("resource_id IN ?", resourceIDs).Delete(&model.ArkPrivateAssetBinding{}).Error; err != nil {
			return err
		}
		return tx.Where("user_id = ? AND id IN ?", userID, resourceIDs).Delete(&model.Resource{}).Error
	})
}

func hasAnyRemainingAssetResourceReference(tx *gorm.DB, userID string, excludingAssetIDs []string, resourceIDs []string) (bool, error) {
	const chunkSize = 16
	dialect := tx.Dialector.Name()
	for start := 0; start < len(resourceIDs); start += chunkSize {
		end := min(start+chunkSize, len(resourceIDs))
		cond, args := whereDocumentDeleteIDsMatch(dialect, "payload_json", resourceIDs[start:end])
		query := tx.Model(&model.Asset{}).Where("user_id = ?", userID)
		if len(excludingAssetIDs) > 0 {
			query = query.Where("id NOT IN ?", excludingAssetIDs)
		}
		matched, err := hasVerifiedDocumentDeleteReference(query.Where(cond, args...), "payload_json", resourceIDs[start:end])
		if err != nil || matched {
			return matched, err
		}
	}
	return false, nil
}
