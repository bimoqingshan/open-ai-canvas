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
		usage, err := uploadReservationsAt(r.db, userID, now)
		if err != nil {
			return 0, err
		}
		pending = usage.bytes
	}
	return max(uploadedVideoToday, monotonicToday) + pending, nil
}

var ErrUploadStorageLimit = errors.New("账号存储容量不足")
var ErrUploadSessionLimit = errors.New("同时进行中的上传过多，请稍后重试")
var ErrUploadReservationExpired = errors.New("上传会话不存在或已过期，请重新导入")
var ErrUploadInProgress = errors.New("相同素材正在上传，请稍后重试")
var ErrUploadIdentityConflict = errors.New("上传幂等标识已用于其他文件")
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

type uploadReservationUsage struct {
	active  int
	bytes   int64
	expired []model.UploadReservation
}

// SQLite 按文本比较时间会误判含不同时区偏移的记录，统一按实际到期时刻统计。
func uploadReservationsAt(tx *gorm.DB, userID string, now time.Time) (uploadReservationUsage, error) {
	var usage uploadReservationUsage
	var rows []model.UploadReservation
	if err := tx.Where("user_id = ?", userID).Find(&rows).Error; err != nil {
		return usage, err
	}
	for _, row := range rows {
		if row.ExpiresAt.After(now) {
			usage.active++
			usage.bytes += row.Size
		} else {
			usage.expired = append(usage.expired, row)
		}
	}
	return usage, nil
}

// 调用方持有账号上传锁。释放预扣日额度与删除预留必须在同一事务中完成。
func refreshUploadReservations(tx *gorm.DB, userID string, now time.Time) (uploadReservationUsage, error) {
	usage, err := uploadReservationsAt(tx, userID, now)
	if err != nil {
		return usage, err
	}
	repo := New(tx)
	for _, old := range usage.expired {
		if old.Size > 0 && old.Day != "" {
			if err := repo.ReleaseDailyUpload(userID, old.Day, old.Size); err != nil {
				return usage, err
			}
		}
		if err := tx.Delete(&old).Error; err != nil {
			return usage, err
		}
	}
	return usage, nil
}

func (r *Repository) UploadStorageSnapshot(userID string) (int64, int64, error) {
	var stored, pending int64
	err := r.db.Transaction(func(tx *gorm.DB) error {
		if err := lockUploadStorage(tx, userID); err != nil {
			return err
		}
		usage, err := refreshUploadReservations(tx, userID, time.Now())
		if err != nil {
			return err
		}
		pending = usage.bytes
		stored, err = New(tx).UserStoredFileBytes(userID)
		return err
	})
	return stored, pending, err
}

func (r *Repository) ReserveUploadSession(reservation *model.UploadReservation, dailyLimit, storedLimit int64, sessionLimit int) error {
	return r.ReserveUploadSessionWithCommunityQuota(reservation, dailyLimit, storedLimit, sessionLimit, 0, nil)
}

func (r *Repository) ReserveUploadSessionWithCommunityQuota(reservation *model.UploadReservation, dailyLimit, storedLimit int64, sessionLimit int, communityVideoDailyLimit int64, uploadKey *string) error {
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
		usage, err := refreshUploadReservations(tx, reservation.UserID, now)
		if err != nil {
			return err
		}
		if sessionLimit > 0 && usage.active >= sessionLimit {
			return ErrUploadSessionLimit
		}
		if uploadKey != nil {
			existing, err := repo.ResourceByUploadKey(reservation.UserID, *uploadKey)
			if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}
			if existing != nil {
				switch existing.Status {
				case model.ResourceStatusPending:
					return ErrUploadInProgress
				case model.ResourceStatusReady:
					if existing.Size != reservation.Size {
						return ErrUploadIdentityConflict
					}
					// 已就绪的重传只占并发名额，零字节预留不能提交新资源。
					reservation.Size = 0
					return tx.Create(reservation).Error
				}
			}
		}
		stored, err := repo.UserStoredFileBytes(reservation.UserID)
		if err != nil {
			return err
		}
		pending := usage.bytes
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
		if reservation.Size > 0 {
			if err := New(tx).ReleaseDailyUpload(userID, reservation.Day, reservation.Size); err != nil {
				return err
			}
		}
		return tx.Delete(&reservation).Error
	})
}

func (r *Repository) ActiveUploadReservation(userID, id string, size int64, now time.Time) (*model.UploadReservation, error) {
	var reservation model.UploadReservation
	if err := r.db.Where("id = ? AND user_id = ? AND size = ?", id, userID, size).First(&reservation).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrUploadReservationExpired
		}
		return nil, err
	}
	if !reservation.ExpiresAt.After(now) {
		return nil, ErrUploadReservationExpired
	}
	return &reservation, nil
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
			repo := New(tx)
			reservation, err := repo.ActiveUploadReservation(resource.UserID, reservationID, resource.Size, now)
			if err != nil {
				return err
			}
			day := now.UTC().Format("2006-01-02")
			if reservation.Day != day {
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
		usage, err := uploadReservationsAt(tx.Where("id <> ?", reservationID), resource.UserID, now)
		if err != nil {
			return err
		}
		if stored > limit || usage.bytes > limit-stored {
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
