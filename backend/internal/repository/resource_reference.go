package repository

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"

	"yingce/backend/internal/model"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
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
	var versions []model.AssetVersion
	err := r.db.Where("asset_id IN ?", assetIDs).Find(&versions).Error
	return versions, err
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
	var representations []model.AssetRepresentation
	if err := r.db.Where("asset_version_id IN ?", versionIDs).Find(&representations).Error; err != nil {
		return nil, nil, err
	}
	return versions, representations, nil
}

// OtherAssetResourceReferences 只查询整批删除范围之外的素材，不扫描任务和画布。
func (r *Repository) OtherAssetResourceReferences(userID string, excludedAssetIDs []string) (ResourceReferenceSnapshot, error) {
	snapshot := ResourceReferenceSnapshot{}
	var assets []model.Asset
	if err := r.db.Where("user_id = ? AND id NOT IN ?", userID, excludedAssetIDs).Find(&assets).Error; err != nil {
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

func (r *Repository) ResourceReferenceSnapshotExcludingAssets(userID string, excludingAssetIDs []string, resourceIDs []string) (ResourceReferenceSnapshot, error) {
	snapshot := ResourceReferenceSnapshot{Documents: []ResourceReferenceDocument{}, Direct: []ResourceDirectReference{}}
	_, team := model.TeamIDFromContentKey(userID)
	if len(resourceIDs) == 0 && (!team || len(excludingAssetIDs) == 0) {
		return snapshot, nil
	}
	history, err := r.CanvasHistoryResourceReferences(resourceIDs)
	if err != nil {
		return snapshot, err
	}
	snapshot.Direct = append(snapshot.Direct, history...)
	var links []model.CreationConversationResource
	if err := r.db.Where("user_id = ? AND resource_id IN ?", userID, resourceIDs).Find(&links).Error; err != nil {
		return snapshot, err
	}
	for _, link := range links {
		snapshot.Direct = append(snapshot.Direct, ResourceDirectReference{Kind: "创作对话", ID: link.ConversationID, Title: "创作历史中的媒体", ResourceID: link.ResourceID})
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
	var leases []model.CloudAgentResourceLease
	if err := r.db.Where("user_id = ? AND resource_id IN ? AND expires_at > ?", userID, resourceIDs, time.Now()).Find(&leases).Error; err != nil {
		return snapshot, err
	}
	for _, lease := range leases {
		snapshot.Direct = append(snapshot.Direct, ResourceDirectReference{Kind: "Agent 待执行引用", ID: lease.OwnerID, Title: "已准备的生成输入", ResourceID: lease.ResourceID})
	}

	var toolRecords []model.Tool
	if err := r.db.Where("owner_id = ?", userID).Find(&toolRecords).Error; err != nil {
		return snapshot, err
	}
	for _, tool := range toolRecords {
		var extra []string
		if tool.ExtraInfoJSON != "" {
			if err := json.Unmarshal([]byte(tool.ExtraInfoJSON), &extra); err != nil {
				return snapshot, err
			}
		}
		payload, err := json.Marshal(map[string]any{"coverUrl": tool.Cover, "url": tool.MediaURL, "referenceUrls": extra})
		if err != nil {
			return snapshot, err
		}
		snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "工具", ID: strconv.FormatInt(tool.ID, 10), Title: tool.Label, PrimaryJSON: string(payload)})
	}
	var workbenchTools []model.WorkbenchTool
	if err := r.db.Where("(icon_resource_id IN ? OR cover_resource_id IN ?) AND enabled = ?", resourceIDs, resourceIDs, true).Find(&workbenchTools).Error; err != nil {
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

	var assets []model.Asset
	assetQuery := r.db.Where("user_id = ?", userID)
	if len(excludingAssetIDs) > 0 {
		assetQuery = assetQuery.Where("id NOT IN ?", excludingAssetIDs)
	}
	if err := assetQuery.Find(&assets).Error; err != nil {
		return snapshot, err
	}
	for _, asset := range assets {
		snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "素材", ID: asset.ID, Title: asset.Title, PrimaryJSON: asset.PayloadJSON})
	}

	var canvases []model.CanvasProject
	if err := r.db.Where("user_id = ?", userID).Find(&canvases).Error; err != nil {
		return snapshot, err
	}
	for _, canvas := range canvases {
		snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "画布", ID: canvas.ID, Title: canvas.Title, PrimaryJSON: canvas.PayloadJSON})
	}
	if team && len(excludingAssetIDs) != 0 {
		var snapshots []model.CanvasSnapshot
		if err := r.db.Select("id, title, payload_json").Where("user_id = ? AND payload_json LIKE ?", userID, `%"assetId"%`).Find(&snapshots).Error; err != nil {
			return snapshot, err
		}
		for _, row := range snapshots {
			snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "画布历史", ID: row.ID, Title: row.Title, PrimaryJSON: row.PayloadJSON})
		}
		var messages []ResourceReferenceDocument
		err := r.db.Table("creation_conversation_messages AS m").Select("m.conversation_id AS id, c.title, m.payload_json AS primary_json").
			Joins("JOIN creation_conversations AS c ON c.user_id = m.user_id AND c.id = m.conversation_id").
			Where("m.user_id = ? AND c.deleted = ? AND m.deleted = ? AND m.payload_json LIKE ?", userID, false, false, `%"assetId"%`).Scan(&messages).Error
		if err != nil {
			return snapshot, err
		}
		for _, message := range messages {
			message.Kind = "创作对话"
			snapshot.Documents = append(snapshot.Documents, message)
		}
	}

	if team && len(excludingAssetIDs) > 0 && excludingAssetIDs[0] != "" {
		// Team asset deletion also needs assetId references in the task documents.
		var tasks []model.Task
		if err := r.db.Select("id", "prompt", "status", "input_json", "result_json").Where("user_id = ?", userID).Find(&tasks).Error; err != nil {
			return snapshot, err
		}
		for _, task := range tasks {
			snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "任务", ID: task.ID, Title: task.Prompt, PrimaryJSON: task.InputJSON, SecondaryJSON: task.ResultJSON, TaskStatus: task.Status})
		}
	} else {
		references, err := r.taskResourceReferences(userID, resourceIDs)
		if err != nil {
			return snapshot, err
		}
		snapshot.Direct = append(snapshot.Direct, references...)
	}

	var runs []model.CreationRun
	if err := r.db.Where("user_id = ?", userID).Find(&runs).Error; err != nil {
		return snapshot, err
	}
	for _, run := range runs {
		snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "创作会话", ID: run.ID, Title: "智能创作", PrimaryJSON: run.StateJSON, SecondaryJSON: run.ApprovedOperationsJSON})
	}
	var submissions []model.CreationSubmission
	if err := r.db.Where("user_id = ? AND revoked_at IS NULL", userID).Find(&submissions).Error; err != nil {
		return snapshot, err
	}
	for _, submission := range submissions {
		snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "创作执行项", ID: submission.ID, Title: submission.ItemKey, PrimaryJSON: submission.RequestJSON})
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
			conditions := make([]string, 0, len(batch))
			args := make([]any, 0, len(batch))
			for _, rid := range batch {
				conditions = append(conditions, "payload LIKE ?")
				args = append(args, "%"+rid+"%")
			}
			q = q.Where(strings.Join(conditions, " OR "), args...)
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
	if len(resourceIDs) == 0 {
		if err := scanTaskLogs(nil); err != nil {
			return snapshot, err
		}
	} else {
		const taskLogChunkSize = 100
		for start := 0; start < len(resourceIDs); start += taskLogChunkSize {
			end := min(start+taskLogChunkSize, len(resourceIDs))
			if err := scanTaskLogs(resourceIDs[start:end]); err != nil {
				return snapshot, err
			}
		}
	}

	var results []struct {
		model.Result
		TaskStatus model.TaskStatus
	}
	if err := r.db.Table("results").
		Select("results.id, results.kind, results.url, results.payload, COALESCE(tasks.status, '') AS task_status").
		Joins("LEFT JOIN tasks ON tasks.id = results.task_id AND tasks.user_id = results.user_id").
		Where("results.user_id = ?", userID).Scan(&results).Error; err != nil {
		return snapshot, err
	}
	for _, result := range results {
		snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "任务结果", ID: result.ID, Title: result.Kind, PrimaryJSON: result.URL, SecondaryJSON: result.Payload, TaskStatus: result.TaskStatus})
	}

	var projects []model.Project
	if err := r.db.Where("user_id = ?", userID).Find(&projects).Error; err != nil {
		return snapshot, err
	}
	for _, project := range projects {
		snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "项目", ID: project.ID, Title: project.Name, PrimaryJSON: project.StyleProfileJSON})
		if project.CoverResourceID != "" && slices.Contains(resourceIDs, project.CoverResourceID) {
			snapshot.Direct = append(snapshot.Direct, ResourceDirectReference{Kind: "项目主图", ID: project.ID, Title: project.Name, ResourceID: project.CoverResourceID})
		}
	}

	var ecommerceProjects []model.EcommerceProject
	if err := r.db.Where("user_id = ?", userID).Find(&ecommerceProjects).Error; err != nil {
		return snapshot, err
	}
	for _, project := range ecommerceProjects {
		snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "电商项目", ID: project.ID, Title: project.Name, PrimaryJSON: project.DraftJSON, SecondaryJSON: project.PlanJSON})
	}
	var styles []model.StyleProfile
	if err := r.db.Where("user_id = ?", userID).Find(&styles).Error; err != nil {
		return snapshot, err
	}
	for _, style := range styles {
		snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "风格", ID: style.ID, Title: style.Name, PrimaryJSON: style.CoverURL, SecondaryJSON: style.ProfileJSON})
	}

	type joinedDocument struct {
		ID            string
		Title         string
		PrimaryJSON   string
		SecondaryJSON string
	}
	var versions []joinedDocument
	versionQuery := r.db.Table("asset_versions").
		Select("asset_versions.id, assets.title, asset_versions.definition_json AS primary_json").
		Joins("JOIN assets ON assets.id = asset_versions.asset_id").
		Where("assets.user_id = ?", userID)
	if len(excludingAssetIDs) > 0 {
		versionQuery = versionQuery.Where("assets.id NOT IN ?", excludingAssetIDs)
	}
	if err := versionQuery.Scan(&versions).Error; err != nil {
		return snapshot, err
	}
	for _, version := range versions {
		snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "素材", ID: version.ID, Title: version.Title, PrimaryJSON: version.PrimaryJSON})
	}

	var candidates []joinedDocument
	candidateQuery := r.db.Table("project_asset_candidates").
		Select("project_asset_candidates.id, projects.name AS title, project_asset_candidates.details_json AS primary_json").
		Joins("JOIN projects ON projects.id = project_asset_candidates.project_id").
		Where("projects.user_id = ?", userID)
	if err := candidateQuery.Scan(&candidates).Error; err != nil {
		return snapshot, err
	}
	for _, candidate := range candidates {
		snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "项目", ID: candidate.ID, Title: candidate.Title, PrimaryJSON: candidate.PrimaryJSON})
	}

	var steps []joinedDocument
	stepQuery := r.db.Table("workflow_step_instances").
		Select("workflow_step_instances.id, workflow_step_instances.name AS title, workflow_step_instances.input_json AS primary_json, workflow_step_instances.output_json AS secondary_json").
		Joins("JOIN workflow_instances ON workflow_instances.id = workflow_step_instances.workflow_instance_id").
		Joins("JOIN projects ON projects.id = workflow_instances.project_id").
		Where("projects.user_id = ?", userID)
	if err := stepQuery.Scan(&steps).Error; err != nil {
		return snapshot, err
	}
	for _, step := range steps {
		snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "工作流", ID: step.ID, Title: step.Title, PrimaryJSON: step.PrimaryJSON, SecondaryJSON: step.SecondaryJSON})
	}

	var shotArtifacts []joinedDocument
	artifactDocumentQuery := r.db.Table("shot_artifacts").
		Select("shot_artifacts.id, shots.title, shot_artifacts.metadata_json AS primary_json").
		Joins("JOIN shots ON shots.id = shot_artifacts.shot_id").
		Joins("JOIN projects ON projects.id = shots.project_id").
		Where("projects.user_id = ?", userID)
	if err := artifactDocumentQuery.Scan(&shotArtifacts).Error; err != nil {
		return snapshot, err
	}
	for _, artifact := range shotArtifacts {
		snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "镜头产物", ID: artifact.ID, Title: artifact.Title, PrimaryJSON: artifact.PrimaryJSON})
	}

	type joinedRepresentation struct {
		ID           string
		Title        string
		ResourceID   string
		MetadataJSON string
	}
	var representations []joinedRepresentation
	representationQuery := r.db.Table("asset_representations").
		Select("asset_representations.id, assets.title, asset_representations.resource_id, asset_representations.metadata_json").
		Joins("JOIN asset_versions ON asset_versions.id = asset_representations.asset_version_id").
		Joins("JOIN assets ON assets.id = asset_versions.asset_id").
		Where("assets.user_id = ?", userID)
	if len(excludingAssetIDs) > 0 {
		representationQuery = representationQuery.Where("assets.id NOT IN ?", excludingAssetIDs)
	}
	if err := representationQuery.Scan(&representations).Error; err != nil {
		return snapshot, err
	}
	for _, representation := range representations {
		snapshot.Direct = append(snapshot.Direct, ResourceDirectReference{Kind: "素材", ID: representation.ID, Title: representation.Title, ResourceID: representation.ResourceID})
		snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "素材", ID: representation.ID, Title: representation.Title, PrimaryJSON: representation.MetadataJSON})
	}

	var voices []model.VoiceProfile
	if err := r.db.Where("user_id = ? AND sample_resource_id IN ?", userID, resourceIDs).Find(&voices).Error; err != nil {
		return snapshot, err
	}
	for _, voice := range voices {
		snapshot.Direct = append(snapshot.Direct, ResourceDirectReference{Kind: "声音", ID: voice.ID, Title: voice.Name, ResourceID: voice.SampleResourceID})
	}

	type joinedShotArtifact struct {
		ID         string
		Title      string
		ResourceID string
	}
	var artifacts []joinedShotArtifact
	if err := r.db.Table("shot_artifacts").
		Select("shot_artifacts.id, shots.title, shot_artifacts.resource_id").
		Joins("JOIN shots ON shots.id = shot_artifacts.shot_id").
		Joins("JOIN projects ON projects.id = shots.project_id").
		Where("projects.user_id = ? AND shot_artifacts.resource_id IN ?", userID, resourceIDs).
		Scan(&artifacts).Error; err != nil {
		return snapshot, err
	}
	for _, artifact := range artifacts {
		snapshot.Direct = append(snapshot.Direct, ResourceDirectReference{Kind: "镜头产物", ID: artifact.ID, Title: artifact.Title, ResourceID: artifact.ResourceID})
	}

	var announcements []model.Announcement
	if err := r.db.Where("created_by = ? AND image_resource_id IN ?", userID, resourceIDs).Find(&announcements).Error; err != nil {
		return snapshot, err
	}
	for _, announcement := range announcements {
		snapshot.Direct = append(snapshot.Direct, ResourceDirectReference{Kind: "公告", ID: announcement.ID, Title: announcement.Title, ResourceID: announcement.ImageResourceID})
	}

	var announcementDrafts []model.AnnouncementImageDraft
	if err := r.db.Where("user_id = ? AND resource_id IN ?", userID, resourceIDs).Find(&announcementDrafts).Error; err != nil {
		return snapshot, err
	}
	for _, draft := range announcementDrafts {
		snapshot.Direct = append(snapshot.Direct, ResourceDirectReference{Kind: "公告草稿", ID: draft.ResourceID, ResourceID: draft.ResourceID})
	}

	// 反馈附件只记录在 user_feedbacks.attachments 中，不进入素材或画布；漏掉会被孤儿清理删除，后台收件箱无法查看。
	var feedbacks []model.UserFeedback
	if err := r.db.Select("id", "title", "attachments").Where("user_id = ? AND attachments <> ? AND attachments <> ?", userID, "", "[]").Find(&feedbacks).Error; err != nil {
		return snapshot, err
	}
	for _, feedback := range feedbacks {
		snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: FeedbackResourceReferenceKind, ID: feedback.ID, Title: feedback.Title, PrimaryJSON: feedback.Attachments})
	}

	if hasTableCached(r.db, &model.EcommerceAgentRun{}) {
		var agentRuns []model.EcommerceAgentRun
		if err := r.db.Select("id", "project_id", "canvas_json").Where("user_id = ?", userID).Find(&agentRuns).Error; err != nil {
			return snapshot, err
		}
		for _, run := range agentRuns {
			if raw := strings.TrimSpace(run.CanvasJSON); raw != "" && raw != "{}" {
				snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "电商出图画布", ID: run.ID, Title: run.ProjectID, PrimaryJSON: raw})
			}
		}
	}
	if hasTableCached(r.db, &model.EcommerceAgentPage{}) && hasTableCached(r.db, &model.EcommerceAgentRun{}) {
		type joinedAgentPage struct {
			ID    string
			Title string
			URL   string
		}
		var agentPages []joinedAgentPage
		if err := r.db.Table("ecommerce_agent_pages").
			Select("ecommerce_agent_pages.id, ecommerce_agent_pages.title, ecommerce_agent_pages.url").
			Joins("JOIN ecommerce_agent_runs ON ecommerce_agent_runs.id = ecommerce_agent_pages.run_id").
			Where("ecommerce_agent_runs.user_id = ? AND ecommerce_agent_pages.url <> ?", userID, "").
			Scan(&agentPages).Error; err != nil {
			return snapshot, err
		}
		for _, page := range agentPages {
			snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "电商出图页面", ID: page.ID, Title: page.Title, PrimaryJSON: page.URL})
		}
	}
	if hasTableCached(r.db, &model.EcommerceAgentCanvasVersion{}) {
		var versions []model.EcommerceAgentCanvasVersion
		if err := r.db.Select("id", "project_id", "canvas_json").Where("user_id = ?", userID).Find(&versions).Error; err != nil {
			return snapshot, err
		}
		for _, version := range versions {
			if raw := strings.TrimSpace(version.CanvasJSON); raw != "" && raw != "{}" {
				snapshot.Documents = append(snapshot.Documents, ResourceReferenceDocument{Kind: "电商画布版本", ID: version.ID, Title: version.ProjectID, PrimaryJSON: raw})
			}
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
	return r.db.Transaction(func(tx *gorm.DB) error {
		logReferences, err := New(tx).APICallLogResourceReferences(userID, resourceIDs)
		if err != nil {
			return err
		}
		if len(logReferences) > 0 {
			return ErrAdminResourceStillReferenced
		}
		var ownedAssets []model.Asset
		query := tx.Where("user_id = ? AND id IN ?", userID, assetIDs).Order("id")
		if r.Dialect() == "postgres" {
			query = query.Clauses(clause.Locking{Strength: "UPDATE"})
		}
		if err := query.Find(&ownedAssets).Error; err != nil {
			return err
		}
		if len(assetIDs) == 0 || len(ownedAssets) != len(assetIDs) {
			return gorm.ErrRecordNotFound
		}
		retained, err := New(tx).OfficialRecommendationResourceIDs()
		if err != nil {
			return err
		}
		for _, resourceID := range resourceIDs {
			if _, exists := retained[resourceID]; exists {
				return ErrOfficialResourceReferenced
			}
		}
		if deleteReferencedResources {
			// 彻底删除：移除被删资源的画布历史索引，让删除 worker 可以释放物理对象；
			// 历史快照正文保留，恢复该版本时由画布断链修复处理失效媒体。
			if len(resourceIDs) > 0 {
				// 与历史快照写入串行化，避免清除索引后又插入外键引用。
				if r.Dialect() == "postgres" {
					var resources []model.Resource
					if err := tx.Select("id").Where("id IN ?", resourceIDs).Order("id").Clauses(clause.Locking{Strength: "UPDATE"}).Find(&resources).Error; err != nil {
						return err
					}
				}
				if err := tx.Where("resource_id IN ?", resourceIDs).Delete(&model.CanvasSnapshotResource{}).Error; err != nil {
					return err
				}
			}
		} else {
			if err := New(tx).RequireNoCanvasHistoryReferences(resourceIDs); err != nil {
				return err
			}
			references, err := New(tx).taskResourceReferences(userID, resourceIDs)
			if err != nil {
				return err
			}
			for _, reference := range references {
				if reference.BlocksAssetDelete() {
					return ErrResourceCleanupStillReferenced
				}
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
