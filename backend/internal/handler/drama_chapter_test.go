package handler

import (
	"encoding/json"
	"net/http"
	"testing"

	"yingce/backend/internal/model"
)

func TestDramaChapterPatchAcceptsOptionalVersionAndRejectsStaleEdits(t *testing.T) {
	db, _, request := dramaPresetTestAPI(t)
	for _, row := range []any{
		&model.Project{ID: "show", UserID: "owner", Type: "short-drama", Status: model.ProjectStatusActive},
		&model.DramaProduction{ProjectID: "show", UserID: "owner", Status: model.DramaStatusPaused, SettingsJSON: "{}"},
		&model.ProjectUnit{ID: "chapter", ProjectID: "show", Kind: model.ProjectUnitKindChapter, Title: "第一章", SourceText: "渡口", WordCount: 2},
	} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	const path = "/show/chapters/chapter"
	var saved struct{ Chapter model.ProjectUnit }
	if err := json.Unmarshal(request(http.MethodPatch, path, "owner", map[string]any{"text": "清晨的渡口"}, http.StatusOK), &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Chapter.SourceText != "清晨的渡口" || saved.Chapter.UpdatedAt.IsZero() {
		t.Fatalf("unversioned web edit failed: %+v", saved)
	}
	edit := map[string]any{"title": "第一章·清晨", "expectedUpdatedAt": saved.Chapter.UpdatedAt}
	request(http.MethodPatch, path, "reader", edit, http.StatusNotFound)
	request(http.MethodPatch, "/show/chapters/missing", "owner", edit, http.StatusNotFound)
	request(http.MethodPatch, path, "owner", edit, http.StatusOK)
	edit["title"] = "不应覆盖"
	request(http.MethodPatch, path, "owner", edit, http.StatusConflict)
	edit["expectedUpdatedAt"] = "invalid"
	request(http.MethodPatch, path, "owner", edit, http.StatusBadRequest)
	if err := json.Unmarshal(request(http.MethodGet, path, "owner", nil, http.StatusOK), &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Chapter.Title != "第一章·清晨" || saved.Chapter.SourceText != "清晨的渡口" {
		t.Fatalf("stale edit overwrote chapter: %+v", saved)
	}
}
