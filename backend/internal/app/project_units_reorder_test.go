package app

import (
	"errors"
	"fmt"
	"testing"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"
	"yingce/backend/internal/database"
	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"
)

func TestProjectUnitsImportCountAndBatchedReorder(t *testing.T) {
	db := newSQLiteTestDB(t)
	db.Logger = logger.Default.LogMode(logger.Silent)
	if err := database.MigrateSchema(db); err != nil {
		t.Fatal(err)
	}
	repo := repository.New(db)
	svc := New(repo, t.TempDir())

	project := model.Project{
		ID:     "proj-reorder",
		UserID: "alice",
		Name:   "长篇测试",
	}
	if err := db.Create(&project).Error; err != nil {
		t.Fatal(err)
	}
	otherProject := model.Project{
		ID:     "proj-other",
		UserID: "alice",
		Name:   "其他项目",
	}
	if err := db.Create(&otherProject).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.ProjectUnit{ID: "foreign-unit", ProjectID: otherProject.ID, Kind: model.ProjectUnitKindChapter, Title: "外链", Position: 0}).Error; err != nil {
		t.Fatal(err)
	}

	const totalUnits = 245
	inputs := make([]CreateProjectUnitRequest, 0, totalUnits)
	for i := 0; i < totalUnits; i++ {
		inputs = append(inputs, CreateProjectUnitRequest{
			Kind:       string(model.ProjectUnitKindChapter),
			Title:      fmt.Sprintf("第%d章", i+1),
			SourceText: "正文",
		})
	}
	created, err := svc.ImportProjectUnits("alice", project.ID, ImportProjectUnitsRequest{Units: inputs})
	if err != nil {
		t.Fatal(err)
	}
	if len(created) != totalUnits {
		t.Fatalf("created = %d, want %d", len(created), totalUnits)
	}

	// Second import appends starting from existingCount without loading all rows.
	more, err := svc.ImportProjectUnits("alice", project.ID, ImportProjectUnitsRequest{
		Units: []CreateProjectUnitRequest{{Kind: string(model.ProjectUnitKindChapter), Title: "尾声", SourceText: "终"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if more[0].Position != totalUnits {
		t.Fatalf("second import start position = %d, want %d", more[0].Position, totalUnits)
	}

	allIDs, err := repo.ProjectUnitIDs(project.ID)
	if err != nil {
		t.Fatal(err)
	}
	reversed := make([]string, len(allIDs))
	for i := range allIDs {
		reversed[i] = allIDs[len(allIDs)-1-i]
	}
	if err := svc.ReorderProjectUnits("alice", project.ID, ReorderProjectUnitsRequest{UnitIDs: reversed}); err != nil {
		t.Fatal(err)
	}

	reordered, err := repo.ProjectUnitSummaries(project.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(reordered) != len(reversed) {
		t.Fatalf("reordered len = %d, want %d", len(reordered), len(reversed))
	}
	if reordered[0].ID != reversed[0] || reordered[0].Position != 0 || reordered[len(reordered)-1].ID != reversed[len(reversed)-1] {
		t.Fatalf("batched reorder mismatch: first=(%s,%d) last=(%s,%d)", reordered[0].ID, reordered[0].Position, reordered[len(reordered)-1].ID, reordered[len(reordered)-1].Position)
	}

	// Repository ReorderProjectUnits rolls back all chunks if a missing/foreign ID appears in later chunk.
	badOrder := append([]string(nil), allIDs...)
	badOrder[len(badOrder)-1] = "foreign-unit"
	if err := repo.ReorderProjectUnits(project.ID, badOrder); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("expected ErrRecordNotFound on foreign unit ID, got %v", err)
	}
	afterRollback, err := repo.ProjectUnitSummaries(project.ID)
	if err != nil {
		t.Fatal(err)
	}
	if afterRollback[0].ID != reversed[0] {
		t.Fatalf("expected transaction rollback preserving previous order, got first=%s want=%s", afterRollback[0].ID, reversed[0])
	}
}
