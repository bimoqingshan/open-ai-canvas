package repository

import (
	"fmt"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"yingce/backend/internal/model"
)

func TestTasksWithWorkbenchKindRequiresMatchingTaskType(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.Task{}); err != nil {
		t.Fatal(err)
	}

	legacyImage := `{"metadata":{"source":"workbench","workbenchKind":"image"}}`
	legacyVideo := `{"metadata":{"source":"workbench","workbenchKind":"video"}}`
	createdAt := time.Now()
	tasks := []model.Task{
		{ID: "image-column", UserID: "user", Type: "canvas_image", WorkbenchKind: "image", InputJSON: `{}`, CreatedAt: createdAt},
		{ID: "image-legacy", UserID: "user", Type: "canvas_image", InputJSON: legacyImage, CreatedAt: createdAt.Add(time.Second)},
		{ID: "video-column", UserID: "user", Type: "canvas_video", WorkbenchKind: "video", InputJSON: `{}`, CreatedAt: createdAt.Add(2 * time.Second)},
		{ID: "video-legacy", UserID: "user", Type: "canvas_video", InputJSON: legacyVideo, CreatedAt: createdAt.Add(3 * time.Second)},
		{ID: "wrong-column-kind", UserID: "user", Type: "canvas_video", WorkbenchKind: "image", InputJSON: `{}`, CreatedAt: createdAt.Add(4 * time.Second)},
		{ID: "wrong-legacy-type", UserID: "user", Type: "canvas_video", InputJSON: legacyImage, CreatedAt: createdAt.Add(5 * time.Second)},
		{ID: "wrong-source", UserID: "user", Type: "canvas_image", InputJSON: `{"metadata":{"source":"canvas","workbenchKind":"image"}}`, CreatedAt: createdAt.Add(6 * time.Second)},
		{ID: "other-user", UserID: "other", Type: "canvas_image", InputJSON: legacyImage, CreatedAt: createdAt.Add(7 * time.Second)},
	}
	if err := db.Create(&tasks).Error; err != nil {
		t.Fatal(err)
	}

	repo := New(db)
	for _, tc := range []struct {
		kind string
		want map[string]bool
	}{
		{kind: "image", want: map[string]bool{"image-column": true, "image-legacy": true}},
		{kind: "video", want: map[string]bool{"video-column": true, "video-legacy": true}},
	} {
		got, err := repo.TasksWithWorkbenchKind("user", 50, "", false, tc.kind)
		if err != nil {
			t.Fatalf("list %s tasks: %v", tc.kind, err)
		}
		if len(got) != len(tc.want) {
			t.Fatalf("%s task IDs = %#v, want %d tasks", tc.kind, got, len(tc.want))
		}
		for _, task := range got {
			if !tc.want[task.ID] {
				t.Errorf("%s list included unexpected task %q (type=%q kind=%q)", tc.kind, task.ID, task.Type, task.WorkbenchKind)
			}
			delete(tc.want, task.ID)
		}
		if len(tc.want) != 0 {
			t.Errorf("%s list omitted expected task IDs: %#v", tc.kind, tc.want)
		}
	}
}

func TestTasksWithWorkbenchKindToleratesEmptyAndMalformedInputJSON(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.Task{}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	tasks := []model.Task{
		{ID: "empty-json", UserID: "user", Type: "canvas_image", InputJSON: "", CreatedAt: now},
		{ID: "malformed-json", UserID: "user", Type: "canvas_image", InputJSON: `{"metadata":{"source":"workbench","workbenchKind":"image"`, CreatedAt: now.Add(time.Second)},
		{ID: "null-json", UserID: "user", Type: "canvas_image", InputJSON: `null`, CreatedAt: now.Add(2 * time.Second)},
		{ID: "valid-legacy", UserID: "user", Type: "canvas_image", InputJSON: `{"metadata":{"source":"workbench","workbenchKind":"image"}}`, CreatedAt: now.Add(3 * time.Second)},
		{ID: "valid-column", UserID: "user", Type: "canvas_image", WorkbenchKind: "image", InputJSON: `{broken`, CreatedAt: now.Add(4 * time.Second)},
	}
	if err := db.Create(&tasks).Error; err != nil {
		t.Fatal(err)
	}
	repo := New(db)
	got, err := repo.TasksWithWorkbenchKind("user", 50, "", false, "image")
	if err != nil {
		t.Fatalf("TasksWithWorkbenchKind failed on empty/malformed JSON: %v", err)
	}
	if len(got) != 2 || got[0].ID != "valid-column" || got[1].ID != "valid-legacy" {
		t.Fatalf("unexpected tasks: %#v", got)
	}
}

func TestTasksPageCursorPaginationBeyond100(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.Task{}); err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	tasks := make([]model.Task, 0, 125)
	for i := 0; i < 125; i++ {
		// Group 5 tasks onto the exact same timestamp to verify ID tie-breaking.
		tasks = append(tasks, model.Task{
			ID:        fmt.Sprintf("task-%03d", i),
			UserID:    "user",
			Type:      "canvas_image",
			CreatedAt: base.Add(time.Duration(i/5) * time.Second),
		})
	}
	if err := db.CreateInBatches(tasks, 50).Error; err != nil {
		t.Fatal(err)
	}
	repo := New(db)
	var beforeCreated *time.Time
	beforeID := ""
	seen := make(map[string]struct{}, 125)
	pages := 0
	for {
		page, hasMore, err := repo.TasksPage("user", 50, "", false, "", beforeCreated, beforeID)
		if err != nil {
			t.Fatal(err)
		}
		pages++
		for _, item := range page {
			if _, dup := seen[item.ID]; dup {
				t.Fatalf("duplicate task across pages: %s", item.ID)
			}
			seen[item.ID] = struct{}{}
		}
		if !hasMore {
			break
		}
		last := page[len(page)-1]
		tCopy := last.CreatedAt
		beforeCreated = &tCopy
		beforeID = last.ID
		if pages > 10 {
			t.Fatal("pagination did not terminate")
		}
	}
	if pages != 3 || len(seen) != 125 {
		t.Fatalf("pages=%d seen=%d, want 3 and 125", pages, len(seen))
	}
}
