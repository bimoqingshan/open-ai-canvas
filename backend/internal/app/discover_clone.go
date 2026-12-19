package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"yingce/backend/internal/assets"
	"yingce/backend/internal/canvas"
	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"

	"gorm.io/gorm"
)

const (
	discoverCloneFolderName = "发现复刻"
	discoverCloneGlobalMax  = 4
	discoverClonePerUserMax = 2
)

var (
	discoverCloneSlots     = make(chan struct{}, discoverCloneGlobalMax)
	discoverCloneUserMu    sync.Mutex
	discoverCloneUserCount = map[string]int{}
)

func acquireDiscoverCloneSlot(userID string) (func(), bool) {
	discoverCloneUserMu.Lock()
	if discoverCloneUserCount[userID] >= discoverClonePerUserMax {
		discoverCloneUserMu.Unlock()
		return nil, false
	}
	select {
	case discoverCloneSlots <- struct{}{}:
		discoverCloneUserCount[userID]++
		discoverCloneUserMu.Unlock()
		var once sync.Once
		return func() {
			once.Do(func() {
				discoverCloneUserMu.Lock()
				if discoverCloneUserCount[userID] <= 1 {
					delete(discoverCloneUserCount, userID)
				} else {
					discoverCloneUserCount[userID]--
				}
				discoverCloneUserMu.Unlock()
				<-discoverCloneSlots
			})
		}, true
	default:
		discoverCloneUserMu.Unlock()
		return nil, false
	}
}

type DiscoverCloneStatus struct {
	CloneID          string   `json:"cloneId"`
	DiscoverID       string   `json:"discoverId"`
	Status           string   `json:"status"`
	Progress         int      `json:"progress"`
	Stage            string   `json:"stage"`
	NewCanvasID      string   `json:"newCanvasId,omitempty"`
	CopiedAssetCount int      `json:"copiedAssetCount"`
	CopiedBytes      int64    `json:"copiedBytes"`
	CopiedAssetIDs   []string `json:"copiedAssetIds,omitempty"`
	Error            string   `json:"error,omitempty"`
}

func discoverCloneStatusFromModel(row *model.DiscoverCanvasClone) DiscoverCloneStatus {
	return DiscoverCloneStatus{
		CloneID:          row.ID,
		DiscoverID:       row.DiscoverID,
		Status:           row.Status,
		Progress:         row.Progress,
		Stage:            row.Stage,
		NewCanvasID:      row.NewCanvasID,
		CopiedAssetCount: row.CopiedAssetCount,
		CopiedBytes:      row.CopiedBytes,
		CopiedAssetIDs:   model.DecodeDiscoverStringSlice(row.CopiedAssetIDsJSON),
		Error:            row.Error,
	}
}

// StartDiscoverCanvasClone 执行「一键同款」（方案 A 物理/存储级深拷贝）：
// 1. 预检目标用户剩余存储容量；
// 2. 小体量模板直接同步完成，大模板交由 worker 异步执行并返回轮询任务；
// 3. 物理复制源 Resource、写入我的资产、重映射画布 JSON 并经过 ValidateCanvasMediaAssets 校验落库；
// 4. 任何步骤失败自动回收已复制的新对象，绝不留下幽灵文件。
func (s *Service) StartDiscoverCanvasClone(userID string, discoverID string) (DiscoverCloneStatus, error) {
	if s.IsDraining() {
		return DiscoverCloneStatus{}, WrapAppError(http.StatusServiceUnavailable, "服务正在重启维护，请稍后重试复刻", nil)
	}
	if strings.TrimSpace(userID) == "" {
		return DiscoverCloneStatus{}, Unauthorized("请先登录")
	}
	discover, err := s.repo.DiscoverCanvasByID(discoverID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return DiscoverCloneStatus{}, NotFound("发现画布不存在或已下架")
		}
		return DiscoverCloneStatus{}, err
	}
	if discover.Status != model.DiscoverCanvasStatusPublished {
		return DiscoverCloneStatus{}, NotFound("发现画布不存在或已下架")
	}

	resourceIDs := model.DecodeDiscoverStringSlice(discover.SnapshotResourceIDsJSON)
	srcResources, srcErr := s.discoverSnapshotResourcesBatch(discover, resourceIDs)
	if srcErr != nil {
		if errors.Is(srcErr, gorm.ErrRecordNotFound) {
			return DiscoverCloneStatus{}, NotFound("模板中的部分媒体资源不存在或无权访问")
		}
		return DiscoverCloneStatus{}, srcErr
	}
	srcByID := make(map[string]model.Resource, len(srcResources))
	var totalBytes int64
	orderedResources := make([]model.Resource, 0, len(srcResources))
	for _, res := range srcResources {
		if res.Status != model.ResourceStatusReady {
			return DiscoverCloneStatus{}, NotFound("模板中的部分媒体资源尚未就绪，暂无法复刻")
		}
		srcByID[res.ID] = res
		orderedResources = append(orderedResources, res)
		totalBytes += res.Size
	}
	for _, expectedID := range resourceIDs {
		if _, ok := srcByID[expectedID]; !ok {
			return DiscoverCloneStatus{}, NotFound("模板中的部分媒体资源已缺失，暂无法复刻")
		}
	}

	// 方案 A 存储容量预检与内存预留：串行持有存储锁并预占待复制体积，避免并发复刻超配额。
	var reservedPending int64
	var releasePendingOnce sync.Once
	releaseReservedPending := func() {
		releasePendingOnce.Do(func() {
			if reservedPending > 0 {
				s.decreasePendingStorage(userID, reservedPending)
				reservedPending = 0
			}
		})
	}
	pendingHandedOff := false
	defer func() {
		if !pendingHandedOff {
			releaseReservedPending()
		}
	}()
	if totalBytes > 0 {
		policy, policyErr := s.RuntimePolicy()
		if policyErr != nil {
			return DiscoverCloneStatus{}, policyErr
		}
		unlockStorage := s.lockUserStorage(userID)
		storedLimit, limitErr := s.storedFileLimit(userID, policy)
		if limitErr != nil {
			unlockStorage()
			return DiscoverCloneStatus{}, limitErr
		}
		usedBytes, usageErr := s.repo.UserStoredFileBytes(userID)
		if usageErr != nil {
			unlockStorage()
			return DiscoverCloneStatus{}, usageErr
		}
		reservedBytes, resErr := s.repo.UserPendingUploadReservationBytes(userID)
		if resErr != nil {
			unlockStorage()
			return DiscoverCloneStatus{}, resErr
		}
		if usedBytes+reservedBytes+s.pendingStorageBytes(userID)+totalBytes >= storedLimit {
			unlockStorage()
			return DiscoverCloneStatus{}, StorageCapacityExceeded(
				fmt.Sprintf("账号资源容量不足（本次复刻需 %s），请清理素材或购买存储空间", formatBytesReadable(totalBytes)),
			)
		}
		s.addPendingStorage(userID, totalBytes)
		reservedPending = totalBytes
		unlockStorage()
	}

	releaseSlot, ok := acquireDiscoverCloneSlot(userID)
	if !ok {
		return DiscoverCloneStatus{}, WrapAppError(http.StatusTooManyRequests, "当前复刻任务较多，请稍后再试", nil)
	}
	slotHandedOff := false
	defer func() {
		if !slotHandedOff {
			releaseSlot()
		}
	}()

	now := time.Now().UTC()
	clone := &model.DiscoverCanvasClone{
		ID:         newID(),
		DiscoverID: discover.ID,
		UserID:     userID,
		Status:     model.DiscoverCloneStatusRunning,
		Progress:   5,
		Stage:      "正在准备画布与素材复刻",
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	if err := s.repo.CreateDiscoverCanvasClone(clone); err != nil {
		releaseReservedPending()
		return DiscoverCloneStatus{}, err
	}

	// 资源较少且体积可控时直接同步完成；多文件或大视频交由后台 worker 异步克隆避免 HTTP 超时。
	runInline := len(orderedResources) <= 3 && totalBytes <= 5*1024*1024
	if !runInline {
		drainCh := s.DrainSignal()
		started := s.runWorkerTask(func() {
			defer releaseSlot()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			go func() {
				select {
				case <-drainCh:
					cancel()
				case <-ctx.Done():
				}
			}()
			_ = s.executeDiscoverCanvasClone(ctx, userID, discover, clone, orderedResources, reservedPending)
		})
		if started {
			slotHandedOff = true
			pendingHandedOff = true
			return discoverCloneStatusFromModel(clone), nil
		}
		releaseReservedPending()
		_ = s.repo.UpdateDiscoverCanvasCloneFields(clone.ID, map[string]any{
			"status":     model.DiscoverCloneStatusFailed,
			"stage":      "服务繁忙或正在维护，请稍后重试",
			"error":      "service unavailable",
			"updated_at": time.Now().UTC(),
		})
		return DiscoverCloneStatus{}, WrapAppError(http.StatusServiceUnavailable, "服务正在重启维护或任务繁忙，请稍后重试复刻", nil)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	drainCh := s.DrainSignal()
	go func() {
		select {
		case <-drainCh:
			cancel()
		case <-ctx.Done():
		}
	}()
	pendingHandedOff = true
	if err := s.executeDiscoverCanvasClone(ctx, userID, discover, clone, orderedResources, reservedPending); err != nil {
		return DiscoverCloneStatus{}, err
	}
	latest, err := s.repo.DiscoverCanvasCloneForUser(userID, clone.ID)
	if err != nil {
		return discoverCloneStatusFromModel(clone), nil
	}
	return discoverCloneStatusFromModel(latest), nil
}

func (s *Service) GetDiscoverCanvasClone(userID string, cloneID string) (DiscoverCloneStatus, error) {
	if strings.TrimSpace(userID) == "" {
		return DiscoverCloneStatus{}, Unauthorized("请先登录")
	}
	clone, err := s.repo.DiscoverCanvasCloneForUser(userID, cloneID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return DiscoverCloneStatus{}, NotFound("复刻任务不存在")
		}
		return DiscoverCloneStatus{}, err
	}
	return discoverCloneStatusFromModel(clone), nil
}

func (s *Service) executeDiscoverCanvasClone(
	ctx context.Context,
	userID string,
	discover *model.DiscoverCanvas,
	clone *model.DiscoverCanvasClone,
	srcResources []model.Resource,
	reservedPending int64,
) (cloneErr error) {
	createdResources := make([]*model.Resource, 0, len(srcResources))
	defer func() {
		if reservedPending > 0 {
			s.decreasePendingStorage(userID, reservedPending)
			reservedPending = 0
		}
		if cloneErr != nil {
			s.cleanupCopiedDiscoverResources(userID, createdResources)
			_ = s.repo.UpdateDiscoverCanvasCloneFields(clone.ID, map[string]any{
				"status":     model.DiscoverCloneStatusFailed,
				"stage":      "复刻失败，已回滚临时资源",
				"error":      cloneErr.Error(),
				"updated_at": time.Now().UTC(),
			})
		}
	}()

	resourceMap := make(map[string]*model.Resource, len(srcResources))
	var copiedBytes int64
	total := len(srcResources)

	for index, src := range srcResources {
		progress := 10
		if total > 0 {
			progress = 10 + ((index * 65) / total)
		}
		_ = s.repo.UpdateDiscoverCanvasCloneFields(clone.ID, map[string]any{
			"progress":   progress,
			"stage":      fmt.Sprintf("正在拷贝素材 (%d/%d)", index+1, total),
			"updated_at": time.Now().UTC(),
		})

		if err := ctx.Err(); err != nil {
			return WrapAppError(http.StatusServiceUnavailable, "服务正在维护，复刻已取消", err)
		}
		copied, copyErr := s.copyDiscoverResource(ctx, userID, src)
		if copyErr != nil {
			return copyErr
		}
		if release := min(src.Size, reservedPending); release > 0 {
			s.decreasePendingStorage(userID, release)
			reservedPending -= release
		}
		createdResources = append(createdResources, copied)
		resourceMap[src.ID] = copied
		copiedBytes += copied.Size
	}

	_ = s.repo.UpdateDiscoverCanvasCloneFields(clone.ID, map[string]any{
		"progress":   82,
		"stage":      "正在写入我的资产并重映射画布节点",
		"updated_at": time.Now().UTC(),
	})

	folderID := s.ensureDiscoverCloneFolderID(userID)
	now := time.Now().UTC()

	assetsToCreate := make([]*model.Asset, 0, len(createdResources))
	versionsToCreate := make([]*model.AssetVersion, 0, len(createdResources))
	repsToCreate := make([]*model.AssetRepresentation, 0, len(createdResources))
	assetByNewResourceID := make(map[string]*model.Asset, len(createdResources))
	versionByNewResourceID := make(map[string]*model.AssetVersion, len(createdResources))
	copiedAssetIDs := make([]string, 0, len(createdResources))

	for index, newRes := range createdResources {
		assetKind := discoverAssetKindForResource(newRes.Kind)
		if assetKind == "" {
			continue
		}
		asset, version, rep, buildErr := buildDiscoverClonedAsset(userID, folderID, discover, newRes, assetKind, index+1, now)
		if buildErr != nil {
			return buildErr
		}
		assetsToCreate = append(assetsToCreate, asset)
		versionsToCreate = append(versionsToCreate, version)
		repsToCreate = append(repsToCreate, rep)
		assetByNewResourceID[newRes.ID] = asset
		versionByNewResourceID[newRes.ID] = version
		copiedAssetIDs = append(copiedAssetIDs, asset.ID)
	}

	newCanvasID := newID()
	cloneTitle := strings.TrimSpace(discover.Title)
	if cloneTitle == "" {
		cloneTitle = "发现画布"
	}
	cloneTitle = cloneTitle + " 副本"

	remappedBytes, err := remapDiscoverSnapshotForUser(
		discover.SnapshotPayloadJSON,
		newCanvasID,
		cloneTitle,
		resourceMap,
		assetByNewResourceID,
		versionByNewResourceID,
		now,
	)
	if err != nil {
		return err
	}

	project := &model.CanvasProject{
		ID:          newCanvasID,
		UserID:      userID,
		Title:       cloneTitle,
		PayloadJSON: string(remappedBytes),
		Revision:    0,
		CreatedAt:   now,
		UpdatedAt:   now,
	}

	_ = s.repo.UpdateDiscoverCanvasCloneFields(clone.ID, map[string]any{
		"progress":   92,
		"stage":      "正在校验画布与素材完整性",
		"updated_at": time.Now().UTC(),
	})

	policy, err := s.RuntimePolicy()
	if err != nil {
		return err
	}
	unlockStorage := s.lockUserStorage(userID)
	defer unlockStorage()

	copiedAssetIDsJSON := model.EncodeDiscoverStringSlice(copiedAssetIDs)
	err = s.repo.CommitDiscoverCloneSuccess(
		discover.ID,
		clone.ID,
		newCanvasID,
		assetsToCreate,
		versionsToCreate,
		repsToCreate,
		project,
		copiedBytes,
		copiedAssetIDsJSON,
		func(tx *repository.Repository) error {
			usage, usageErr := tx.UserStructuredStorageUsage(userID)
			if usageErr != nil {
				return usageErr
			}
			if policy.Resource.AssetCount > 0 && usage.AssetCount > int64(policy.Resource.AssetCount) {
				return QuotaExceeded(fmt.Sprintf("账号素材数量已达到 %d 个上限，请清理素材后再试", policy.Resource.AssetCount))
			}
			if err := validateStructuredStorageQuotaWithPolicy(usage, "canvas", true, int64(len(project.PayloadJSON)), policy.Resource); err != nil {
				return err
			}
			return canvas.New(tx, nil).ValidateCanvasMediaAssets(userID, remappedBytes)
		},
	)
	if err != nil {
		return err
	}
	s.storageUsageCache.invalidate(userID)
	s.recordActivity(userID, "asset", len(assetsToCreate))
	return nil
}

func (s *Service) discoverSnapshotResourcesBatch(row *model.DiscoverCanvas, resourceIDs []string) ([]model.Resource, error) {
	if len(resourceIDs) == 0 {
		return nil, nil
	}
	byID, err := s.repo.ResolvedResourcesByIDs(resourceIDs)
	if err != nil {
		return nil, err
	}
	resources := make([]model.Resource, 0, len(resourceIDs))
	seen := make(map[string]bool, len(resourceIDs))
	for _, resourceID := range resourceIDs {
		if seen[resourceID] {
			continue
		}
		seen[resourceID] = true
		resource := byID[resourceID]
		if resource == nil {
			return nil, gorm.ErrRecordNotFound
		}
		if resource.UserID == row.SourceUserID {
			resources = append(resources, *resource)
			continue
		}
		verified, verifyErr := s.discoverSnapshotResource(row, resourceID)
		if verifyErr != nil {
			return nil, verifyErr
		}
		resources = append(resources, *verified)
	}
	return resources, nil
}

const discoverS3CopyMaxBytes int64 = 5 << 30

func (s *Service) copyDiscoverResource(ctx context.Context, userID string, src model.Resource) (*model.Resource, error) {
	fileName := discoverCopiedFileName(src)
	copied, _, err := s.storeResourceWithWriter(
		userID,
		src.Kind,
		fileName,
		src.MimeType,
		src.Size,
		src.Width,
		src.Height,
		src.DurationMs,
		nil,
		nil,
		false,
		func(target *model.Resource, name string, _ io.Reader) (string, error) {
			if src.Provider != "local" && target.Provider != "local" && src.Size >= 0 && src.Size <= discoverS3CopyMaxBytes {
				if srcSetting, srcErr := s.ossSettingForResource(src.UserID, &src); srcErr == nil {
					if dstSetting, dstErr := s.ossSettingForResource(target.UserID, target); dstErr == nil {
						srcNorm := normalizeOSSSetting(srcSetting)
						dstNorm := normalizeOSSSetting(dstSetting)
						if (dstNorm.Provider == "s3" || dstNorm.Provider == "volcengine-tos") &&
							strings.EqualFold(srcNorm.Provider, dstNorm.Provider) &&
							strings.EqualFold(strings.TrimRight(srcNorm.Endpoint, "/"), strings.TrimRight(dstNorm.Endpoint, "/")) &&
							srcNorm.Bucket != "" && srcNorm.Bucket == dstNorm.Bucket &&
							srcNorm.AccessKeyID != "" && srcNorm.AccessKeyID == dstNorm.AccessKeyID {
							if etag, copyErr := copyS3ObjectContext(ctx, s.storageSettingWithRuntimePolicy(dstNorm), srcNorm.Bucket, src.ObjectKey, target.ObjectKey); copyErr == nil {
								return etag, nil
							}
						}
					}
				}
			}
			stream, openErr := s.openResourceRangeContext(ctx, src.UserID, &src, "")
			if openErr != nil {
				return "", fmt.Errorf("读取模板素材失败：%w", openErr)
			}
			defer stream.Body.Close()

			var reader io.Reader = stream.Body
			if _, seekable := stream.Body.(io.ReaderAt); !seekable && src.Size >= (6<<20) {
				tmp, tmpErr := s.createMediaStagingTemp("discover-clone-*", src.Size)
				if tmpErr == nil {
					tmpPath := tmp.Name()
					defer func() {
						_ = tmp.Close()
						_ = os.Remove(tmpPath)
					}()
					if _, copyErr := io.Copy(tmp, stream.Body); copyErr != nil {
						return "", fmt.Errorf("缓存模板大文件失败：%w", copyErr)
					}
					if _, seekErr := tmp.Seek(0, io.SeekStart); seekErr != nil {
						return "", seekErr
					}
					reader = tmp
				}
			}
			return s.storeResourceObject(target, name, reader)
		},
	)
	return copied, err
}

func (s *Service) cleanupCopiedDiscoverResources(userID string, resources []*model.Resource) {
	var pendingJobs []model.ResourceDeletionJob
	deletedAny := false
	for _, res := range resources {
		if res == nil {
			continue
		}
		if delErr := s.deleteStoredResourceObject(userID, res); delErr == nil {
			if s.repo.DeleteResource(userID, res.ID) == nil {
				deletedAny = true
			}
			continue
		}
		// 物理删除失败时在同一事务内删除 Resource 行并入队异步删除 outbox，防止幽灵记录永久占用账号容量。
		jobs := resourceDeletionJobs(userID, map[string]*model.Resource{res.ID: res})
		if err := s.repo.DeleteResourceAndEnqueueDeletionJobs(userID, res.ID, jobs); err == nil {
			deletedAny = true
			pendingJobs = append(pendingJobs, jobs...)
		}
	}
	if deletedAny {
		s.invalidateStorageStatus(userID)
	}
	if len(pendingJobs) > 0 {
		s.runWorkerTask(func() { s.drainResourceDeletionJobs(len(pendingJobs)) })
	}
}

func (s *Service) ensureDiscoverCloneFolderID(userID string) string {
	folders, err := s.repo.AssetFolders(userID)
	if err == nil {
		for _, folder := range folders {
			if folder.NameKey == discoverCloneFolderName || folder.Name == discoverCloneFolderName {
				return folder.ID
			}
		}
	}
	pos, err := s.repo.NextAssetFolderPosition(userID)
	if err != nil {
		return ""
	}
	now := time.Now().UTC()
	folder := model.AssetFolder{
		ID:        newID(),
		UserID:    userID,
		Name:      discoverCloneFolderName,
		NameKey:   discoverCloneFolderName,
		Position:  pos,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := s.repo.CreateAssetFolder(&folder); err != nil {
		// 并发创建同名分类时重查即可，不因目录创建失败阻断复刻。
		if folders, listErr := s.repo.AssetFolders(userID); listErr == nil {
			for _, existing := range folders {
				if existing.NameKey == discoverCloneFolderName {
					return existing.ID
				}
			}
		}
		return ""
	}
	return folder.ID
}

func discoverCopiedFileName(res model.Resource) string {
	ext := ""
	if exts, err := mime.ExtensionsByType(res.MimeType); err == nil && len(exts) > 0 {
		ext = exts[0]
	}
	if ext == "" {
		switch res.Kind {
		case "image":
			ext = ".png"
		case "video":
			ext = ".mp4"
		case "audio":
			ext = ".mp3"
		}
	}
	return "discover-copy-" + res.ID + ext
}

func discoverAssetKindForResource(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "image", "video", "audio":
		return strings.ToLower(strings.TrimSpace(kind))
	default:
		return ""
	}
}

func buildDiscoverClonedAsset(
	userID string,
	folderID string,
	discover *model.DiscoverCanvas,
	res *model.Resource,
	kind string,
	ordinal int,
	now time.Time,
) (*model.Asset, *model.AssetVersion, *model.AssetRepresentation, error) {
	assetID := newID()
	versionID := newID()
	title := fmt.Sprintf("%s · 素材 %d", discover.Title, ordinal)
	storageKey := "resource:" + res.ID

	data := map[string]any{
		"storageKey":       storageKey,
		"bytes":            res.Size,
		"mimeType":         res.MimeType,
		"discoverCanvasId": discover.ID,
		"discoverTitle":    discover.Title,
	}
	switch kind {
	case "image":
		data["dataUrl"] = ""
		data["width"] = res.Width
		data["height"] = res.Height
	case "video":
		data["url"] = ""
		data["width"] = res.Width
		data["height"] = res.Height
		data["durationMs"] = res.DurationMs
	case "audio":
		data["url"] = ""
		data["durationMs"] = res.DurationMs
	}

	payloadMap := map[string]any{
		"id":               assetID,
		"kind":             kind,
		"category":         model.AssetCategoryMaterial,
		"status":           model.AssetVersionStatusConfirmed,
		"primaryVersionId": versionID,
		"title":            title,
		"coverUrl":         "",
		"tags":             []string{discoverCloneFolderName},
		"data":             data,
		"createdAt":        now.Format(time.RFC3339Nano),
		"updatedAt":        now.Format(time.RFC3339Nano),
	}
	if folderID != "" {
		payloadMap["folderId"] = folderID
	}
	payloadBytes, err := json.Marshal(payloadMap)
	if err != nil {
		return nil, nil, nil, err
	}

	asset := &model.Asset{
		CreatedBy:        userID,
		ID:               assetID,
		UserID:           userID,
		FolderID:         folderID,
		Kind:             kind,
		Category:         model.AssetCategoryMaterial,
		Status:           model.AssetVersionStatusConfirmed,
		PrimaryVersionID: versionID,
		Title:            title,
		PayloadJSON:      string(payloadBytes),
		CreatedAt:        now,
		UpdatedAt:        now,
	}
	version := &model.AssetVersion{
		ID:             versionID,
		AssetID:        assetID,
		Version:        1,
		Status:         model.AssetVersionStatusConfirmed,
		DefinitionJSON: fmt.Sprintf(`{"storageKey":%q,"mediaType":%q}`, storageKey, kind),
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	rep := &model.AssetRepresentation{
		ID:             newID(),
		AssetVersionID: versionID,
		TaskID:         newID(),
		ResourceID:     res.ID,
		MediaType:      kind,
		Role:           "primary",
		MetadataJSON:   "{}",
		CreatedAt:      now,
	}
	return asset, version, rep, nil
}

func remapDiscoverSnapshotForUser(
	snapshotJSON string,
	newCanvasID string,
	newTitle string,
	resourceMap map[string]*model.Resource,
	assetByNewResourceID map[string]*model.Asset,
	versionByNewResourceID map[string]*model.AssetVersion,
	now time.Time,
) ([]byte, error) {
	var doc map[string]any
	if err := json.Unmarshal([]byte(snapshotJSON), &doc); err != nil || doc == nil {
		return nil, errors.New("发现画布快照格式无效")
	}
	nowStr := now.Format(time.RFC3339Nano)
	doc["id"] = newCanvasID
	doc["title"] = newTitle
	doc["createdAt"] = nowStr
	doc["updatedAt"] = nowStr
	doc["chatSessions"] = []any{}
	doc["activeChatId"] = nil

	remapped := remapDiscoverValue("", doc, resourceMap)
	remappedDoc, ok := remapped.(map[string]any)
	if !ok {
		return nil, errors.New("画布重映射结果格式无效")
	}
	remappedDoc["viewport"] = canvas.NormalizeCanvasViewport(remappedDoc["viewport"])
	if remappedDoc["nodes"] == nil {
		remappedDoc["nodes"] = []any{}
	}
	if remappedDoc["connections"] == nil {
		remappedDoc["connections"] = []any{}
	}
	if remappedDoc["previsScenes"] == nil {
		remappedDoc["previsScenes"] = []any{}
	}
	if bg, _ := remappedDoc["backgroundMode"].(string); strings.TrimSpace(bg) == "" {
		remappedDoc["backgroundMode"] = "dots"
	}
	if remappedDoc["showImageInfo"] == nil {
		remappedDoc["showImageInfo"] = false
	}

	if rawNodes, ok := remappedDoc["nodes"].([]any); ok {
		for _, rawNode := range rawNodes {
			node, ok := rawNode.(map[string]any)
			if !ok {
				continue
			}
			nodeType, _ := node["type"].(string)
			metadata, _ := node["metadata"].(map[string]any)
			if metadata == nil {
				continue
			}
			if nodeType == "image" || nodeType == "video" || nodeType == "audio" {
				storageKey, _ := metadata["storageKey"].(string)
				content, _ := metadata["content"].(string)
				resID := assets.ResourceID(storageKey)
				if resID == "" {
					resID = assets.ResourceID(content)
				}
				if resID != "" {
					metadata["storageKey"] = "resource:" + resID
					metadata["content"] = "resource:" + resID
					if asset := assetByNewResourceID[resID]; asset != nil {
						metadata["assetId"] = asset.ID
					}
					if version := versionByNewResourceID[resID]; version != nil {
						metadata["assetVersionId"] = version.ID
					}
				}
			}
		}
	}

	return json.Marshal(remappedDoc)
}

func remapDiscoverValue(field string, value any, resourceMap map[string]*model.Resource) any {
	switch item := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(item))
		for key, child := range item {
			out[key] = remapDiscoverValue(key, child, resourceMap)
		}
		return out
	case []any:
		out := make([]any, len(item))
		for index, child := range item {
			out[index] = remapDiscoverValue(field, child, resourceMap)
		}
		return out
	case string:
		if oldID := assets.ResourceID(item); oldID != "" {
			if newRes := resourceMap[oldID]; newRes != nil {
				return "resource:" + newRes.ID
			}
		}
		if field == "characterVoiceSampleResourceId" || field == "resourceId" || field == "sourceResourceId" || field == "sampleResourceId" || field == "referenceResourceId" {
			if newRes := resourceMap[strings.TrimSpace(item)]; newRes != nil {
				return newRes.ID
			}
		}
		return item
	default:
		return value
	}
}

func formatBytesReadable(value int64) string {
	if value >= 1<<30 {
		return fmt.Sprintf("%.1f GB", float64(value)/float64(1<<30))
	}
	if value >= 1<<20 {
		return fmt.Sprintf("%.1f MB", float64(value)/float64(1<<20))
	}
	return fmt.Sprintf("%d KB", (value+1023)/1024)
}
