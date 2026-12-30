package app

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"time"

	"yingce/backend/internal/canvas"
	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"
)

// 素材和画布共用外层存储锁和事务。配额变化只累加到事务内的快照，提交后再发布缓存和活动。
type externalCanvasMediaTx struct {
	canvasHost
	policy   RuntimeResourcePolicy
	usage    repository.UserStorageUsage
	activity map[string]int
}

func (h *externalCanvasMediaTx) WithStorageLock(_ string, fn func() error) error {
	return fn()
}

func (h *externalCanvasMediaTx) StructuredQuota(_ string, kind string, creating bool, delta int64) error {
	return validateStructuredStorageQuotaWithPolicy(h.usage, kind, creating, delta, h.policy)
}

func (h *externalCanvasMediaTx) RecordStructuredStorageMutation(_, kind string, count, delta int64) {
	switch kind {
	case "asset":
		h.usage.AssetCount += count
		h.usage.AssetBytes += delta
	case "canvas":
		h.usage.CanvasCount += count
		h.usage.CanvasBytes += delta
	}
}

func (h *externalCanvasMediaTx) CanvasQuotaCheck(userID string) (func(*repository.Repository, bool, int64) error, func(int64, int64), error) {
	check := func(_ *repository.Repository, creating bool, delta int64) error {
		return h.StructuredQuota(userID, "canvas", creating, delta)
	}
	committed := func(count, delta int64) {
		h.RecordStructuredStorageMutation(userID, "canvas", count, delta)
	}
	return check, committed, nil
}

func (h *externalCanvasMediaTx) RecordActivity(_ string, event string, count int) {
	h.activity[event] += count
}

func (s *Service) applyExternalCanvasOperations(userID, canvasID string, media map[string]map[string]any, build func() (CanvasOperationsRequest, error)) (UserDataSummary, error) {
	apply := func(domain *canvas.Service) (UserDataSummary, error) {
		req, err := build()
		if err != nil {
			return UserDataSummary{}, err
		}
		return domain.ApplyUserCanvasOperations(userID, canvasID, req)
	}
	if len(media) == 0 {
		return apply(s.canvasDomain())
	}
	policy, err := s.RuntimePolicy()
	if err != nil {
		return UserDataSummary{}, err
	}
	host := &externalCanvasMediaTx{canvasHost: canvasHost{svc: s}, policy: policy.Resource, activity: map[string]int{}}
	var result UserDataSummary
	err = host.canvasHost.WithStorageLock(userID, func() error {
		err := s.repo.WithCanvasTransferStorageLock(userID, func(tx *repository.Repository) error {
			usage, err := tx.UserStructuredStorageUsage(userID)
			if err != nil {
				return err
			}
			host.usage = usage
			domain := canvas.New(tx, host)
			if err := bindExternalCanvasMedia(tx, domain, userID, media); err != nil {
				return err
			}
			// 绑定完成后再生成节点补丁，保证 assetId 和资源引用参与同一份版本冲突检查。
			result, err = apply(domain)
			return err
		})
		if err == nil {
			s.storageUsageCache.setStructured(userID, host.usage, time.Now())
		}
		return err
	})
	if err != nil {
		return UserDataSummary{}, err
	}
	for event, count := range host.activity {
		host.canvasHost.RecordActivity(userID, event, count)
	}
	return result, nil
}

func bindExternalCanvasMedia(tx *repository.Repository, domain *canvas.Service, userID string, media map[string]map[string]any) error {
	nodeIDs := slices.Sorted(maps.Keys(media))
	resourceIDs := make([]string, 0, len(media))
	for _, nodeID := range nodeIDs {
		meta := media[nodeID]["metadata"].(map[string]any)
		resourceIDs = append(resourceIDs, stringValue(meta["resourceId"]))
	}
	resources, err := tx.ResolvedResourcesForUserIDs(userID, resourceIDs)
	if err != nil {
		return err
	}
	for i, nodeID := range nodeIDs {
		node := media[nodeID]
		res := resources[resourceIDs[i]]
		if res == nil {
			return NotFound("绑定资源不存在或无权访问：" + resourceIDs[i])
		}
		if res.Status != model.ResourceStatusReady {
			return BadAuthRequest("绑定资源尚未就绪：" + res.ID)
		}
		kind := stringValue(node["type"])
		if (kind != "image" && kind != "video" && kind != "audio") || !strings.HasPrefix(res.MimeType, kind+"/") {
			return BadAuthRequest("绑定资源与画布节点类型不匹配：" + res.ID)
		}
	}
	assetIDs, err := externalCanvasMediaAssets(tx, userID, resources)
	if err != nil {
		return err
	}
	for i, nodeID := range nodeIDs {
		node := media[nodeID]
		res := resources[resourceIDs[i]]
		kind := stringValue(node["type"])
		meta := node["metadata"].(map[string]any)
		key := "resource:" + res.ID
		if stored := stringValue(meta["storageKey"]); stored != "" && stored != key {
			return BadAuthRequest("节点素材和绑定资源不一致")
		}
		if assetIDs[res.ID] == "" {
			asset, err := createExternalCanvasAsset(domain, userID, kind, stringValue(node["title"]), res)
			if err != nil {
				return err
			}
			assetIDs[res.ID] = asset.ID
		}
		url := resourceFileURL(res.ID)
		meta["assetId"], meta["storageKey"], meta["content"] = assetIDs[res.ID], key, url
		meta["status"], meta["mimeType"], meta["bytes"] = "success", res.MimeType, res.Size
		meta[kind+"Url"] = url
		if res.Width > 0 && res.Height > 0 {
			meta["width"], meta["height"] = res.Width, res.Height
			meta["naturalWidth"], meta["naturalHeight"] = res.Width, res.Height
		}
		if res.DurationMs > 0 {
			meta["durationMs"] = res.DurationMs
		}
	}
	return nil
}

func externalCanvasMediaAssets(tx *repository.Repository, userID string, resources map[string]*model.Resource) (map[string]string, error) {
	keys := make([]string, 0, len(resources))
	for id := range resources {
		keys = append(keys, "resource:"+id)
	}
	candidates, err := tx.AssetsContainingAnyText(userID, keys)
	if err != nil {
		return nil, err
	}
	bound := make(map[string]string, len(resources))
	for _, asset := range candidates {
		if asset.Status == model.AssetVersionStatusArchived {
			continue
		}
		var item struct {
			Data struct {
				StorageKey string `json:"storageKey"`
			} `json:"data"`
		}
		if err := json.Unmarshal([]byte(asset.PayloadJSON), &item); err != nil {
			return nil, err
		}
		id, ok := strings.CutPrefix(item.Data.StorageKey, "resource:")
		res := resources[id]
		if !ok || res == nil || !strings.HasPrefix(res.MimeType, asset.Kind+"/") {
			continue
		}
		if prev := bound[id]; prev == "" || asset.ID < prev {
			bound[id] = asset.ID
		}
	}
	return bound, nil
}

func createExternalCanvasAsset(domain *canvas.Service, userID, kind, title string, res *model.Resource) (UserDataSummary, error) {
	url := resourceFileURL(res.ID)
	data := map[string]any{
		"storageKey": "resource:" + res.ID, "mimeType": res.MimeType, "bytes": res.Size,
		"width": res.Width, "height": res.Height, "durationMs": res.DurationMs,
	}
	cover := ""
	if kind == "image" {
		data["dataUrl"], cover = url, url
	} else {
		data["url"] = url
	}
	now := time.Now().UTC()
	raw, err := json.Marshal(map[string]any{
		"id": newID(), "kind": kind, "title": title, "tags": []string{},
		"coverUrl": cover, "data": data, "createdAt": now, "updatedAt": now,
	})
	if err != nil {
		return UserDataSummary{}, err
	}
	return domain.UpsertUserAsset(userID, raw)
}
