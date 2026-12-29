package app

import (
	"strings"
	"testing"

	"yingce/backend/internal/model"
)

// TestDeleteDramaRollsBackProjectWhenDramaCleanupFails 删除作品时项目行与 drama_* 行必须一起提交：
// 作品数据清理失败不能留下“项目已删、drama_productions 仍在”的孤儿行。
func TestDeleteDramaRollsBackProjectWhenDramaCleanupFails(t *testing.T) {
	svc, fake := newDramaTestService(t)
	projectID := newDramaMaterialProject(t, svc, "事务删除")
	createDramaMaterial(t, svc, projectID, "character", "林逸")
	canvas := model.CanvasProject{ID: newID(), UserID: "usr-drama", ProjectID: projectID, Title: "分镜", PayloadJSON: `{"projectId":"` + projectID + `","nodes":[]}`}
	if err := fake.db.Create(&canvas).Error; err != nil {
		t.Fatal(err)
	}
	var castsBefore int64
	if err := fake.db.Model(&model.DramaCast{}).Where("project_id = ?", projectID).Count(&castsBefore).Error; err != nil {
		t.Fatal(err)
	}
	if castsBefore == 0 {
		t.Fatal("fixture should seed at least one drama cast")
	}
	if err := fake.db.Exec(`CREATE TRIGGER refuse_drama_delete BEFORE DELETE ON drama_productions BEGIN SELECT RAISE(ABORT, 'forced drama cleanup failure'); END;`).Error; err != nil {
		t.Fatalf("install trigger: %v", err)
	}
	err := svc.DeleteDrama("usr-drama", projectID)
	if err == nil || !strings.Contains(err.Error(), "forced drama cleanup failure") {
		t.Fatalf("DeleteDrama error = %v, want injected drama cleanup failure", err)
	}
	if _, err := svc.repo.ProjectForUser("usr-drama", projectID); err != nil {
		t.Fatalf("project must remain after failed drama cleanup: %v", err)
	}
	if _, err := svc.repo.DramaProduction(projectID); err != nil {
		t.Fatalf("drama production must remain after failed cleanup: %v", err)
	}
	var retained model.CanvasProject
	if err := fake.db.First(&retained, "id = ?", canvas.ID).Error; err != nil {
		t.Fatal(err)
	}
	if retained.ProjectID != projectID || retained.PayloadJSON != canvas.PayloadJSON {
		t.Fatal("canvas must remain linked to its project after a failed delete")
	}
	var castsAfter int64
	if err := fake.db.Model(&model.DramaCast{}).Where("project_id = ?", projectID).Count(&castsAfter).Error; err != nil {
		t.Fatal(err)
	}
	if castsAfter != castsBefore {
		t.Fatalf("drama casts after failed cleanup = %d, want %d", castsAfter, castsBefore)
	}
	if err := fake.db.Exec(`DROP TRIGGER refuse_drama_delete`).Error; err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteDrama("usr-drama", projectID); err != nil {
		t.Fatalf("DeleteDrama after clearing the injected failure: %v", err)
	}
	if _, err := svc.repo.ProjectForUser("usr-drama", projectID); err == nil {
		t.Fatal("project must be deleted after a successful drama delete")
	}
	if _, err := svc.repo.DramaProduction(projectID); err == nil {
		t.Fatal("drama production must be deleted after a successful drama delete")
	}
}
