package database

import (
	"testing"

	"yingce/backend/internal/model"
)

func TestVoiceBindingMigrationPreservesExistingProfiles(t *testing.T) {
	db, err := Open(Config{Driver: "sqlite", DSN: "file:" + t.Name() + "?mode=memory&cache=shared"})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := MigrateSchema(db); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrator().DropTable(&model.VoiceProviderBinding{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Delete(&yingceSchemaMigration{}, "version = ?", 7).Error; err != nil {
		t.Fatal(err)
	}
	old := model.VoiceProfile{ID: "original", UserID: "speaker", Name: "旧旁白", Provider: "sample", VoiceKey: "sample:original", SampleResourceID: "recording", Status: "active"}
	if err := db.Create(&old).Error; err != nil {
		t.Fatal(err)
	}
	if err := MigrateSchema(db); err != nil {
		t.Fatal(err)
	}
	var restored model.VoiceProfile
	if err := db.First(&restored, "id = ?", old.ID).Error; err != nil || restored.Name != old.Name || restored.VoiceKey != old.VoiceKey || restored.SampleResourceID != old.SampleResourceID {
		t.Fatalf("existing voice profile changed: %+v %v", restored, err)
	}
	var bindings int64
	if err := db.Model(&model.VoiceProviderBinding{}).Count(&bindings).Error; err != nil || bindings != 0 {
		t.Fatalf("unexpected managed voice bindings: %d %v", bindings, err)
	}
	if !db.Migrator().HasIndex(&model.VoiceProviderBinding{}, "idx_channel_remote_voice") {
		t.Fatal("missing channel and remote voice uniqueness constraint")
	}
	if err := RequireSchemaVersion(db); err != nil {
		t.Fatal(err)
	}
}
