package repository

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"yingce/backend/internal/model"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestNormalizeEcommerceKnowledgeSearchTermsCapsAndDeduplicates(t *testing.T) {
	words := make([]string, 0, 40)
	for i := 0; i < 30; i++ {
		words = append(words, fmt.Sprintf("word%02d", i))
	}
	words = append(words, "word00", "%word01_", "a", "%%", strings.Repeat("x", 85), "蓝色耳机")
	got := normalizeEcommerceKnowledgeSearchTerms(strings.Join(words, " "))
	if len(got) != maxEcommerceKnowledgeSearchTerms {
		t.Fatalf("len(terms) = %d, want %d (%v)", len(got), maxEcommerceKnowledgeSearchTerms, got)
	}
	if got[0] != "headphone" {
		t.Fatalf("expected Chinese->English mapped keyword first, got %v", got)
	}
	seen := make(map[string]bool, len(got))
	for _, term := range got {
		if strings.ContainsAny(term, "%_") {
			t.Fatalf("LIKE metacharacter was not stripped: %q", term)
		}
		if len([]rune(term)) < 2 || len([]rune(term)) > 80 {
			t.Fatalf("term length out of bounds: %q", term)
		}
		if seen[term] {
			t.Fatalf("duplicate normalized term: %q", term)
		}
		seen[term] = true
	}
}

func TestSearchEcommerceKnowledgeEntriesCapsTermQueriesOnLargeQuery(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "ecom_knowledge.db")), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatal(err)
	}
	closeTestDatabase(t, db)
	if err := db.AutoMigrate(&model.EcommerceKnowledgeEntry{}); err != nil {
		t.Fatal(err)
	}
	repo := New(db)
	entries := []model.EcommerceKnowledgeEntry{
		{ID: "gen-1", SourceID: "s", KnowledgeType: "general", Title: "General Rule", Category: "general", ContentJSON: `{}`, ReviewStatus: "approved", DedupHash: "h-gen-1"},
		{ID: "tech-hp", SourceID: "s", KnowledgeType: "product_knowledge", Title: "Wireless Headphone Guide", Category: "tech", ContentJSON: `{}`, ReviewStatus: "approved", DedupHash: "h-tech-hp"},
		{ID: "tech-kw", SourceID: "s", KnowledgeType: "product_knowledge", Title: "Acoustic word03 Spec", Category: "tech", ContentJSON: `{}`, ReviewStatus: "approved", DedupHash: "h-tech-kw"},
	}
	if _, err := repo.InsertEcommerceKnowledgeEntries(entries); err != nil {
		t.Fatal(err)
	}

	var selectCount int
	if err := db.Callback().Query().After("gorm:query").Register("test:count_ecom_search_queries", func(tx *gorm.DB) {
		if tx.Statement != nil && strings.Contains(tx.Statement.SQL.String(), "ecommerce_knowledge_entries") {
			selectCount++
		}
	}); err != nil {
		t.Fatal(err)
	}

	// 60 distinct words + duplicates + LIKE metacharacters + Chinese keyword "耳机".
	parts := make([]string, 0, 70)
	for i := 0; i < 60; i++ {
		parts = append(parts, fmt.Sprintf("word%02d", i))
	}
	parts = append(parts, "word00", "%word03%", "无线降噪耳机")
	found, err := repo.SearchEcommerceKnowledgeEntries("tech", strings.Join(parts, " "))
	if err != nil {
		t.Fatal(err)
	}
	// 1 general query + at most 12 term queries + 1 category fallback query = 14 max.
	if selectCount > maxEcommerceKnowledgeSearchTerms+2 {
		t.Fatalf("executed %d queries, want <= %d", selectCount, maxEcommerceKnowledgeSearchTerms+2)
	}
	foundIDs := make(map[string]bool, len(found))
	for _, entry := range found {
		foundIDs[entry.ID] = true
	}
	for _, wantID := range []string{"gen-1", "tech-hp", "tech-kw"} {
		if !foundIDs[wantID] {
			t.Fatalf("expected entry %q in search results, got %v", wantID, foundIDs)
		}
	}
}
