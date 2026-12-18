package canvas

import (
	"context"
	"sync"
	"time"

	"yingce/backend/internal/assets"
	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"
)

// Host 由组合根注入，避免 canvas → service 回环。
type Host interface {
	EncryptSecret(value string) (string, error)
	DecryptSecret(value string) (string, error)
	OpenResourceRange(userID string, resource *model.Resource, rangeHeader string) (*assets.ResourceStream, error)
	PrepareResourceDelivery(userID string, resource *model.Resource, options assets.AccessOptions, rangeHeader string) (*assets.ResourceDelivery, error)
	PrepareResourceDeliveryContext(ctx context.Context, userID string, resource *model.Resource, options assets.AccessOptions, rangeHeader string) (*assets.ResourceDelivery, error)
	WithStorageLock(userID string, fn func() error) error
	StructuredQuota(userID, kind string, creating bool, deltaBytes int64) error
	CanvasQuotaCheck(userID string) (func(*repository.Repository, bool, int64) error, func(countDelta, bytesDelta int64), error)
	StructuredReplacementQuota(userID, kind string, count int, bytes int64) error
	RecordStructuredStorageMutation(userID, kind string, countDelta, bytesDelta int64)
	InvalidateStorageUsage(userID string)
	DeleteUserAssetWithResources(userID, assetID string, purge bool) error
	PurgeUserAssetsWithResources(userID string, assetIDs []string) error
	RecordActivity(userID, event string, count int)
}

type nopHost struct{}

func (nopHost) EncryptSecret(value string) (string, error) { return value, nil }
func (nopHost) DecryptSecret(value string) (string, error) { return value, nil }
func (nopHost) OpenResourceRange(string, *model.Resource, string) (*assets.ResourceStream, error) {
	return nil, nil
}
func (nopHost) PrepareResourceDelivery(string, *model.Resource, assets.AccessOptions, string) (*assets.ResourceDelivery, error) {
	return nil, nil
}
func (nopHost) PrepareResourceDeliveryContext(context.Context, string, *model.Resource, assets.AccessOptions, string) (*assets.ResourceDelivery, error) {
	return nil, nil
}
func (nopHost) WithStorageLock(_ string, fn func() error) error {
	if fn == nil {
		return nil
	}
	return fn()
}
func (nopHost) CanvasQuotaCheck(string) (func(*repository.Repository, bool, int64) error, func(int64, int64), error) {
	return func(*repository.Repository, bool, int64) error { return nil }, func(int64, int64) {}, nil
}
func (nopHost) StructuredQuota(string, string, bool, int64) error            { return nil }
func (nopHost) StructuredReplacementQuota(string, string, int, int64) error  { return nil }
func (nopHost) RecordStructuredStorageMutation(string, string, int64, int64) {}
func (nopHost) InvalidateStorageUsage(string)                                {}
func (nopHost) DeleteUserAssetWithResources(string, string, bool) error      { return nil }
func (nopHost) PurgeUserAssetsWithResources(string, []string) error          { return nil }
func (nopHost) RecordActivity(string, string, int)                           {}

type shareResourceCacheKey struct {
	tokenHash string
	projectID string
	revision  int64
}

type shareResourceCacheEntry struct {
	allowedResources map[string]bool
	expiresAt        time.Time
}

type Service struct {
	repo         *repository.Repository
	host         Host
	shareCacheMu sync.Mutex
	shareCache   map[shareResourceCacheKey]shareResourceCacheEntry
}

func New(repo *repository.Repository, host Host) *Service {
	if host == nil {
		host = nopHost{}
	}
	return &Service{repo: repo, host: host}
}
