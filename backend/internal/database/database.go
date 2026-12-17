package database

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"yingce/backend/internal/logging"

	"github.com/jackc/pgx/v5/stdlib"
	"gorm.io/driver/postgres"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type Config struct {
	Driver  string
	DSN     string
	DataDir string
}

func Open(config Config) (*gorm.DB, error) {
	driver := strings.ToLower(strings.TrimSpace(config.Driver))
	if driver == "" {
		driver = "sqlite"
	}
	switch driver {
	case "sqlite":
		dsn := strings.TrimSpace(config.DSN)
		if dsn == "" {
			if err := os.MkdirAll(config.DataDir, 0o755); err != nil {
				return nil, err
			}
			dsn = config.DataDir + "/open_ai_canvas.db"
		}
		dsn = ensureSQLitePragmas(dsn)
		return gorm.Open(sqlite.Open(dsn), &gorm.Config{Logger: logging.GormLogger()})
	case "postgres", "postgresql":
		dsn := strings.TrimSpace(config.DSN)
		if dsn == "" {
			return nil, errors.New("PostgreSQL 模式必须配置 DATABASE_URL")
		}
		return gorm.Open(postgres.New(postgres.Config{
			DSN:          dsn,
			OptionOpenDB: []stdlib.OptionOpenDB{stdlib.OptionBeforeConnect(configurePostgresConnection)},
		}), &gorm.Config{Logger: logging.GormLogger()})
	default:
		return nil, fmt.Errorf("不支持的数据库驱动：%s", driver)
	}
}

func ensureSQLitePragmas(dsn string) string {
	lower := strings.ToLower(dsn)
	isMemory := lower == ":memory:" || strings.Contains(lower, "mode=memory")
	var params []string
	if !strings.Contains(lower, "_busy_timeout=") {
		params = append(params, "_busy_timeout=5000")
	}
	if !isMemory && !strings.Contains(lower, "_journal_mode=") {
		params = append(params, "_journal_mode=WAL")
	}
	if !strings.Contains(lower, "_foreign_keys=") {
		params = append(params, "_foreign_keys=on")
	}
	if !isMemory && !strings.Contains(lower, "_synchronous=") {
		params = append(params, "_synchronous=NORMAL")
	}
	if !isMemory && !strings.Contains(lower, "_txlock=") {
		params = append(params, "_txlock=immediate")
	}
	if len(params) == 0 {
		return dsn
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	return dsn + sep + strings.Join(params, "&")
}

func ConfigurePool(db *gorm.DB) error {
	sqlDB, err := db.DB()
	if err != nil {
		return err
	}
	if db.Dialector.Name() == "postgres" {
		maxOpen := parsePoolEnvInt("CANVAS_DB_MAX_OPEN_CONNS", 30, 1, 500)
		maxIdle := parsePoolEnvInt("CANVAS_DB_MAX_IDLE_CONNS", 10, 1, maxOpen)
		sqlDB.SetMaxOpenConns(maxOpen)
		sqlDB.SetMaxIdleConns(maxIdle)
		sqlDB.SetConnMaxLifetime(30 * time.Minute)
		sqlDB.SetConnMaxIdleTime(5 * time.Minute)
		return nil
	}
	// 文件型 WAL SQLite 已通过 _txlock=immediate 保障写事务排队遵守 busy_timeout，放开多连接供并发读；
	// 内存 SQLite 保持单连接，避免跨连接隔离丢失临时内存库表结构。
	var journalMode string
	_ = db.Raw("PRAGMA journal_mode").Scan(&journalMode).Error
	if strings.EqualFold(strings.TrimSpace(journalMode), "wal") {
		sqlDB.SetMaxOpenConns(8)
		sqlDB.SetMaxIdleConns(4)
		return nil
	}
	sqlDB.SetMaxOpenConns(1)
	sqlDB.SetMaxIdleConns(1)
	return nil
}

func parsePoolEnvInt(name string, fallback, minVal, maxVal int) int {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return fallback
	}
	val, err := strconv.Atoi(raw)
	if err != nil {
		return fallback
	}
	if val < minVal {
		return minVal
	}
	if val > maxVal {
		return maxVal
	}
	return val
}
