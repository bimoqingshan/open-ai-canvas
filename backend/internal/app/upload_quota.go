package app

import (
	"errors"
	"fmt"
	"log"
	"time"

	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"
)

// 上传额度在写文件或 OSS 前原子预留，避免并发请求同时通过日限额检查。
func (s *Service) reserveUserUploadQuota(userID string, size int64) (string, error) {
	policy, err := s.RuntimePolicy()
	if err != nil {
		return "", err
	}
	storedLimit, err := s.storedFileLimit(userID, policy)
	if err != nil {
		return "", err
	}
	return s.reserveUserStoredFileQuota(userID, size, megabytes(policy.Resource.ResourceUploadMB), megabytes(policy.Resource.DailyUploadMB), storedLimit, fmt.Sprintf("单个上传文件必须小于 %dMB", policy.Resource.ResourceUploadMB))
}

// 分片和普通上传使用相同的单文件上限。
func (s *Service) reserveChunkedUploadQuota(userID string, size int64) (string, error) {
	return s.reserveUserUploadQuota(userID, size)
}

func (s *Service) ReserveChunkUploadSession(userID, id string, size int64, expires time.Time, maxSessions int) error {
	policy, err := s.RuntimePolicy()
	if err != nil {
		return err
	}
	if size <= 0 || size >= megabytes(policy.Resource.ResourceUploadMB) {
		return BadAuthRequest(fmt.Sprintf("单个上传文件必须小于 %dMB", policy.Resource.ResourceUploadMB))
	}
	if !expires.After(time.Now()) || maxSessions <= 0 {
		return BadAuthRequest("上传会话参数无效")
	}
	storedLimit, err := s.storedFileLimit(userID, policy)
	if err != nil {
		return err
	}
	err = s.repo.ReserveUploadSession(&model.UploadReservation{ID: id, UserID: userID, Size: size, Day: time.Now().UTC().Format("2006-01-02"), ExpiresAt: expires}, megabytes(policy.Resource.DailyUploadMB), storedLimit, maxSessions)
	return uploadReservationError(err)
}

func (s *Service) ReleaseChunkUploadSession(userID, id string) error {
	return s.repo.ReleaseUploadSession(userID, id)
}

func uploadReservationError(err error) error {
	if errors.Is(err, repository.ErrUploadSessionLimit) {
		return NewAppError(429, err.Error())
	}
	if errors.Is(err, repository.ErrUploadStorageLimit) {
		return StorageCapacityExceeded("账号文件容量不足，请清理素材或购买存储空间")
	}
	if errors.Is(err, repository.ErrDailyUploadLimitExceeded) || errors.Is(err, repository.ErrCommunityDailyUploadLimitExceeded) {
		return QuotaExceeded(err.Error())
	}
	if errors.Is(err, repository.ErrUploadReservationExpired) {
		return BadAuthRequest(err.Error())
	}
	return err
}

func (s *Service) saveResourceWithinStorageLimit(resource *model.Resource, reservationID string) error {
	policy, err := s.RuntimePolicy()
	if err != nil {
		return err
	}
	storedLimit, err := s.storedFileLimit(resource.UserID, policy)
	if err != nil {
		return err
	}
	return uploadReservationError(s.repo.SaveResourceWithinStorageLimit(resource, storedLimit, megabytes(policy.Resource.DailyUploadMB), reservationID))
}

func (s *Service) reserveGeneratedResourceQuota(userID string, size int64) (string, error) {
	policy, err := s.RuntimePolicy()
	if err != nil {
		return "", err
	}
	storedLimit, err := s.storedFileLimit(userID, policy)
	if err != nil {
		return "", err
	}
	return s.reserveUserStoredFileQuota(userID, size, megabytes(policy.Resource.GeneratedFileMB)+1, megabytes(policy.Resource.DailyUploadMB), storedLimit, fmt.Sprintf("单个生成文件不能超过 %dMB", policy.Resource.GeneratedFileMB))
}

// 失败资源的记录已经计入账号存储用量；重试只重新预留当日上传额度，避免重复计算存储容量。
func (s *Service) reserveRetryUploadQuota(userID string, size int64) (string, error) {
	return s.reserveRetryUploadQuotaWithPurpose(userID, size, UploadPurposeResource)
}

func (s *Service) reserveRetryUploadQuotaWithPurpose(userID string, size int64, purpose string) (string, error) {
	normalizedPurpose, err := NormalizeUploadPurpose(purpose)
	if err != nil {
		return "", err
	}
	policy, err := s.RuntimePolicy()
	if err != nil {
		return "", err
	}
	if size <= 0 {
		return "", BadAuthRequest("上传文件不能为空")
	}
	if normalizedPurpose == UploadPurposeCommunityWorkVideo {
		if size > megabytes(policy.Resource.CommunityWorkVideoUploadMB) {
			return "", BadAuthRequest(fmt.Sprintf("社区作品视频不能超过 %dMB", policy.Resource.CommunityWorkVideoUploadMB))
		}
	} else if size >= megabytes(policy.Resource.ResourceUploadMB) {
		return "", BadAuthRequest(fmt.Sprintf("单个上传文件必须小于 %dMB", policy.Resource.ResourceUploadMB))
	}
	now := time.Now()
	day := now.UTC().Format("2006-01-02")
	unlock := s.lockUserStorage(userID)
	defer unlock()
	var communityLimit int64
	if normalizedPurpose == UploadPurposeCommunityWorkVideo {
		communityLimit = megabytes(policy.Resource.CommunityWorkDailyUploadMB)
	}
	if err := s.repo.ReserveRetryDailyUploadWithCommunityQuota(userID, day, size, megabytes(policy.Resource.DailyUploadMB), communityLimit, now); err != nil {
		if errors.Is(err, repository.ErrCommunityDailyUploadLimitExceeded) {
			return "", QuotaExceeded(repository.ErrCommunityDailyUploadLimitExceeded.Error())
		}
		if errors.Is(err, repository.ErrDailyUploadLimitExceeded) {
			return "", QuotaExceeded(fmt.Sprintf("每个账号 UTC 自然日上传总量必须小于 %s", formatStorageLimit(megabytes(policy.Resource.DailyUploadMB))))
		}
		return "", err
	}
	return day, nil
}

func (s *Service) reserveUserStoredFileQuota(userID string, size int64, exclusiveSingleFileLimit int64, dailyLimit int64, storedLimit int64, singleFileMessage string) (string, error) {
	if size <= 0 {
		return "", BadAuthRequest("上传文件不能为空")
	}
	if size >= exclusiveSingleFileLimit {
		return "", BadAuthRequest(singleFileMessage)
	}
	day := time.Now().UTC().Format("2006-01-02")
	unlock := s.lockUserStorage(userID)
	defer unlock()
	storedBytes, err := s.repo.UserStoredFileBytes(userID)
	if err != nil {
		return "", err
	}
	reservedBytes, err := s.repo.UserPendingUploadReservationBytes(userID)
	if err != nil {
		return "", err
	}
	if storedBytes+reservedBytes+s.pendingStorageBytes(userID)+size >= storedLimit {
		return "", StorageCapacityExceeded(fmt.Sprintf("账号资源和会话附件已达到 %s 上限，请清理素材或购买存储空间", formatStorageLimit(storedLimit)))
	}
	s.addPendingStorage(userID, size)
	if err := s.repo.ReserveDailyUpload(userID, day, size, dailyLimit); err != nil {
		s.decreasePendingStorage(userID, size)
		if errors.Is(err, repository.ErrDailyUploadLimitExceeded) {
			return "", QuotaExceeded(fmt.Sprintf("每个账号 UTC 自然日上传总量必须小于 %s", formatStorageLimit(dailyLimit)))
		}
		return "", err
	}
	return day, nil
}

func formatStorageLimit(value int64) string {
	if value%(1<<30) == 0 {
		return fmt.Sprintf("%dGB", value>>30)
	}
	return fmt.Sprintf("%dMB", value>>20)
}

func (s *Service) releaseUserUploadQuota(userID string, day string, size int64) {
	if day == "" || size <= 0 {
		return
	}
	unlock := s.lockUserStorage(userID)
	defer unlock()
	s.decreasePendingStorage(userID, size)
	if err := s.repo.ReleaseDailyUpload(userID, day, size); err != nil {
		log.Printf("release upload quota failed: user=%s day=%s size=%d error=%v", userID, day, size, err)
	}
}

func (s *Service) releaseRetryUploadQuota(userID string, day string, size int64) {
	if day == "" || size <= 0 {
		return
	}
	unlock := s.lockUserStorage(userID)
	defer unlock()
	if err := s.repo.ReleaseDailyUpload(userID, day, size); err != nil {
		log.Printf("release retry upload quota failed: user=%s day=%s size=%d error=%v", userID, day, size, err)
	}
}

func (s *Service) commitUserUploadQuota(userID string, size int64) {
	if size <= 0 {
		return
	}
	unlock := s.lockUserStorage(userID)
	defer unlock()
	s.decreasePendingStorage(userID, size)
}

func (s *Service) pendingStorageBytes(userID string) int64 {
	s.pendingStorageMu.Lock()
	defer s.pendingStorageMu.Unlock()
	return s.pendingStorage[userID]
}

func (s *Service) addPendingStorage(userID string, size int64) {
	s.pendingStorageMu.Lock()
	defer s.pendingStorageMu.Unlock()
	if s.pendingStorage == nil {
		s.pendingStorage = map[string]int64{}
	}
	s.pendingStorage[userID] += size
}

func (s *Service) decreasePendingStorage(userID string, size int64) {
	s.pendingStorageMu.Lock()
	defer s.pendingStorageMu.Unlock()
	remaining := s.pendingStorage[userID] - size
	if remaining > 0 {
		s.pendingStorage[userID] = remaining
		return
	}
	delete(s.pendingStorage, userID)
}
