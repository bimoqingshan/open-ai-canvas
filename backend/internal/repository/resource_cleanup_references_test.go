package repository

import (
	"path/filepath"
	"testing"
	"time"

	"yingce/backend/internal/database"
	"yingce/backend/internal/model"
)

func TestCheckUserDocumentDeleteReferencesEdgeCases(t *testing.T) {
	db, err := database.Open(database.Config{Driver: "sqlite", DSN: filepath.Join(t.TempDir(), "cleanup.db")})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	conn, err := db.DB()
	if err != nil {
		t.Fatalf("db conn: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := database.MigrateSchema(db); err != nil {
		t.Fatalf("migrate schema: %v", err)
	}
	now := time.Now().UTC()
	userID := "user-cleanup-ref"
	if err := db.Create(&model.Asset{
		ID: "asset-1", UserID: userID, Kind: "image", Title: "A",
		PayloadJSON: `{"url":"/api/resources/res-10/file","storageKey":"resource:res-ABC"}`,
		CreatedAt:   now, UpdatedAt: now,
	}).Error; err != nil {
		t.Fatalf("create asset: %v", err)
	}
	if err := db.Create(&model.CanvasProject{
		ID: "canvas-1", UserID: userID, Title: "C",
		PayloadJSON: `{"nodes":[{"id":"n1","type":"image","metadata":{"storageKey":"resource:res-10"}}]}`,
		CreatedAt:   now, UpdatedAt: now,
	}).Error; err != nil {
		t.Fatalf("create canvas: %v", err)
	}

	// Prefix ("res-1" vs "res-10") and wrong case ("res-abc" vs "res-ABC") must not match.
	matched, err := checkUserDocumentDeleteReferences(db, userID, []string{"res-1", "res-abc"})
	if err != nil {
		t.Fatalf("checkUserDocumentDeleteReferences non-matching: %v", err)
	}
	if matched {
		t.Fatal("expected prefix and case-mismatched resource IDs not to match")
	}

	// Exact storageKey ("resource:res-ABC") and "/api/resources/res-10/" must match.
	for _, target := range []string{"res-ABC", "res-10"} {
		hit, checkErr := checkUserDocumentDeleteReferences(db, userID, []string{target})
		if checkErr != nil {
			t.Fatalf("checkUserDocumentDeleteReferences(%s): %v", target, checkErr)
		}
		if !hit {
			t.Fatalf("expected %s to match", target)
		}
	}

	// Bare "resource:res-bare" on ecommerce_agent_pages.url and "/workspace/resources/res-ws/" must match.
	run := model.EcommerceAgentRun{ID: "run-1", UserID: userID, CanvasJSON: `{"url":"/workspace/resources/res-ws/file"}`, CreatedAt: now, UpdatedAt: now}
	if err := db.Create(&run).Error; err != nil {
		t.Fatalf("create ecommerce run: %v", err)
	}
	if err := db.Create(&model.EcommerceAgentPage{ID: "page-1", RunID: run.ID, URL: "resource:res-bare", CreatedAt: now, UpdatedAt: now}).Error; err != nil {
		t.Fatalf("create ecommerce page: %v", err)
	}
	for _, target := range []string{"res-ws", "res-bare"} {
		hit, checkErr := checkUserDocumentDeleteReferences(db, userID, []string{target})
		if checkErr != nil {
			t.Fatalf("checkUserDocumentDeleteReferences(%s): %v", target, checkErr)
		}
		if !hit {
			t.Fatalf("expected %s to match", target)
		}
	}

	// Bare resourceId field and query-string /api/resources/<id>?... URLs must match.
	if err := db.Create(&model.Asset{
		ID: "asset-bare-id", UserID: userID, Kind: "image", Title: "B",
		PayloadJSON: `{"resourceId":"res-bare-field","url":"/api/resources/res-query?download=1"}`,
		CreatedAt:   now, UpdatedAt: now,
	}).Error; err != nil {
		t.Fatalf("create bare-id asset: %v", err)
	}
	for _, target := range []string{"res-bare-field", "res-query"} {
		hit, checkErr := checkUserDocumentDeleteReferences(db, userID, []string{target})
		if checkErr != nil {
			t.Fatalf("checkUserDocumentDeleteReferences(%s): %v", target, checkErr)
		}
		if !hit {
			t.Fatalf("expected %s to match", target)
		}
	}
}
