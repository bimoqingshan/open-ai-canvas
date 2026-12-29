package app

import (
	"testing"

	"gorm.io/gorm"

	"yingce/backend/internal/model"
)

func pluginRetryArchive(t *testing.T) []byte {
	t.Helper()
	return testPluginPackage(t, []byte(`{"apiVersion":"yingce.plugin/v2","id":"retry-provider","version":"1.0.0","name":"Retry","author":"Test","documentation":"# Retry","contributes":{"providers":[{"id":"retry-provider-video","label":"Retry Video","capabilities":["video"],"scopes":["admin.system-channel","canvas"],"create":{"method":"POST","path":"/create"},"poll":{"method":"GET","path":"/poll/{{taskId}}"},"response":{"taskIdPaths":["id"],"statusPaths":["status"]}}]}}`))
}

func newPluginRetryService(t *testing.T) (*Service, *gorm.DB) {
	t.Helper()
	svc, db := newChannelModelTestService(t)
	if err := db.AutoMigrate(&model.PluginPlatformState{}, &model.UserPluginState{}, &model.AdminAuditEvent{}); err != nil {
		t.Fatal(err)
	}
	runtime, err := newPluginRuntime(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	svc.pluginRuntime = runtime
	return svc, db
}

func TestInstallPluginForAdminRetryPersistsPlatformState(t *testing.T) {
	svc, db := newPluginRetryService(t)
	admin := &model.User{ID: "admin", Role: model.UserRoleAdmin}
	archive := pluginRetryArchive(t)
	if err := db.Exec(`CREATE TRIGGER fail_plugin_state BEFORE INSERT ON plugin_platform_states BEGIN SELECT RAISE(ABORT, 'injected platform state failure'); END;`).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := svc.InstallPluginForAdmin(admin, archive, "retry.yingce-plugin"); err == nil {
		t.Fatal("first install must fail when platform state cannot be saved")
	}
	if err := db.Exec(`DROP TRIGGER fail_plugin_state`).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := svc.InstallPluginForAdmin(admin, archive, "retry.yingce-plugin"); err != nil {
		t.Fatalf("retry InstallPluginForAdmin() error = %v", err)
	}
	var state model.PluginPlatformState
	if err := db.First(&state, "plugin_id = ?", "retry-provider").Error; err != nil {
		t.Fatalf("plugin platform state missing after retry: %v", err)
	}
	if !state.Available {
		t.Fatal("retried install is not enabled")
	}
	state.Available = false
	state.UpdatedBy = "second-admin"
	if err := svc.repo.SavePluginPlatformState(&state); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.InstallPluginForAdmin(admin, archive, "retry.yingce-plugin"); err != nil {
		t.Fatal(err)
	}
	saved, err := svc.repo.PluginPlatformState(state.PluginID)
	if err != nil || saved == nil || saved.Available || saved.UpdatedBy != state.UpdatedBy {
		t.Fatalf("duplicate upload changed the administrator's setting: state=%+v err=%v", saved, err)
	}
	var audits int64
	if err := db.Model(&model.AdminAuditEvent{}).Where("target_id = ? AND action = ?", "retry-provider", "plugin.install").Count(&audits).Error; err != nil {
		t.Fatal(err)
	}
	if audits != 1 {
		t.Fatalf("plugin.install audit count = %d, want 1 after retry", audits)
	}
}

func TestUninstallPluginForAdminRetriesCleanupAfterStateDeleteFailure(t *testing.T) {
	svc, db := newPluginRetryService(t)
	admin := &model.User{ID: "admin", Role: model.UserRoleAdmin}
	archive := pluginRetryArchive(t)
	if _, err := svc.InstallPluginForAdmin(admin, archive, "retry.yingce-plugin"); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.UserPluginState{ID: "s1", UserID: "u1", PluginID: "retry-provider"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`CREATE TRIGGER fail_plugin_state_delete BEFORE DELETE ON plugin_platform_states BEGIN SELECT RAISE(ABORT, 'injected platform state delete failure'); END;`).Error; err != nil {
		t.Fatal(err)
	}
	if err := svc.UninstallPluginForAdmin(admin, "retry-provider"); err == nil {
		t.Fatal("first uninstall must fail when platform state delete fails")
	}
	if state, err := svc.repo.UserPluginState("u1", "retry-provider"); err != nil || state == nil {
		t.Fatalf("failed cleanup must leave user state intact: %v", err)
	}
	if err := db.Exec(`DROP TRIGGER fail_plugin_state_delete`).Error; err != nil {
		t.Fatal(err)
	}
	if err := svc.UninstallPluginForAdmin(admin, "retry-provider"); err != nil {
		t.Fatalf("retry UninstallPluginForAdmin() error = %v", err)
	}
	if err := svc.UninstallPluginForAdmin(admin, "retry-provider"); err == nil {
		t.Fatal("uninstall must reject a missing plugin with no leftover state")
	}
	if state, err := svc.repo.PluginPlatformState("retry-provider"); err != nil || state != nil {
		t.Fatalf("platform state still present: state=%+v err=%v", state, err)
	}
	if state, err := svc.repo.UserPluginState("u1", "retry-provider"); err != nil || state != nil {
		t.Fatalf("user state still present: state=%+v err=%v", state, err)
	}
	var audits int64
	if err := db.Model(&model.AdminAuditEvent{}).Where("target_id = ? AND action = ?", "retry-provider", "plugin.uninstall").Count(&audits).Error; err != nil {
		t.Fatal(err)
	}
	if audits != 1 {
		t.Fatalf("plugin.uninstall audit count = %d, want 1", audits)
	}
}

func TestInstallPluginForAdminRetriesAfterAuditFailure(t *testing.T) {
	svc, db := newPluginRetryService(t)
	admin := &model.User{ID: "admin", Role: model.UserRoleAdmin}
	archive := pluginRetryArchive(t)
	if err := db.Exec(`CREATE TRIGGER fail_install_log BEFORE INSERT ON admin_audit_events BEGIN SELECT RAISE(ABORT, 'injected audit failure'); END;`).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := svc.InstallPluginForAdmin(admin, archive, "retry.yingce-plugin"); err == nil {
		t.Fatal("expected audit failure")
	}
	if state, err := svc.repo.PluginPlatformState("retry-provider"); err != nil || state != nil {
		t.Fatalf("failed audit must roll back state: state=%+v err=%v", state, err)
	}
	if err := db.Exec(`DROP TRIGGER fail_install_log`).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := svc.InstallPluginForAdmin(admin, archive, "retry.yingce-plugin"); err != nil {
		t.Fatal(err)
	}
	events, count, err := svc.repo.AdminAuditEvents("plugin", "retry-provider", 5, 0)
	if err != nil || count != 1 || len(events) != 1 || events[0].Action != "plugin.install" {
		t.Fatalf("expected single install event after retry: events=%+v err=%v", events, err)
	}
}
