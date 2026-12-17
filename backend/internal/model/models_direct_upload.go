package model

import "time"

// DirectUploadSession 持久化浏览器直传 S3/R2 的会话记录，
// 保证后端重启、崩溃或多实例场景下仍能回收过期未完成的分片或孤儿对象。
type DirectUploadSession struct {
	ID                string     `json:"id" gorm:"primaryKey;size:64"`
	UserID            string     `json:"-" gorm:"index;size:80;not null"`
	StorageSettingID  string     `json:"-" gorm:"size:64;not null;default:''"`
	Provider          string     `json:"-" gorm:"size:32;not null;default:''"`
	Endpoint          string     `json:"-" gorm:"type:text;not null;default:''"`
	Bucket            string     `json:"-" gorm:"size:160;not null;default:''"`
	ObjectKey         string     `json:"-" gorm:"type:text;not null"`
	Multipart         bool       `json:"-" gorm:"not null;default:false"`
	S3UploadID        string     `json:"-" gorm:"type:text;not null;default:''"`
	FileName          string     `json:"-" gorm:"size:255;not null;default:''"`
	Kind              string     `json:"-" gorm:"size:32;not null;default:''"`
	MimeType          string     `json:"-" gorm:"size:128;not null;default:''"`
	Size              int64      `json:"-" gorm:"not null;default:0"`
	Width             int        `json:"-" gorm:"not null;default:0"`
	Height            int        `json:"-" gorm:"not null;default:0"`
	DurationMs        int64      `json:"-" gorm:"not null;default:0"`
	IdempotencyKey    string     `json:"-" gorm:"size:128;not null;default:''"`
	Purpose           string     `json:"-" gorm:"size:64;not null;default:''"`
	ExpectedPartCount int        `json:"-" gorm:"not null;default:0"`
	CleanupAttempts   int        `json:"-" gorm:"not null;default:0"`
	NextAttemptAt     *time.Time `json:"-" gorm:"index"`
	ExpiresAt         time.Time  `json:"-" gorm:"index;not null"`
	CreatedAt         time.Time  `json:"createdAt" gorm:"index;not null"`
}

func (DirectUploadSession) TableName() string { return "linghua_direct_upload_sessions" }
