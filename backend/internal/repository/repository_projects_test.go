package repository

import (
	"fmt"
	"math"
	"path/filepath"
	"testing"

	"yingce/backend/internal/model"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestProjectsPageAndDramaProjectsPageClampExtremePagination(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "pagination.db")), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatal(err)
	}
	closeTestDatabase(t, db)
	if err := db.AutoMigrate(&model.Project{}, &model.DramaProduction{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.Project{ID: "p1", UserID: "u1", Name: "Drama 1"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.DramaProduction{ProjectID: "p1", UserID: "u1", Status: model.DramaStatusDraft}).Error; err != nil {
		t.Fatal(err)
	}
	repo := New(db)

	for _, tc := range []struct {
		page     int
		pageSize int
		wantLen  int
	}{
		{page: 0, pageSize: 0, wantLen: 1},
		{page: -5, pageSize: -10, wantLen: 1},
		{page: 1, pageSize: 1000000, wantLen: 1},
		{page: math.MaxInt, pageSize: 1000000, wantLen: 0},
	} {
		projects, total, err := repo.ProjectsPage("u1", tc.page, tc.pageSize)
		if err != nil {
			t.Fatalf("ProjectsPage(%d, %d) failed: %v", tc.page, tc.pageSize, err)
		}
		if total != 1 || len(projects) != tc.wantLen {
			t.Fatalf("ProjectsPage(%d, %d) = (len=%d, total=%d), want (len=%d, total=1)", tc.page, tc.pageSize, len(projects), total, tc.wantLen)
		}
		dramas, dramaTotal, err := repo.DramaProjectsPage("u1", "", "", tc.page, tc.pageSize)
		if err != nil {
			t.Fatalf("DramaProjectsPage(%d, %d) failed: %v", tc.page, tc.pageSize, err)
		}
		if dramaTotal != 1 || len(dramas) != tc.wantLen {
			t.Fatalf("DramaProjectsPage(%d, %d) = (len=%d, total=%d), want (len=%d, total=1)", tc.page, tc.pageSize, len(dramas), dramaTotal, tc.wantLen)
		}
	}
}

func TestProjectSummaryCountsBatchChunksOverSQLiteLimit(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "summary_chunks.db")), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatal(err)
	}
	closeTestDatabase(t, db)
	if err := db.AutoMigrate(&model.ProjectUnit{}, &model.CanvasProject{}, &model.ProjectAssetLink{}); err != nil {
		t.Fatal(err)
	}

	const totalProjects = 1050
	projectIDs := make([]string, 0, totalProjects)
	for i := 0; i < totalProjects; i++ {
		projectIDs = append(projectIDs, fmt.Sprintf("proj-%04d", i))
	}
	// Seed records in first, middle, and last chunks to verify accumulation across all chunks.
	targets := []string{projectIDs[0], projectIDs[500], projectIDs[totalProjects-1]}
	for idx, pid := range targets {
		if err := db.Create(&model.ProjectUnit{
			ID: fmt.Sprintf("u-done-%d", idx), ProjectID: pid, Kind: model.ProjectUnitKindChapter,
			Title: "done", Status: model.ProjectUnitStatusCompleted,
		}).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&model.ProjectUnit{
			ID: fmt.Sprintf("u-draft-%d", idx), ProjectID: pid, Kind: model.ProjectUnitKindChapter,
			Title: "draft", Status: model.ProjectUnitStatusDraft,
		}).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&model.CanvasProject{
			ID: fmt.Sprintf("c-%d", idx), UserID: "u1", ProjectID: pid, Title: "canvas", PayloadJSON: `{}`,
		}).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&model.ProjectAssetLink{
			ID: fmt.Sprintf("l-%d", idx), ProjectID: pid, AssetID: fmt.Sprintf("a-%d", idx),
		}).Error; err != nil {
			t.Fatal(err)
		}
	}

	counts, err := New(db).ProjectSummaryCountsBatch("u1", projectIDs)
	if err != nil {
		t.Fatalf("ProjectSummaryCountsBatch failed for %d projectIDs: %v", totalProjects, err)
	}
	for _, pid := range targets {
		if counts.UnitCounts[pid] != 2 || counts.CompletedUnitCounts[pid] != 1 || counts.CanvasCounts[pid] != 1 || counts.AssetCounts[pid] != 1 {
			t.Fatalf("counts for %s = (units=%d completed=%d canvases=%d assets=%d), want (2,1,1,1)",
				pid, counts.UnitCounts[pid], counts.CompletedUnitCounts[pid], counts.CanvasCounts[pid], counts.AssetCounts[pid])
		}
	}
}
