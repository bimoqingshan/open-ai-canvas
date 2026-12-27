package repository

import (
	"testing"

	"yingce/backend/internal/database"
	"yingce/backend/internal/model"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestWhereColumnsLikePatternsDialect(t *testing.T) {
	pgSQL, pgArgs := whereColumnsLikePatternsForDialect("postgres", []string{"metadata_json", "definition_json"}, []string{"res_1", "a%b\\c"})
	wantPG := "(metadata_json LIKE ANY(ARRAY[?,?]) OR definition_json LIKE ANY(ARRAY[?,?]))"
	if pgSQL != wantPG {
		t.Fatalf("postgres sql = %q, want %q", pgSQL, wantPG)
	}
	if len(pgArgs) != 4 || pgArgs[0] != "%res\\_1%" || pgArgs[1] != "%a\\%b\\\\c%" || pgArgs[2] != "%res\\_1%" || pgArgs[3] != "%a\\%b\\\\c%" {
		t.Fatalf("postgres args = %#v", pgArgs)
	}

	sqSQL, sqArgs := whereColumnsLikePatternsForDialect("sqlite", []string{"metadata_json"}, []string{"res_1", "res-2"})
	wantSQ := `(metadata_json LIKE ? ESCAPE '\' OR metadata_json LIKE ? ESCAPE '\')`
	if sqSQL != wantSQ {
		t.Fatalf("sqlite sql = %q, want %q", sqSQL, wantSQ)
	}
	if len(sqArgs) != 2 || sqArgs[0] != "%res\\_1%" || sqArgs[1] != "%res-2%" {
		t.Fatalf("sqlite args = %#v", sqArgs)
	}
}

func TestOtherAssetResourceReferencesAndSnapshotSplitPredicates(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := database.MigrateSchema(db); err != nil {
		t.Fatal(err)
	}
	repo := New(db)
	userID := "ref-user-1"

	// Asset 1 matches via direct asset_representations.resource_id
	// Asset 2 matches via asset_representations.metadata_json only
	// Asset 3 matches via BOTH (must be deduplicated)
	for _, rec := range []any{
		&model.Asset{ID: "asset-ex", UserID: userID, Title: "excluded", PayloadJSON: "{}"},
		&model.Asset{ID: "asset-direct", UserID: userID, Title: "direct", PayloadJSON: "{}"},
		&model.Asset{ID: "asset-meta", UserID: userID, Title: "meta", PayloadJSON: "{}"},
		&model.Asset{ID: "asset-both", UserID: userID, Title: "both", PayloadJSON: "{}"},
		&model.AssetVersion{ID: "ver-direct", AssetID: "asset-direct", Version: 1, DefinitionJSON: "{}"},
		&model.AssetVersion{ID: "ver-meta", AssetID: "asset-meta", Version: 1, DefinitionJSON: "{}"},
		&model.AssetVersion{ID: "ver-both", AssetID: "asset-both", Version: 1, DefinitionJSON: "{}"},
		&model.AssetRepresentation{ID: "rep-direct", TaskID: "task-direct", AssetVersionID: "ver-direct", Role: "primary", ResourceID: "res-target", MetadataJSON: "{}"},
		&model.AssetRepresentation{ID: "rep-meta", TaskID: "task-meta", AssetVersionID: "ver-meta", Role: "primary", ResourceID: "other-res", MetadataJSON: `{"ref":"res-target"}`},
		&model.AssetRepresentation{ID: "rep-both", TaskID: "task-both", AssetVersionID: "ver-both", Role: "primary", ResourceID: "res-target", MetadataJSON: `{"ref":"res-target"}`},
	} {
		if err := db.Create(rec).Error; err != nil {
			t.Fatal(err)
		}
	}

	checkReps := func(name string, snap ResourceReferenceSnapshot) {
		t.Helper()
		seen := map[string]int{}
		for _, ref := range snap.Direct {
			if ref.Kind == "素材" {
				seen[ref.ID]++
			}
		}
		for _, id := range []string{"rep-direct", "rep-meta", "rep-both"} {
			if seen[id] != 1 {
				t.Fatalf("%s: rep %s count = %d, want 1 (all direct=%+v)", name, id, seen[id], snap.Direct)
			}
		}
	}

	otherSnap, err := repo.OtherAssetResourceReferences(userID, []string{"asset-ex"}, "res-target")
	if err != nil {
		t.Fatalf("OtherAssetResourceReferences error: %v", err)
	}
	checkReps("OtherAssetResourceReferences", otherSnap)

	fullSnap, err := repo.ResourceReferenceSnapshotExcludingAssets(userID, []string{"asset-ex"}, []string{"res-target"})
	if err != nil {
		t.Fatalf("ResourceReferenceSnapshotExcludingAssets error: %v", err)
	}
	checkReps("ResourceReferenceSnapshotExcludingAssets", fullSnap)
}

func TestForEachPatternChunkSizeBounds(t *testing.T) {
	patterns := []string{"p01", "p02", "p03", "p04", "p05", "p06", "p07", "p08", "p09", "p10", "p11", "p12"}

	var gotSizes []int
	var flattened []string
	if err := forEachPatternChunk(patterns, func(chunk []string) error {
		gotSizes = append(gotSizes, len(chunk))
		flattened = append(flattened, chunk...)
		return nil
	}); err != nil {
		t.Fatalf("forEachPatternChunk error: %v", err)
	}
	if len(gotSizes) != 3 || gotSizes[0] != 5 || gotSizes[1] != 5 || gotSizes[2] != 2 {
		t.Fatalf("forEachPatternChunk sizes = %v, want [5 5 2]", gotSizes)
	}
	if len(flattened) != len(patterns) {
		t.Fatalf("flattened len = %d, want %d", len(flattened), len(patterns))
	}
	for i := range patterns {
		if flattened[i] != patterns[i] {
			t.Fatalf("flattened[%d] = %q, want %q", i, flattened[i], patterns[i])
		}
	}

	var smallSizes []int
	var smallFlat []string
	smallInput := patterns[:5]
	if err := forEachPatternChunkSize(smallInput, 2, func(chunk []string) error {
		smallSizes = append(smallSizes, len(chunk))
		smallFlat = append(smallFlat, chunk...)
		return nil
	}); err != nil {
		t.Fatalf("forEachPatternChunkSize error: %v", err)
	}
	if len(smallSizes) != 3 || smallSizes[0] != 2 || smallSizes[1] != 2 || smallSizes[2] != 1 {
		t.Fatalf("forEachPatternChunkSize sizes = %v, want [2 2 1]", smallSizes)
	}
	for i := range smallInput {
		if smallFlat[i] != smallInput[i] {
			t.Fatalf("smallFlat[%d] = %q, want %q", i, smallFlat[i], smallInput[i])
		}
	}

	emptyCalls := 0
	if err := forEachPatternChunk(nil, func(chunk []string) error {
		emptyCalls++
		if chunk != nil {
			t.Fatalf("empty chunk = %#v, want nil", chunk)
		}
		return nil
	}); err != nil {
		t.Fatalf("forEachPatternChunk(nil) error: %v", err)
	}
	if emptyCalls != 1 {
		t.Fatalf("emptyCalls = %d, want 1", emptyCalls)
	}
}
