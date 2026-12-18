package repository

import (
	"testing"
	"time"

	"yingce/backend/internal/model"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestCanvasSummaryMetaListToleratesMalformedJSON(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file:"+newRepositoryID()+"?mode=memory&cache=shared"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.CanvasProject{}); err != nil {
		t.Fatal(err)
	}
	repo := &Repository{db: db}
	now := time.Now()
	if err := db.Create(&[]model.CanvasProject{
		{ID: "c-valid", UserID: "u-1", Title: "Valid", PayloadJSON: `{"nodes":[{"id":"n1"},{"id":"n2"}],"connections":[{"id":"e1"}]}`, UpdatedAt: now},
		{ID: "c-bad", UserID: "u-1", Title: "Corrupt", PayloadJSON: `{"nodes":[broken`, UpdatedAt: now.Add(-time.Minute)},
	}).Error; err != nil {
		t.Fatal(err)
	}
	metas, err := repo.CanvasSummaryMetaList("u-1")
	if err != nil {
		t.Fatalf("CanvasSummaryMetaList() error = %v", err)
	}
	if len(metas) != 2 {
		t.Fatalf("len(metas) = %d, want 2", len(metas))
	}
	if metas[0].ID != "c-valid" || metas[0].NodeCount != 2 || metas[0].EdgeCount != 1 {
		t.Fatalf("valid meta = %#v", metas[0])
	}
	if metas[1].ID != "c-bad" || metas[1].NodeCount != 0 || metas[1].EdgeCount != 0 {
		t.Fatalf("bad meta = %#v", metas[1])
	}
	// 直接验证 PG < 16 降级路径对损坏 JSON 同样具备容错能力。
	fallbackMetas, err := repo.canvasSummaryMetaListFallback("u-1")
	if err != nil || len(fallbackMetas) != 2 || fallbackMetas[0].NodeCount != 2 || fallbackMetas[1].NodeCount != 0 {
		t.Fatalf("fallback = %#v, err = %v", fallbackMetas, err)
	}
}
