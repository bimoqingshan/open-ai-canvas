package main

import (
	"fmt"
	"strings"
	"testing"

	"gorm.io/gorm"
)

type migrationBatchRow struct {
	Owner   string `gorm:"primaryKey"`
	Ordinal int    `gorm:"primaryKey;autoIncrement:false"`
	Note    string
}

func TestMigrationBatchesAcrossCollations(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			source, target := migrationTestDatabases(t, driver)
			// 源库按 a、Z 排序，目标 SQLite 默认按 Z、a 排序。
			if err := source.Exec(`CREATE TABLE migration_batch_rows (
				owner TEXT COLLATE NOCASE, ordinal INTEGER, note TEXT,
				PRIMARY KEY (owner, ordinal)
			)`).Error; err != nil {
				t.Fatal(err)
			}
			if err := target.Migrator().CreateTable(&migrationBatchRow{}); err != nil {
				t.Fatal(err)
			}
			var rows []migrationBatchRow
			for i := 0; i < migrationBatchSize; i++ {
				rows = append(rows,
					migrationBatchRow{Owner: "Z", Ordinal: i, Note: "后"},
					migrationBatchRow{Owner: "a", Ordinal: i + 1 - migrationBatchSize, Note: "前"},
				)
			}
			// 第一页游标是 (a, 0)，第二页仍有相同第一列的主键。
			rows = append(rows, migrationBatchRow{Owner: "a", Ordinal: 1, Note: "跨页"})
			if err := source.CreateInBatches(&rows, insertBatchSize).Error; err != nil {
				t.Fatal(err)
			}
			for _, db := range []*gorm.DB{source, target} {
				if err := db.Callback().Query().After("gorm:query").Register("test:bounded_query", func(tx *gorm.DB) {
					if tx.RowsAffected > migrationBatchSize || strings.Contains(strings.ToUpper(tx.Statement.SQL.String()), " OFFSET ") {
						t.Fatalf("unbounded or offset query (%d rows): %s", tx.RowsAffected, tx.Statement.SQL.String())
					}
				}); err != nil {
					t.Fatal(err)
				}
			}
			if err := target.Callback().Create().After("gorm:create").Register("test:bounded_insert", func(tx *gorm.DB) {
				if tx.RowsAffected > insertBatchSize {
					t.Fatalf("target insert size: %d", tx.RowsAffected)
				}
			}); err != nil {
				t.Fatal(err)
			}
			migration := migrateTable[migrationBatchRow]("migration_batch_rows")
			for _, copyRows := range []bool{true, false} {
				if n, err := migration.run(source, target, copyRows); err != nil || n != len(rows) {
					t.Fatalf("copy=%v: rows=%d, %v", copyRows, n, err)
				}
			}

			last := migrationBatchRow{Owner: "Z", Ordinal: migrationBatchSize - 1}
			if err := target.Model(&last).Update("note", "已改动").Error; err != nil {
				t.Fatal(err)
			}
			if _, err := migration.run(source, target, false); err == nil || !strings.Contains(err.Error(), "逐字段核对不一致") {
				t.Fatalf("expected field mismatch for an existing last-page key, got %v", err)
			}
			if err := target.Model(&last).Update("note", "后").Error; err != nil {
				t.Fatal(err)
			}

			extra := migrationBatchRow{Owner: "A0", Ordinal: 2}
			if err := target.Create(&extra).Error; err != nil {
				t.Fatal(err)
			}
			if _, err := migration.run(source, target, false); err == nil {
				t.Fatal("extra target row passed verification")
			}
			if err := target.Where("owner = ? AND ordinal = ?", "Z", migrationBatchSize-1).Delete(&migrationBatchRow{}).Error; err != nil {
				t.Fatal(err)
			}
			if _, err := migration.run(source, target, false); err == nil {
				t.Fatal("same total but different last-page key passed verification")
			}
		})
	}
}

type migrationSizedRow struct {
	ID    string `gorm:"primaryKey"`
	Label string `gorm:"size:4"`
}

func TestMigrationLateBatchRollback(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			source, target := migrationTestDatabases(t, driver)
			for _, db := range []*gorm.DB{source, target} {
				if err := db.Migrator().CreateTable(&migrationSizedRow{}); err != nil {
					t.Fatal(err)
				}
			}
			migration := migrateTable[migrationSizedRow]("migration_sized_rows")
			rows := make([]migrationSizedRow, migrationBatchSize+1)
			for i := range rows {
				rows[i] = migrationSizedRow{ID: fmt.Sprintf("%06d", i), Label: "长度合规"}
			}
			last := &rows[migrationBatchSize]
			last.Label = "超过四个字"
			if err := source.CreateInBatches(&rows, insertBatchSize).Error; err != nil {
				t.Fatal(err)
			}
			err := target.Transaction(func(tx *gorm.DB) error {
				_, err := migration.run(source, tx, true)
				return err
			})
			want := fmt.Sprintf("第 %d 行（主键 id=%s）列 label 长度 5，超过 size:4", len(rows), last.ID)
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("expected %q, got %v", want, err)
			}
			var count int64
			if err := target.Model(&migrationSizedRow{}).Count(&count).Error; err != nil || count != 0 {
				t.Fatalf("failed migration left %d rows, %v", count, err)
			}
			if err := source.Delete(last).Error; err != nil {
				t.Fatal(err)
			}
			if n, err := migration.run(source, target, true); err != nil || n != migrationBatchSize {
				t.Fatalf("exactly one full page: rows=%d, %v", n, err)
			}
		})
	}
}
