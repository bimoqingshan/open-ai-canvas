package app

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"

	"yingce/backend/internal/model"
)

func TestModelGroupOrderCorruptionDoesNotOverwriteOrBlockPublicCatalog(t *testing.T) {
	svc, db := newTimelineTaskTestService(t)
	admin := &model.User{ID: "admin", Role: model.UserRoleAdmin}
	for _, raw := range []string{`{invalid`, `{"order":"invalid"}`} {
		if err := svc.repo.SaveSystemSetting(&model.SystemSetting{Key: ModelGroupOrderKey, ValueJSON: raw}); err != nil {
			t.Fatal(err)
		}
		order, err := svc.publicModelGroupOrder()
		if err != nil || order == nil || len(order) != 0 {
			t.Fatalf("public order = %#v, err = %v", order, err)
		}
		var appErr *AppError
		_, err = svc.ModelGroupOrder(admin)
		if !errors.As(err, &appErr) || appErr.Status != http.StatusInternalServerError || !errors.Is(err, errModelGroupOrderCorrupt) {
			t.Fatalf("admin read = %v", err)
		}
		_, err = svc.SaveModelGroupOrder(admin, ModelGroupOrderRequest{Order: []string{"视频"}})
		if !errors.As(err, &appErr) || appErr.Status != http.StatusConflict || !errors.Is(err, errModelGroupOrderCorrupt) {
			t.Fatalf("admin save = %v", err)
		}
		row, err := svc.repo.SystemSetting(ModelGroupOrderKey)
		if err != nil || row.ValueJSON != raw {
			t.Fatalf("corrupt setting changed: %#v, err = %v", row, err)
		}
	}
	var count int64
	if err := db.Model(&model.AdminAuditEvent{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("audit rows = %d, err = %v", count, err)
	}
}

func TestModelGroupOrderAndAuditCommitTogether(t *testing.T) {
	svc, db := newTimelineTaskTestService(t)
	admin := &model.User{ID: "admin", Role: model.UserRoleAdmin}
	order, err := svc.ModelGroupOrder(admin)
	if err != nil || order == nil || len(order) != 0 {
		t.Fatalf("missing setting = %#v, err = %v", order, err)
	}
	if err := svc.repo.SaveSystemSetting(&model.SystemSetting{Key: ModelGroupOrderKey, ValueJSON: `{"order":["旧目录"]}`}); err != nil {
		t.Fatal(err)
	}
	want := []string{"视频", "文本"}
	order, err = svc.SaveModelGroupOrder(admin, ModelGroupOrderRequest{Order: []string{" 视频 ", "视频", "", "文本"}})
	if err != nil || !slices.Equal(order, want) {
		t.Fatalf("saved order = %#v, err = %v", order, err)
	}
	var event model.AdminAuditEvent
	if err := db.First(&event, "action = ? AND target_id = ?", "model_group_order.update", ModelGroupOrderKey).Error; err != nil {
		t.Fatal(err)
	}
	var metadata map[string][]string
	if err := json.Unmarshal([]byte(event.MetadataJSON), &metadata); err != nil || !slices.Equal(metadata["before"], []string{"旧目录"}) || !slices.Equal(metadata["after"], want) {
		t.Fatalf("audit = %s, err = %v", event.MetadataJSON, err)
	}
	if err := db.Exec("CREATE TRIGGER reject_audit BEFORE INSERT ON admin_audit_events BEGIN SELECT RAISE(ABORT, 'failed audit'); END").Error; err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SaveModelGroupOrder(admin, ModelGroupOrderRequest{Order: []string{"图片"}}); err == nil {
		t.Fatal("save ignored failed audit")
	}
	order, err = svc.ModelGroupOrder(admin)
	if err != nil || !slices.Equal(order, want) {
		t.Fatalf("order after rollback = %#v, err = %v", order, err)
	}
}
