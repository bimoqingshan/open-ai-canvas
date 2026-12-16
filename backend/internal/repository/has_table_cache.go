package repository

import (
	"reflect"
	"sync"

	"gorm.io/gorm"
)

type tableCacheKey struct {
	sqlDB     any
	typ       reflect.Type
	tableName string
}

var hasTablePositiveCache sync.Map

// hasTableCached 缓存已存在表的 Migrator().HasTable 探测结果，避免热路径反复查询系统元数据表。
// 仅缓存 true 结果，确保测试或运行时延迟建表后下一次调用仍能感知。
func hasTableCached(db *gorm.DB, entity any) bool {
	if db == nil || entity == nil {
		return false
	}
	var key tableCacheKey
	cacheable := false
	if sqlDB, err := db.DB(); err == nil && sqlDB != nil {
		tableName, _ := entity.(string)
		key = tableCacheKey{sqlDB: sqlDB, typ: reflect.TypeOf(entity), tableName: tableName}
		cacheable = true
		if _, ok := hasTablePositiveCache.Load(key); ok {
			return true
		}
	}
	exists := db.Migrator().HasTable(entity)
	if exists && cacheable {
		hasTablePositiveCache.Store(key, struct{}{})
	}
	return exists
}
