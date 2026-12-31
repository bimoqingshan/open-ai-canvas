package model

import "time"

type UserAppearance struct {
	UserID              string `gorm:"primaryKey;size:36"`
	AssistantResourceID string `gorm:"size:36;index"`
	AssistantAvatarJSON string `gorm:"type:text;not null"`
	UpdatedAt           time.Time
}
