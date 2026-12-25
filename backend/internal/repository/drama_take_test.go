package repository

import (
	"database/sql"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"yingce/backend/internal/model"
)

func TestCreateDramaTakeVersioningAndDedup(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.DramaProduction{}, &model.DramaTake{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.DramaProduction{ProjectID: "proj-1", UserID: "user-1", Status: model.DramaStatusRunning}).Error; err != nil {
		t.Fatal(err)
	}

	repo := New(db)
	now := time.Now()
	first := &model.DramaTake{
		ID:         "take-1",
		ProjectID:  "proj-1",
		OwnerID:    "cast-1",
		Kind:       "cast",
		ResourceID: "res-1",
		TaskID:     "task-1",
		Prompt:     "first",
		CreatedAt:  now,
	}
	if err := repo.CreateDramaTake(first); err != nil {
		t.Fatalf("create first take: %v", err)
	}
	if first.Version != 1 {
		t.Fatalf("first take version = %d, want 1", first.Version)
	}

	dup := &model.DramaTake{
		ID:         "take-dup",
		ProjectID:  "proj-1",
		OwnerID:    "cast-1",
		Kind:       "cast",
		ResourceID: "res-1",
		TaskID:     "task-1",
		Prompt:     "dup",
		CreatedAt:  now.Add(time.Second),
	}
	if err := repo.CreateDramaTake(dup); err != nil {
		t.Fatalf("create duplicate take: %v", err)
	}

	second := &model.DramaTake{
		ID:         "take-2",
		ProjectID:  "proj-1",
		OwnerID:    "cast-1",
		Kind:       "cast",
		ResourceID: "res-2",
		TaskID:     "task-2",
		Prompt:     "second",
		CreatedAt:  now.Add(2 * time.Second),
	}
	if err := repo.CreateDramaTake(second); err != nil {
		t.Fatalf("create second take: %v", err)
	}
	if second.Version != 2 {
		t.Fatalf("second take version = %d, want 2", second.Version)
	}

	var count int64
	if err := db.Model(&model.DramaTake{}).Where("owner_id = ? AND kind = ?", "cast-1", "cast").Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("take count = %d, want 2", count)
	}
}

func TestDramaProductionLockQuerySelectsProjectID(t *testing.T) {
	db, err := gorm.Open(postgres.New(postgres.Config{
		Conn:                 &sql.DB{},
		PreferSimpleProtocol: true,
	}), &gorm.Config{
		DryRun:               true,
		DisableAutomaticPing: true,
	})
	if err != nil {
		t.Fatalf("open dry-run postgres db: %v", err)
	}

	var lockProd model.DramaProduction
	stmt := dramaProductionLockQuery(db, "proj-1").First(&lockProd).Statement
	if stmt.Error != nil {
		t.Fatalf("statement error: %v", stmt.Error)
	}

	sql := stmt.SQL.String()
	upperSQL := strings.ToUpper(sql)
	if !strings.Contains(sql, "project_id") {
		t.Fatalf("expected SQL to select project_id, got: %s", sql)
	}
	if !strings.Contains(upperSQL, "FOR UPDATE") {
		t.Fatalf("expected SQL to contain FOR UPDATE, got: %s", sql)
	}
	if strings.Contains(upperSQL, "SELECT ID") || strings.Contains(sql, `"id"`) {
		t.Fatalf("expected SQL not to reference nonexistent id column, got: %s", sql)
	}
	if stmt.Schema == nil {
		t.Fatalf("expected statement schema to be parsed")
	}
	if stmt.Schema.LookUpField("project_id") == nil {
		t.Fatalf("expected drama_productions schema to contain project_id field")
	}
	if stmt.Schema.LookUpField("id") != nil {
		t.Fatalf("expected drama_productions schema not to contain id field")
	}
}
