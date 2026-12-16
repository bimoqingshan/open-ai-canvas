package model

import "time"

// ExternalAccessToken 是外部 Agent 与 CLI 使用的个人访问密钥（PAT）。
// 仅保存 SHA-256 哈希与脱敏前缀，完整明文只在创建瞬间返回一次。
type ExternalAccessToken struct {
	ID          string     `json:"id" gorm:"primaryKey;size:36"`
	UserID      string     `json:"-" gorm:"index;size:36;not null"`
	Name        string     `json:"name" gorm:"size:80;not null"`
	TokenPrefix string     `json:"tokenPrefix" gorm:"size:32;not null"`
	TokenHash   string     `json:"-" gorm:"uniqueIndex;size:64;not null"`
	ScopesJSON  string     `json:"-" gorm:"type:text;not null"`
	ExpiresAt   *time.Time `json:"expiresAt,omitempty" gorm:"index"`
	LastUsedAt  *time.Time `json:"lastUsedAt,omitempty"`
	LastUsedIP  string     `json:"lastUsedIp,omitempty" gorm:"size:64"`
	RevokedAt   *time.Time `json:"revokedAt,omitempty" gorm:"index"`
	CreatedAt   time.Time  `json:"createdAt" gorm:"index"`
	UpdatedAt   time.Time  `json:"updatedAt"`
}

func (ExternalAccessToken) TableName() string { return "linghua_external_access_tokens" }
