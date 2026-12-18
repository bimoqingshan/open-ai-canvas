package model

import (
	"encoding/json"
	"time"
)

type CanvasTransferExport struct {
	ID            string `gorm:"primaryKey;size:36"`
	UserID        string `gorm:"index;size:36"`
	Mode          string `gorm:"size:16"`
	ClaimHash     string `json:"-" gorm:"size:64"`
	SnapshotJSON  string `json:"-" gorm:"type:text"`
	ResourcesJSON string `json:"-" gorm:"type:text"`
	SummaryJSON   string `json:"-" gorm:"type:text;not null;default:''"`
	Enabled       bool
	ExpiresAt     time.Time `gorm:"index"`
	CreatedAt     time.Time
}

type CanvasTransferImport struct {
	ID            string    `json:"id" gorm:"primaryKey;size:36"`
	UserID        string    `json:"-" gorm:"size:36;uniqueIndex:idx_transfer_import_request,priority:1;index"`
	RequestID     string    `json:"-" gorm:"size:100;uniqueIndex:idx_transfer_import_request,priority:2"`
	Digest        string    `json:"-" gorm:"size:64"`
	ExportID      string    `json:"-" gorm:"size:36"`
	Mode          string    `json:"mode" gorm:"size:16"`
	Status        string    `json:"status" gorm:"size:20;index"`
	SnapshotJSON  string    `json:"-" gorm:"type:text"`
	IdentityJSON  string    `json:"-" gorm:"type:text"`
	ResourcesJSON string    `json:"-" gorm:"type:text"`
	TargetJSON    string    `json:"-" gorm:"type:text"`
	ResultJSON    string    `json:"-" gorm:"type:text"`
	SummaryJSON   string    `json:"-" gorm:"type:text;not null;default:''"`
	Error         string    `json:"error,omitempty" gorm:"type:text"`
	ErrorReason   string    `json:"reason,omitempty" gorm:"size:120"`
	ExpiresAt     time.Time `json:"expiresAt" gorm:"index"`
	CreatedAt     time.Time `json:"createdAt"`
	UpdatedAt     time.Time `json:"updatedAt"`
}

type CanvasTransferExportSummary struct {
	Title        string `json:"title,omitempty"`
	ProjectCount int    `json:"projectCount"`
	AssetCount   int    `json:"assetCount"`
	FileCount    int    `json:"fileCount"`
	Bytes        int64  `json:"bytes"`
}

type CanvasTransferImportSummary struct {
	ProjectCount int             `json:"projectCount"`
	AssetCount   int             `json:"assetCount"`
	Files        json.RawMessage `json:"files,omitempty"`
}

func ComputeCanvasTransferExportSummary(snapshotJSON string) string {
	if snapshotJSON == "" {
		return ""
	}
	var snapshot struct {
		Projects []map[string]any  `json:"projects"`
		Assets   []json.RawMessage `json:"assets"`
		Files    []struct {
			Bytes int64 `json:"bytes"`
		} `json:"files"`
	}
	if err := json.Unmarshal([]byte(snapshotJSON), &snapshot); err != nil {
		return ""
	}
	summary := CanvasTransferExportSummary{
		ProjectCount: len(snapshot.Projects),
		AssetCount:   len(snapshot.Assets),
		FileCount:    len(snapshot.Files),
	}
	if len(snapshot.Projects) > 0 {
		summary.Title, _ = snapshot.Projects[0]["title"].(string)
	}
	for _, file := range snapshot.Files {
		summary.Bytes += file.Bytes
	}
	encoded, err := json.Marshal(summary)
	if err != nil {
		return ""
	}
	return string(encoded)
}

func ComputeCanvasTransferImportSummary(snapshotJSON string) string {
	if snapshotJSON == "" {
		return ""
	}
	var snapshot struct {
		Projects []json.RawMessage `json:"projects"`
		Assets   []json.RawMessage `json:"assets"`
		Files    json.RawMessage   `json:"files"`
	}
	if err := json.Unmarshal([]byte(snapshotJSON), &snapshot); err != nil {
		return ""
	}
	files := snapshot.Files
	if len(files) == 0 || string(files) == "null" {
		files = json.RawMessage("[]")
	}
	summary := CanvasTransferImportSummary{
		ProjectCount: len(snapshot.Projects),
		AssetCount:   len(snapshot.Assets),
		Files:        files,
	}
	encoded, err := json.Marshal(summary)
	if err != nil {
		return ""
	}
	return string(encoded)
}
