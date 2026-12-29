package repository

import (
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"yingce/backend/internal/model"
)

const communityVideoDailyUsagePrefix = "v:"

// communityVideoDailyUsageDay encodes a UTC day ("2006-01-02") into a 10-char
// synthetic day key ("v:20060102") that fits user_daily_upload_usages.day (size:10)
// without altering any upstream table schema or colliding with regular daily keys.
func communityVideoDailyUsageDay(utcDay string) string {
	compact := strings.ReplaceAll(strings.TrimSpace(utcDay), "-", "")
	if len(compact) != 8 {
		return ""
	}
	return communityVideoDailyUsagePrefix + compact
}

func recordMonotonicVideoDailyUpload(tx *gorm.DB, userID string, utcDay string, size int64) error {
	if size <= 0 || strings.TrimSpace(userID) == "" || !hasTableCached(tx, &model.UserDailyUploadUsage{}) {
		return nil
	}
	if _, isTeam := model.TeamIDFromContentKey(userID); isTeam {
		return nil
	}
	videoDay := communityVideoDailyUsageDay(utcDay)
	if videoDay == "" {
		return nil
	}
	usage := model.UserDailyUploadUsage{ID: userID + ":" + videoDay, UserID: userID, Day: videoDay}
	if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&usage).Error; err != nil {
		return err
	}
	return tx.Model(&model.UserDailyUploadUsage{}).
		Where("id = ?", usage.ID).
		Updates(map[string]any{
			"bytes":      gorm.Expr("bytes + ?", size),
			"updated_at": time.Now(),
		}).Error
}

func monotonicVideoDailyUploadBytes(tx *gorm.DB, userID string, utcDay string) (int64, error) {
	if strings.TrimSpace(userID) == "" || !hasTableCached(tx, &model.UserDailyUploadUsage{}) {
		return 0, nil
	}
	videoDay := communityVideoDailyUsageDay(utcDay)
	if videoDay == "" {
		return 0, nil
	}
	var total int64
	err := tx.Model(&model.UserDailyUploadUsage{}).
		Select("COALESCE(bytes, 0)").
		Where("user_id = ? AND day = ?", userID, videoDay).
		Scan(&total).Error
	return total, err
}

func (r *Repository) CommunityVideoDailyUsedBytes(userID string, now time.Time) (int64, error) {
	utcNow := now.UTC()
	dayStart := time.Date(utcNow.Year(), utcNow.Month(), utcNow.Day(), 0, 0, 0, 0, time.UTC)
	var uploadedVideoToday int64
	if err := r.db.Model(&model.Resource{}).
		Select("COALESCE(SUM(size),0)").
		Where("user_id = ? AND kind = ? AND status IN ? AND created_at >= ?", userID, "video", []model.ResourceStatus{model.ResourceStatusReady, model.ResourceStatusPending}, dayStart).
		Scan(&uploadedVideoToday).Error; err != nil {
		return 0, err
	}
	monotonicToday, err := monotonicVideoDailyUploadBytes(r.db, userID, utcNow.Format("2006-01-02"))
	if err != nil {
		return 0, err
	}
	var pending int64
	if hasTableCached(r.db, &model.UploadReservation{}) {
		if err := r.db.Model(&model.UploadReservation{}).
			Select("COALESCE(SUM(size),0)").
			Where("user_id = ? AND expires_at > ?", userID, now).
			Scan(&pending).Error; err != nil {
			return 0, err
		}
	}
	return max(uploadedVideoToday, monotonicToday) + pending, nil
}

var ErrUploadStorageLimit = errors.New("账号存储容量不足")
var ErrUploadSessionLimit = errors.New("同时进行中的上传过多，请稍后重试")
var ErrUploadReservationExpired = errors.New("上传会话不存在或已过期，请重新导入")
var ErrCommunityDailyUploadLimitExceeded = errors.New("今日社区作品视频上传总量已达上限，请明日再试")

func lockUploadStorage(tx *gorm.DB, userID string) error {
	switch tx.Dialector.Name() {
	case "postgres":
		return tx.Exec("SELECT pg_advisory_xact_lock(hashtext(?)::bigint)", "upload-storage:"+userID).Error
	case "sqlite":
		return tx.Exec("UPDATE upload_reservations SET size = size WHERE 1 = 0").Error
	default:
		return gorm.ErrInvalidData
	}
}

func (r *Repository) ReserveUploadSession(reservation *model.UploadReservation, dailyLimit, storedLimit int64, sessionLimit int) error {
	return r.ReserveUploadSessionWithCommunityQuota(reservation, dailyLimit, storedLimit, sessionLimit, 0)
}

func (r *Repository) ReserveUploadSessionWithCommunityQuota(reservation *model.UploadReservation, dailyLimit, storedLimit int64, sessionLimit int, communityVideoDailyLimit int64) error {
	return r.db.Transaction(func(tx *gorm.DB) error {
		if err := lockUploadStorage(tx, reservation.UserID); err != nil {
			return err
		}
		repo := New(tx)
		now := time.Now()
		if !reservation.ExpiresAt.After(now) {
			return ErrUploadReservationExpired
		}
		reservation.Day = now.UTC().Format("2006-01-02")
		var expired []model.UploadReservation
		if err := tx.Where("user_id = ? AND expires_at <= ?", reservation.UserID, now).Find(&expired).Error; err != nil {
			return err
		}
		for _, old := range expired {
			if err := repo.ReleaseDailyUpload(old.UserID, old.Day, old.Size); err != nil {
				return err
			}
			if err := tx.Delete(&old).Error; err != nil {
				return err
			}
		}
		var active int64
		if err := tx.Model(&model.UploadReservation{}).Where("user_id = ?", reservation.UserID).Count(&active).Error; err != nil {
			return err
		}
		if sessionLimit > 0 && active >= int64(sessionLimit) {
			return ErrUploadSessionLimit
		}
		stored, err := repo.UserStoredFileBytes(reservation.UserID)
		if err != nil {
			return err
		}
		var pending int64
		if err := tx.Model(&model.UploadReservation{}).Select("COALESCE(SUM(size),0)").Where("user_id = ?", reservation.UserID).Scan(&pending).Error; err != nil {
			return err
		}
		if reservation.Size <= 0 || stored > storedLimit || pending > storedLimit-stored || reservation.Size > storedLimit-stored-pending {
			return ErrUploadStorageLimit
		}
		if communityVideoDailyLimit > 0 {
			dayStart := time.Date(now.UTC().Year(), now.UTC().Month(), now.UTC().Day(), 0, 0, 0, 0, time.UTC)
			var uploadedVideoToday int64
			if err := tx.Model(&model.Resource{}).
				Select("COALESCE(SUM(size),0)").
				Where("user_id = ? AND kind = ? AND status IN ? AND created_at >= ?", reservation.UserID, "video", []model.ResourceStatus{model.ResourceStatusReady, model.ResourceStatusPending}, dayStart).
				Scan(&uploadedVideoToday).Error; err != nil {
				return err
			}
			monotonicVideoToday, err := monotonicVideoDailyUploadBytes(tx, reservation.UserID, reservation.Day)
			if err != nil {
				return err
			}
			if max(uploadedVideoToday, monotonicVideoToday)+pending+reservation.Size > communityVideoDailyLimit {
				return ErrCommunityDailyUploadLimitExceeded
			}
		}
		if err := repo.ReserveDailyUpload(reservation.UserID, reservation.Day, reservation.Size, dailyLimit); err != nil {
			return err
		}
		return tx.Create(reservation).Error
	})
}

func (r *Repository) ReserveRetryDailyUploadWithCommunityQuota(userID, day string, size, dailyLimit, communityVideoDailyLimit int64, now time.Time) error {
	return r.db.Transaction(func(tx *gorm.DB) error {
		if err := lockUploadStorage(tx, userID); err != nil {
			return err
		}
		repo := New(tx)
		if communityVideoDailyLimit > 0 {
			used, err := repo.CommunityVideoDailyUsedBytes(userID, now)
			if err != nil {
				return err
			}
			if used+size > communityVideoDailyLimit {
				return ErrCommunityDailyUploadLimitExceeded
			}
		}
		return repo.ReserveDailyUpload(userID, day, size, dailyLimit)
	})
}

func (r *Repository) ReleaseUploadSession(userID, id string) error {
	return r.db.Transaction(func(tx *gorm.DB) error {
		if err := lockUploadStorage(tx, userID); err != nil {
			return err
		}
		var reservation model.UploadReservation
		if err := tx.Where("id = ? AND user_id = ?", id, userID).First(&reservation).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil
			}
			return err
		}
		if err := New(tx).ReleaseDailyUpload(userID, reservation.Day, reservation.Size); err != nil {
			return err
		}
		return tx.Delete(&reservation).Error
	})
}

// SaveResourceWithinStorageLimit publishes ready bytes and consumes the session
// reservation under the same database lock used by admission on every instance.
func (r *Repository) SaveResourceWithinStorageLimit(resource *model.Resource, limit, dailyLimit int64, reservationID string) error {
	var objectID string
	err := r.db.Transaction(func(tx *gorm.DB) error {
		if err := lockUploadStorage(tx, resource.UserID); err != nil {
			return err
		}
		now := time.Now()
		if reservationID != "" {
			var reservation model.UploadReservation
			if err := tx.Where("id = ? AND user_id = ? AND size = ? AND expires_at > ?", reservationID, resource.UserID, resource.Size, now).First(&reservation).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return ErrUploadReservationExpired
				}
				return err
			}
			day := now.UTC().Format("2006-01-02")
			if reservation.Day != day {
				repo := New(tx)
				if err := repo.ReserveDailyUpload(resource.UserID, day, reservation.Size, dailyLimit); err != nil {
					return err
				}
				if err := repo.ReleaseDailyUpload(resource.UserID, reservation.Day, reservation.Size); err != nil {
					return err
				}
			}
		}
		var previous model.Resource
		alreadyReady := resource.ID != "" &&
			tx.Select("status").Where("id = ?", resource.ID).First(&previous).Error == nil &&
			previous.Status == model.ResourceStatusReady
		// Save inside the transaction so physical-object deduplication uses the
		// existing usage query; rollback leaves the resource non-ready on denial.
		if err := tx.Save(resource).Error; err != nil {
			return err
		}
		boundObjectID, err := bindReadyResourceObject(tx, resource)
		if err != nil {
			return err
		}
		objectID = boundObjectID
		stored, err := New(tx).UserStoredFileBytes(resource.UserID)
		if err != nil {
			return err
		}
		var pending int64
		if err := tx.Model(&model.UploadReservation{}).Select("COALESCE(SUM(size),0)").Where("user_id = ? AND id <> ? AND expires_at > ?", resource.UserID, reservationID, now).Scan(&pending).Error; err != nil {
			return err
		}
		if stored > limit || pending > limit-stored {
			return ErrUploadStorageLimit
		}
		if !alreadyReady && resource.Kind == "video" && resource.Status == model.ResourceStatusReady && resource.Size > 0 {
			if err := recordMonotonicVideoDailyUpload(tx, resource.UserID, now.UTC().Format("2006-01-02"), resource.Size); err != nil {
				return err
			}
		}
		if reservationID != "" {
			if hasTableCached(tx, &model.DirectUploadSession{}) {
				if err := tx.Delete(&model.DirectUploadSession{}, "id = ? AND user_id = ?", reservationID, resource.UserID).Error; err != nil {
					return err
				}
			}
			return tx.Delete(&model.UploadReservation{}, "id = ? AND user_id = ?", reservationID, resource.UserID).Error
		}
		return nil
	})
	if err == nil && objectID != "" {
		resource.ObjectID = objectID
	}
	return err
}

// bindReadyResourceObject 在 ready 写事务内为本地或平台位置的新资源建立不可变对象绑定。
// 个人 OSS、归属不明和仍有待补传任务的本地文件保持未绑定，与 v130 迁移判定一致。
func bindReadyResourceObject(tx *gorm.DB, resource *model.Resource) (string, error) {
	if resource == nil || resource.Status != model.ResourceStatusReady || strings.TrimSpace(resource.ObjectKey) == "" || strings.TrimSpace(resource.ObjectID) != "" {
		return "", nil
	}
	if !hasTableCached(tx, &model.ResourceObject{}) {
		return "", nil
	}
	provider := firstResourceProvider(resource.Provider)
	if provider == "local" {
		if hasTableCached(tx, &model.ResourceOffloadJob{}) {
			var pending int64
			if err := tx.Model(&model.ResourceOffloadJob{}).
				Where("local_object_key = ? AND status IN ?", resource.ObjectKey, []model.ResourceOffloadStatus{model.ResourceOffloadStatusPending, model.ResourceOffloadStatusProcessing, model.ResourceOffloadStatusFailed}).
				Count(&pending).Error; err != nil {
				return "", err
			}
			if pending > 0 {
				return "", nil
			}
		}
	} else {
		if strings.TrimSpace(resource.StorageSettingID) == "" || !hasTableCached(tx, &model.StorageLocation{}) {
			return "", nil
		}
		var platform int64
		if err := tx.Model(&model.StorageLocation{}).Where("id = ? AND scope = 'platform'", resource.StorageSettingID).Count(&platform).Error; err != nil {
			return "", err
		}
		if platform == 0 {
			return "", nil
		}
	}
	object := resourceObjectFromResource(resource)
	if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(object).Error; err != nil {
		return "", err
	}
	if err := lockReadyResourceObject(tx, object.ID); err != nil {
		return "", err
	}
	bound := tx.Model(&model.Resource{}).
		Where("id = ? AND user_id = ? AND status = ? AND COALESCE(object_id, '') = ''", resource.ID, resource.UserID, model.ResourceStatusReady).
		UpdateColumn("object_id", object.ID)
	if bound.Error != nil {
		return "", bound.Error
	}
	if bound.RowsAffected != 1 {
		return "", ErrResourceObjectUnavailable
	}
	return object.ID, nil
}
