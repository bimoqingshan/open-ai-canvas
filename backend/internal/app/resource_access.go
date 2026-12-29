package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"
	"yingce/backend/internal/assets"
	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"
)

type ResourceAccessOptions = assets.AccessOptions
type ResourceAccessRequest = assets.AccessRequest
type ResourceAccess = assets.ResourceAccess

type ResourceAccessFailure struct {
	Code    int    `json:"code"`
	Reason  string `json:"reason"`
	Message string `json:"msg"`
}
type ResourceAccessResult struct {
	ResourceID string                 `json:"resourceId"`
	Access     *ResourceAccess        `json:"access,omitempty"`
	Error      *ResourceAccessFailure `json:"error,omitempty"`
}

func (s *Service) ResourceAccessBatch(userID string, requests []ResourceAccessRequest) ([]ResourceAccessResult, error) {
	if userID == "" {
		return nil, Unauthorized("请先登录")
	}
	if len(requests) == 0 || len(requests) > 100 {
		return nil, BadAuthRequest("每批资源访问请求须为 1–100 项")
	}
	ids := make([]string, 0, len(requests))
	options := make([]ResourceAccessOptions, len(requests))
	results := make([]ResourceAccessResult, len(requests))
	for index, request := range requests {
		results[index].ResourceID = request.ResourceID
		normalized, err := assets.NormalizeAccessOptions(request.AccessOptions, false)
		if err != nil {
			results[index].Error = resourceAccessFailure(err)
			continue
		}
		options[index] = normalized
		ids = append(ids, request.ResourceID)
	}
	owned, readErr := s.repo.ResourcesForUserIDs(userID, ids)
	byID := make(map[string]*model.Resource, len(owned))
	objectIDs := make([]string, 0, len(owned))
	preloadedObjectIDs := make(map[string]struct{}, len(owned))
	for index := range owned {
		byID[owned[index].ID] = &owned[index]
		if owned[index].ObjectID != "" {
			if _, seen := preloadedObjectIDs[owned[index].ObjectID]; !seen {
				preloadedObjectIDs[owned[index].ObjectID] = struct{}{}
				objectIDs = append(objectIDs, owned[index].ObjectID)
			}
		}
	}
	var preloadedObjects map[string]model.ResourceObject
	var objectReadErr error
	if readErr == nil && len(objectIDs) > 0 {
		preloadedObjects, objectReadErr = s.repo.ResourceObjectsByIDs(objectIDs)
	}
	preloadedResolvedResources := make(map[string]struct{})
	if readErr == nil {
		missingSet := make(map[string]struct{}, len(ids))
		missingIDs := make([]string, 0, len(ids))
		for _, id := range ids {
			if byID[id] != nil {
				continue
			}
			if _, seen := missingSet[id]; !seen {
				missingSet[id] = struct{}{}
				missingIDs = append(missingIDs, id)
			}
		}
		if len(missingIDs) > 0 {
			unresolvedMissing := make([]string, 0, len(missingIDs))
			if publishedOfficial, pubErr := s.repo.PublishedOfficialResourceIDs(missingIDs); pubErr == nil {
				officialIDs := make([]string, 0, len(publishedOfficial))
				for _, id := range missingIDs {
					if publishedOfficial[id] {
						officialIDs = append(officialIDs, id)
					} else {
						unresolvedMissing = append(unresolvedMissing, id)
					}
				}
				if len(officialIDs) > 0 {
					if resolvedOfficial, offErr := s.repo.ResolvedResourcesByIDs(officialIDs); offErr == nil {
						for id, res := range resolvedOfficial {
							if res != nil {
								byID[id] = res
								preloadedResolvedResources[id] = struct{}{}
							}
						}
					}
				}
			} else {
				unresolvedMissing = missingIDs
			}
			// Batch-check unpublished/imported official assets to avoid N+1 LIKE scans inside the result loop.
			if len(unresolvedMissing) > 0 && readErr == nil {
				if resolvedUnpublished, offErr := s.repo.ResolvedResourcesByIDs(unresolvedMissing); offErr == nil {
					readyIDs := make([]string, 0, len(resolvedUnpublished))
					for _, id := range unresolvedMissing {
						if res := resolvedUnpublished[id]; res != nil && res.Status == model.ResourceStatusReady {
							readyIDs = append(readyIDs, id)
						}
					}
					if len(readyIDs) > 0 {
						if officialByRes, mapErr := s.repo.OfficialAssetsByResourceIDs(readyIDs); mapErr == nil && len(officialByRes) > 0 {
							officialAssetIDs := make([]string, 0, len(officialByRes))
							seenOfficial := make(map[string]struct{}, len(officialByRes))
							for _, oa := range officialByRes {
								if _, ok := seenOfficial[oa.ID]; !ok {
									seenOfficial[oa.ID] = struct{}{}
									officialAssetIDs = append(officialAssetIDs, oa.ID)
								}
							}
							importedMap, _ := s.repo.OfficialAssetImportedIDsByUser(officialAssetIDs, userID)
							pendingUnpublishedIDs := make([]string, 0)
							for _, id := range readyIDs {
								oa, ok := officialByRes[id]
								if !ok {
									continue
								}
								allowed := oa.Status == model.OfficialAssetStatusPublished || importedMap[oa.ID]
								if !allowed && oa.Status == model.OfficialAssetStatusUnpublished && oa.PublishedAt != nil {
									pendingUnpublishedIDs = append(pendingUnpublishedIDs, id)
									continue
								}
								if allowed {
									byID[id] = resolvedUnpublished[id]
									preloadedResolvedResources[id] = struct{}{}
								}
							}
							if len(pendingUnpublishedIDs) > 0 {
								if referenced, refErr := s.repo.CanvasReferencedResourcesForUser(userID, pendingUnpublishedIDs); refErr == nil {
									for _, id := range pendingUnpublishedIDs {
										if referenced[id] {
											byID[id] = resolvedUnpublished[id]
											preloadedResolvedResources[id] = struct{}{}
										}
									}
								}
							}
						}
					}
				}
			}
		}
	}
	resolveObject := func(resource *model.Resource) error {
		if resource == nil || resource.ObjectID == "" {
			return nil
		}
		if _, alreadyResolved := preloadedResolvedResources[resource.ID]; alreadyResolved {
			return nil
		}
		if _, wasPreloaded := preloadedObjectIDs[resource.ObjectID]; wasPreloaded {
			if objectReadErr != nil {
				return objectReadErr
			}
			obj, exists := preloadedObjects[resource.ObjectID]
			if !exists {
				return gorm.ErrRecordNotFound
			}
			return repository.ApplyResourceObject(resource, &obj)
		}
		// Official resources discovered inside the loop are loaded once and memoized.
		obj, err := s.repo.ResourceObject(resource.ObjectID)
		if err != nil {
			return err
		}
		if preloadedObjects == nil {
			preloadedObjects = make(map[string]model.ResourceObject)
		}
		preloadedObjects[resource.ObjectID] = *obj
		preloadedObjectIDs[resource.ObjectID] = struct{}{}
		return repository.ApplyResourceObject(resource, obj)
	}
	type storageKey struct {
		ownerID, locationID, provider, endpoint, bucket string
	}
	type storageResult struct {
		setting ossSettingValue
		err     error
	}
	storageByLocation := make(map[storageKey]storageResult)
	storageFor := func(resource *model.Resource) (ossSettingValue, error) {
		key := storageKey{resource.UserID, resource.StorageSettingID, resource.Provider, resource.Endpoint, resource.Bucket}
		resolved, cached := storageByLocation[key]
		if !cached {
			resolved.setting, resolved.err = s.resourceAccessStorageSetting(resource)
			storageByLocation[key] = resolved
		}
		return resolved.setting, resolved.err
	}
	for index := range results {
		item := &results[index]
		if item.Error != nil {
			continue
		}
		resource, err := byID[item.ResourceID], readErr
		if err == nil && resource == nil {
			err = gorm.ErrRecordNotFound
		}
		if errors.Is(err, gorm.ErrRecordNotFound) {
			err = NotFound("资源不存在或不可访问")
		}
		if err == nil {
			item.Access, err = s.resolveResourceAccessWithDeps(resource, options[index], storageFor, resolveObject)
		}
		if err != nil {
			item.Error = resourceAccessFailure(err)
		}
	}
	return results, nil
}

func resourceAccessFailure(err error) *ResourceAccessFailure {
	var appErr *AppError
	if errors.As(err, &appErr) {
		return &ResourceAccessFailure{Code: appErr.Code, Reason: string(appErr.Reason), Message: appErr.Message}
	}
	return &ResourceAccessFailure{Code: 500, Reason: "resource_access_failed", Message: "资源访问失败"}
}

func (s *Service) resolveResourceAccess(resource *model.Resource, options ResourceAccessOptions) (*ResourceAccess, error) {
	return s.resolveResourceAccessWithStorage(resource, options, s.resourceAccessStorageSetting)
}

func (s *Service) resourceAccessStorageSetting(resource *model.Resource) (ossSettingValue, error) {
	setting, err := s.ossSettingForResource(resource.UserID, resource)
	if err != nil {
		return ossSettingValue{}, WrapAppError(503, "无法解析资源实际存储位置", err)
	}
	return s.storageSettingWithRuntimePolicy(setting), nil
}

func (s *Service) resolveResourceAccessWithStorage(resource *model.Resource, options ResourceAccessOptions, storageFor func(*model.Resource) (ossSettingValue, error)) (*ResourceAccess, error) {
	return s.resolveResourceAccessWithDeps(resource, options, storageFor, s.repo.ResolveResourceObject)
}

func (s *Service) resolveResourceAccessWithDeps(resource *model.Resource, options ResourceAccessOptions, storageFor func(*model.Resource) (ossSettingValue, error), resolveObject func(*model.Resource) error) (*ResourceAccess, error) {
	if resource == nil {
		return nil, NotFound("资源不存在")
	}
	resolved := *resource
	if err := resolveObject(&resolved); err != nil {
		return nil, err
	}
	resource = &resolved
	if teamID, team := model.TeamIDFromContentKey(resource.UserID); team {
		if options.Purpose == assets.PurposeProvider {
			return nil, Forbidden("空间媒体不能生成公开访问地址")
		}
		if resource.Status != model.ResourceStatusReady {
			return nil, assets.AccessError(409, "resource_not_ready", "资源尚未上传完成")
		}
		now := time.Now().UTC()
		access := &ResourceAccess{ResourceID: resource.ID, RequestedVariant: options.Variant, ActualVariant: assets.VariantOriginal, Delivery: assets.DeliveryProxy, IssuedAt: now, RefreshAt: now.Add(time.Hour), Revision: resource.ETag, URL: "/api/teams/" + url.PathEscape(teamID) + "/workspace/resources/" + url.PathEscape(resource.ID) + "/file"}
		if options.Variant == assets.VariantThumbnail {
			access.ActualVariant, access.FallbackReason = assets.ThumbnailVariant(resource)
			access.Revision += ":" + resource.ThumbnailStatus
			if access.ActualVariant == assets.VariantThumbnail {
				access.URL += "?variant=thumbnail"
			}
			s.describePendingResourceThumbnail(resource, access)
		}
		return assets.AttachOriginalDimensions(access, resource), nil
	}
	var setting ossSettingValue
	if resource.Provider != "local" {
		var err error
		setting, err = storageFor(resource)
		if err != nil {
			return nil, err
		}
	} else {
		// 本地资源无需存储配置，只注入运行时策略，让平台签名地址同样遵循后台配置的有效期。
		setting.Runtime = s.storageSettingWithRuntimePolicy(ossSettingValue{}).Runtime
	}
	access, err := assets.ResolveAccess(resource, setting, options, time.Now().UTC(), func(variant assets.ResourceVariant, expires time.Time) (string, error) {
		if options.Purpose == assets.PurposeEcommerceExport {
			u := &url.URL{Path: "/api/resources/" + url.PathEscape(resource.ID) + "/file"}
			q := u.Query()
			q.Set("purpose", string(options.Purpose))
			u.RawQuery = q.Encode()
			return u.String(), nil
		}
		return s.signedResourceAccessURL(resource, variant, expires, options.Purpose == assets.PurposeProvider)
	})
	if err == nil {
		s.describePendingResourceThumbnail(resource, access)
	}
	return access, err
}

func (s *Service) PrepareResourceDelivery(userID, id string, options ResourceAccessOptions, rangeHeader string) (*ResourceDelivery, error) {
	return s.PrepareResourceDeliveryContext(context.Background(), userID, id, options, rangeHeader)
}

func (s *Service) PrepareResourceDeliveryContext(ctx context.Context, userID, id string, options ResourceAccessOptions, rangeHeader string) (*ResourceDelivery, error) {
	options, err := assets.NormalizeAccessOptions(options, false)
	if err != nil {
		return nil, err
	}
	resource, err := s.resourceForUserOrOfficial(userID, id)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, NotFound("资源不存在或不可访问")
	}
	if err != nil {
		return nil, err
	}
	return s.prepareResourceDeliveryContext(ctx, userID, resource, options, rangeHeader)
}

func (s *Service) prepareResourceDelivery(userID string, resource *model.Resource, options ResourceAccessOptions, rangeHeader string) (*ResourceDelivery, error) {
	return s.prepareResourceDeliveryContext(context.Background(), userID, resource, options, rangeHeader)
}

func (s *Service) prepareResourceDeliveryContext(ctx context.Context, userID string, resource *model.Resource, options ResourceAccessOptions, rangeHeader string) (*ResourceDelivery, error) {
	if resource == nil {
		return nil, Forbidden("资源不可访问")
	}
	if resource.UserID != userID {
		_, err := s.resourceForUserOrOfficial(userID, resource.ID)
		if err != nil {
			return nil, Forbidden("资源不可访问")
		}
	}
	access, err := s.resolveResourceAccess(resource, options)
	if err != nil {
		return nil, err
	}
	delivery := &ResourceDelivery{Resource: resource, Access: access}
	if options.DescribeOnly || access.Delivery == assets.DeliveryCDN || access.Delivery == assets.DeliveryOrigin {
		return delivery, nil
	}
	targetMeta := resource
	switch access.ActualVariant {
	case assets.VariantThumbnail:
		thumbnail := *resource
		thumbnail.ObjectKey = assets.ThumbnailObjectKey(resource.ObjectKey)
		thumbnail.MimeType, thumbnail.Size = resource.ThumbnailMimeType, resource.ThumbnailSize
		thumbnail.Width, thumbnail.Height = resource.ThumbnailWidth, resource.ThumbnailHeight
		targetMeta = &thumbnail
	}
	etag := resourceDeliveryETag(targetMeta, access.ActualVariant)
	delivery.ETag = etag
	if rangeHeader == "" && options.IfNoneMatch != "" && etag != "" && matchIfNoneMatch(options.IfNoneMatch, etag) {
		delivery.Resource = targetMeta
		delivery.NotModified = true
		return delivery, nil
	}
	switch access.ActualVariant {
	case assets.VariantPlayback:
		delivery.Stream, err = s.openResourcePlaybackRange(resource)
	case assets.VariantThumbnail:
		thumbnail := *targetMeta
		if options.HeadOnly && normalizedResourceProvider(thumbnail.Provider) != "local" {
			if thumbnail.Status != model.ResourceStatusReady {
				return nil, BadAuthRequest("资源尚未上传完成")
			}
			delivery.Stream = &ResourceStream{Resource: &thumbnail, Body: io.NopCloser(http.NoBody), ETag: thumbnail.ETag, StatusCode: http.StatusOK, ContentLength: thumbnail.Size, AcceptRanges: "bytes"}
		} else {
			delivery.Stream, err = s.openResourceRangeContext(ctx, resource.UserID, &thumbnail, rangeHeader)
		}
	default:
		if options.HeadOnly && normalizedResourceProvider(resource.Provider) != "local" {
			if resource.Status != model.ResourceStatusReady {
				return nil, BadAuthRequest("资源尚未上传完成")
			}
			delivery.Stream = &ResourceStream{Resource: resource, Body: io.NopCloser(http.NoBody), ETag: resource.ETag, StatusCode: http.StatusOK, ContentLength: resource.Size, AcceptRanges: "bytes"}
		} else {
			delivery.Stream, err = s.openResourceRangeContext(ctx, resource.UserID, resource, rangeHeader)
		}
	}
	if err != nil {
		return nil, err
	}
	delivery.Resource = delivery.Stream.Resource
	return delivery, nil
}

func resourceDeliveryETag(resource *model.Resource, variant assets.ResourceVariant) string {
	if resource == nil {
		return ""
	}
	value := strings.Trim(strings.TrimSpace(resource.ETag), `"`)
	if value == "" {
		value = fmt.Sprintf("%s-%s-%d-%d", resource.ID, variant, resource.Size, resource.UpdatedAt.UnixNano())
	} else if variant != "" && variant != assets.VariantOriginal {
		value = fmt.Sprintf("%s-%s", value, variant)
	}
	return strconv.Quote(value)
}

func matchIfNoneMatch(header string, etag string) bool {
	normalize := func(value string) string {
		value = strings.TrimSpace(value)
		if len(value) >= 2 && strings.EqualFold(value[:2], "W/") {
			return strings.TrimSpace(value[2:])
		}
		return value
	}
	target := normalize(etag)
	if target == "" {
		return false
	}
	for _, candidate := range strings.Split(header, ",") {
		candidate = normalize(candidate)
		if candidate == "*" || candidate == target {
			return true
		}
	}
	return false
}

// resourceForUserOrOfficial resolves a personal resource or the single shared
// resource behind a published official asset. Official references deliberately
// do not create per-user asset rows.
func (s *Service) resourceForUserOrOfficial(userID, resourceID string) (*model.Resource, error) {
	resource, err := s.repo.ResourceForUser(userID, resourceID)
	if err == nil || !errors.Is(err, gorm.ErrRecordNotFound) {
		return resource, err
	}
	return s.officialResourceForUser(userID, resourceID)
}

func (s *Service) officialResourceForUser(userID, resourceID string) (*model.Resource, error) {
	resource, err := s.repo.Resource(resourceID)
	if err != nil || resource.Status != model.ResourceStatusReady {
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, err
		}
		return nil, gorm.ErrRecordNotFound
	}
	official, officialErr := s.repo.OfficialAssetByResourceID(resourceID)
	if officialErr != nil {
		return nil, officialErr
	}
	if official.Status == model.OfficialAssetStatusPublished {
		return resource, nil
	}
	allowed, err := s.repo.OfficialAssetImportedByUser(official.ID, userID)
	if err == nil && !allowed && official.Status == model.OfficialAssetStatusUnpublished && official.PublishedAt != nil {
		allowed, err = s.repo.CanvasReferencesResourceForUser(userID, resourceID)
	}
	if err != nil || !allowed {
		return nil, gorm.ErrRecordNotFound
	}
	return resource, nil
}

func (s *Service) signedResourceAccessURL(resource *model.Resource, variant assets.ResourceVariant, expires time.Time, public bool) (string, error) {
	expiry := strconv.FormatInt(expires.Unix(), 10)
	signature, err := s.signPublicResource(resource.ID+"\n"+string(variant), expiry)
	if err != nil {
		return "", err
	}
	u := &url.URL{Path: "/api/public/resources/" + url.PathEscape(resource.ID) + "/file"}
	q := u.Query()
	q.Set("expires", expiry)
	q.Set("signature", signature)
	q.Set("variant", string(variant))
	u.RawQuery = q.Encode()
	if !public {
		return u.String(), nil
	}
	base, err := s.publicResourceBaseURL()
	if err != nil {
		return "", err
	}
	return base.ResolveReference(u).String(), nil
}

func (s *Service) PreparePublicResourceDelivery(id, expires, signature string, options ResourceAccessOptions, rangeHeader string) (*ResourceDelivery, error) {
	return s.PreparePublicResourceDeliveryContext(context.Background(), id, expires, signature, options, rangeHeader)
}

func (s *Service) PreparePublicResourceDeliveryContext(ctx context.Context, id, expires, signature string, options ResourceAccessOptions, rangeHeader string) (*ResourceDelivery, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	options, err := assets.NormalizeAccessOptions(options, false)
	if err != nil {
		return nil, err
	}
	if err := s.verifyPublicResourceSignature(id+"\n"+string(options.Variant), expires, signature); err != nil {
		return nil, err
	}
	resource, err := s.repo.Resource(id)
	if err != nil {
		return nil, Forbidden("匿名下载链接无效")
	}
	if _, team := model.TeamIDFromContentKey(resource.UserID); team {
		return nil, Forbidden("空间媒体需要成员身份")
	}
	if options.Variant == assets.VariantThumbnail {
		variant, _ := assets.ThumbnailVariant(resource)
		if variant != assets.VariantThumbnail {
			return nil, NotFound("缩略图未就绪或已失效")
		}
	}
	seconds, _ := strconv.ParseInt(expires, 10, 64)
	options.ExpiresAt = time.Unix(seconds, 0)
	return s.prepareResourceDeliveryContext(ctx, resource.UserID, resource, options, rangeHeader)
}
