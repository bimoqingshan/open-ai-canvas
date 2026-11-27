package database

import (
	"testing"

	"yingce/backend/internal/model"
)

func TestMigrateEcommerceActiveRoundIDRepairsSchemaDrift(t *testing.T) {
	db, err := Open(Config{Driver: "sqlite", DSN: "file:" + t.Name() + "?mode=memory&cache=shared"})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.Exec("CREATE TABLE ecommerce_projects (id TEXT PRIMARY KEY)").Error; err != nil {
		t.Fatal(err)
	}

	for attempt := 0; attempt < 2; attempt++ {
		if err := migrateEcommerceActiveRoundID(db); err != nil {
			t.Fatalf("repair attempt %d: %v", attempt+1, err)
		}
	}
	if !db.Migrator().HasColumn(&model.EcommerceProject{}, "ActiveRoundID") {
		t.Fatal("active_round_id column was not restored")
	}
	if !db.Migrator().HasIndex(&model.EcommerceProject{}, "ActiveRoundID") {
		t.Fatal("active_round_id index was not restored")
	}
}
