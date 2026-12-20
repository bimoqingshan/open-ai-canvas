package database

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
	"yingce/backend/internal/model"
)

type linghuaSchemaMigration schemaMigration

func (linghuaSchemaMigration) TableName() string { return "linghua_schema_migrations" }

var linghuaSchemaMigrations = []migration{
	{version: 1, name: "linghua_home_community_navigation", checksum: "sha256:linghua-home-community-navigation-v1-20261125", apply: func(tx *gorm.DB) error {
		if err := tx.AutoMigrate(
			&model.CommunityWork{},
			&model.CommunityCategory{},
			&model.CreatorChallenge{},
			&model.HomeCarouselSetting{},
			&model.NavigationMenuItem{},
			&model.LearningSquareSetting{},
		); err != nil {
			return err
		}
		items := []model.NavigationMenuItem{
			{ID: "learning", Title: "学习广场", Path: "/linghua/learning", GroupTitle: "社区", GroupOrder: 2, SortOrder: 10, Icon: "GraduationCap", Enabled: true, BuiltIn: true},
			{ID: "community-works", Title: "社区作品", Path: "/linghua/community", GroupTitle: "社区", GroupOrder: 2, SortOrder: 20, Icon: "TvMinimalPlay", Enabled: true, BuiltIn: true},
			{ID: "challenges", Title: "活动赛事", Path: "/linghua/challenges", GroupTitle: "社区", GroupOrder: 2, SortOrder: 30, Icon: "Trophy", Enabled: true, BuiltIn: true},
		}
		for index := range items {
			items[index].CreatedAt = time.Now().UTC()
			items[index].UpdatedAt = items[index].CreatedAt
			if err := tx.Where("id = ?", items[index].ID).FirstOrCreate(&items[index]).Error; err != nil {
				return err
			}
		}
		return nil
	}},
	{version: 2, name: "linghua_academy_content", checksum: "sha256:linghua-academy-content-v2-20261125", apply: func(tx *gorm.DB) error {
		return tx.AutoMigrate(&model.AcademySetting{})
	}},
	{version: 3, name: "linghua_contact_navigation", checksum: "sha256:linghua-contact-navigation-v3-20261125", apply: func(tx *gorm.DB) error {
		if err := tx.AutoMigrate(&model.NavigationMenuItem{}); err != nil {
			return err
		}
		item := model.NavigationMenuItem{ID: "contact-us", Title: "联系我们", Path: "/linghua/contact", Icon: "MessageCircle", Enabled: true, BuiltIn: true, ContactCards: []model.NavigationContactCard{}}
		item.CreatedAt = time.Now().UTC()
		item.UpdatedAt = item.CreatedAt
		return tx.Where("id = ?", item.ID).FirstOrCreate(&item).Error
	}},
	{version: 4, name: "linghua_sync_legacy_content", checksum: "sha256:linghua-sync-legacy-content-v4-20261126", apply: migrateLegacyLinghuaContent},
	{version: 5, name: "linghua_challenge_poster_resource", checksum: "sha256:linghua-challenge-poster-resource-v5-20261126", apply: func(tx *gorm.DB) error {
		return tx.AutoMigrate(&model.CreatorChallenge{})
	}},
	{version: 6, name: "linghua_community_activity", checksum: "sha256:linghua-community-activity-v6-20261204", apply: func(tx *gorm.DB) error {
		return tx.AutoMigrate(&model.CommunityWorkLike{}, &model.CommunityProcessView{})
	}},
	{version: 7, name: "linghua_external_access_tokens", checksum: "sha256:linghua-external-access-tokens-v7-20261216", apply: func(tx *gorm.DB) error {
		return tx.AutoMigrate(&model.ExternalAccessToken{})
	}},
	{version: 8, name: "linghua_direct_upload_sessions_and_community_indexes", checksum: "sha256:linghua-direct-upload-sessions-community-indexes-v8-20261217", apply: func(tx *gorm.DB) error {
		if err := tx.AutoMigrate(&model.DirectUploadSession{}); err != nil {
			return err
		}
		if err := tx.Exec("CREATE INDEX IF NOT EXISTS idx_linghua_community_works_public_feed ON linghua_community_works (status, category_id, position, reviewed_at, created_at)").Error; err != nil {
			return err
		}
		if err := tx.Exec("CREATE INDEX IF NOT EXISTS idx_linghua_community_works_user_canvas_status ON linghua_community_works (user_id, canvas_project_id, status)").Error; err != nil {
			return err
		}
		return nil
	}},
	{version: 9, name: "linghua_direct_upload_metadata_and_resource_indexes", checksum: "sha256:linghua-direct-upload-metadata-resource-indexes-v9-20261217", apply: func(tx *gorm.DB) error {
		if err := tx.AutoMigrate(&model.DirectUploadSession{}); err != nil {
			return err
		}
		for _, stmt := range []string{
			"CREATE INDEX IF NOT EXISTS idx_linghua_community_works_video_resource ON linghua_community_works (video_resource_id)",
			"CREATE INDEX IF NOT EXISTS idx_linghua_community_works_cover_resource ON linghua_community_works (cover_resource_id)",
			"CREATE INDEX IF NOT EXISTS idx_linghua_community_works_status_position ON linghua_community_works (status, position, reviewed_at, created_at)",
			"CREATE INDEX IF NOT EXISTS idx_linghua_creator_challenges_poster_resource ON linghua_creator_challenges (poster_resource_id)",
		} {
			if err := tx.Exec(stmt).Error; err != nil {
				return err
			}
		}
		return nil
	}},
	{version: 10, name: "linghua_direct_upload_backoff_and_community_feed_index", checksum: "sha256:linghua-direct-upload-backoff-community-feed-v10-20261217", apply: func(tx *gorm.DB) error {
		if err := tx.AutoMigrate(&model.DirectUploadSession{}); err != nil {
			return err
		}
		for _, stmt := range []string{
			"CREATE INDEX IF NOT EXISTS idx_linghua_direct_upload_cleanup ON linghua_direct_upload_sessions (expires_at, next_attempt_at)",
			"CREATE INDEX IF NOT EXISTS idx_linghua_community_works_feed_all ON linghua_community_works (status, COALESCE(reviewed_at, created_at) DESC, created_at DESC, id DESC)",
			"CREATE INDEX IF NOT EXISTS idx_linghua_community_works_feed_cat ON linghua_community_works (status, category_id, position ASC, COALESCE(reviewed_at, created_at) DESC, created_at DESC, id DESC)",
		} {
			if err := tx.Exec(stmt).Error; err != nil {
				return err
			}
		}
		return nil
	}},
	{version: 11, name: "linghua_community_challenge_and_user_indexes", checksum: "sha256:linghua-community-challenge-user-indexes-v11-20261218", apply: func(tx *gorm.DB) error {
		if !tx.Migrator().HasTable(&model.CommunityWork{}) {
			return nil
		}
		for _, stmt := range []string{
			"CREATE INDEX IF NOT EXISTS idx_linghua_community_works_challenge_feed ON linghua_community_works (status, challenge_id, COALESCE(reviewed_at, created_at) DESC, created_at DESC, id DESC)",
			"CREATE INDEX IF NOT EXISTS idx_linghua_community_works_user_created ON linghua_community_works (user_id, created_at DESC, id DESC)",
		} {
			if err := tx.Exec(stmt).Error; err != nil {
				return err
			}
		}
		return nil
	}},
	{version: 12, name: "linghua_community_team_index", checksum: "sha256:linghua-community-team-index-v12-20261218", apply: func(tx *gorm.DB) error {
		if !tx.Migrator().HasTable(&model.CommunityWork{}) {
			return nil
		}
		return tx.Exec("CREATE INDEX IF NOT EXISTS idx_linghua_community_works_team_created ON linghua_community_works (team_id, created_at DESC, id DESC)").Error
	}},
	{version: 13, name: "linghua_community_works_trgm_indexes", checksum: "sha256:linghua-community-works-trgm-indexes-v13-20261219", apply: func(*gorm.DB) error { return nil }, applyPreTx: migrateLinghuaCommunityTrgmIndexes},
	{version: 14, name: "linghua_drop_superseded_community_feed_indexes", checksum: "sha256:linghua-drop-superseded-community-feed-indexes-v14-20261220", apply: func(*gorm.DB) error { return nil }, applyPreTx: migrateDropLinghuaRedundantIndexesV14},
}

// linghuaSchemaMigrationLockID 与主迁移锁和 backup/postgres.go 的 pg_dump 锁保持一致，
// 确保 Linghua DDL 与 PostgreSQL 在线备份互斥；MigrateSchema 会先提交本事务再开启主迁移事务，不会自死锁。
const linghuaSchemaMigrationLockID = postgresSchemaMigrationLockID

func MigrateLinghuaSchema(db *gorm.DB) error {
	return db.Connection(func(conn *gorm.DB) error {
		conn = conn.Session(&gorm.Session{NewDB: true})
		if conn.Dialector.Name() == "postgres" {
			if err := conn.Exec("SELECT pg_advisory_lock(?)", linghuaSchemaMigrationLockID).Error; err != nil {
				return fmt.Errorf("获取 Linghua 迁移锁：%w", err)
			}
			defer func() {
				_ = conn.Exec("SELECT pg_advisory_unlock(?)", linghuaSchemaMigrationLockID).Error
			}()
		}
		var preTxPending []migration
		if err := conn.Transaction(func(tx *gorm.DB) error {
			if err := tx.AutoMigrate(&linghuaSchemaMigration{}); err != nil {
				return fmt.Errorf("初始化 Linghua 迁移记录：%w", err)
			}
			if err := moveUnreleasedLinghuaMigration(tx); err != nil {
				return err
			}
			for _, item := range linghuaSchemaMigrations {
				var applied linghuaSchemaMigration
				err := tx.First(&applied, "version = ?", item.version).Error
				if err == nil {
					if err := validateMigrationRecord(schemaMigration(applied), item); err != nil {
						return err
					}
					continue
				}
				if !errors.Is(err, gorm.ErrRecordNotFound) {
					return fmt.Errorf("读取 Linghua 迁移 %d：%w", item.version, err)
				}
				if item.applyPreTx != nil || len(preTxPending) > 0 {
					preTxPending = append(preTxPending, item)
					continue
				}
				if err := item.apply(tx); err != nil {
					return fmt.Errorf("执行 Linghua 迁移 %d（%s）：%w", item.version, item.name, err)
				}
				if err := tx.Create(&linghuaSchemaMigration{Version: item.version, Name: item.name, Checksum: item.checksum, AppliedAt: time.Now().UTC()}).Error; err != nil {
					return fmt.Errorf("记录 Linghua 迁移 %d：%w", item.version, err)
				}
			}
			return nil
		}); err != nil {
			return err
		}
		for _, item := range preTxPending {
			if item.applyPreTx != nil {
				if err := item.applyPreTx(conn); err != nil {
					return fmt.Errorf("执行非事务 Linghua 索引迁移 %d（%s）：%w", item.version, item.name, err)
				}
			}
			if err := conn.Transaction(func(tx *gorm.DB) error {
				var applied linghuaSchemaMigration
				err := tx.First(&applied, "version = ?", item.version).Error
				if err == nil {
					return validateMigrationRecord(schemaMigration(applied), item)
				}
				if !errors.Is(err, gorm.ErrRecordNotFound) {
					return fmt.Errorf("读取 Linghua 迁移 %d：%w", item.version, err)
				}
				if err := item.apply(tx); err != nil {
					return fmt.Errorf("执行 Linghua 迁移 %d（%s）：%w", item.version, item.name, err)
				}
				if err := tx.Create(&linghuaSchemaMigration{Version: item.version, Name: item.name, Checksum: item.checksum, AppliedAt: time.Now().UTC()}).Error; err != nil {
					return fmt.Errorf("记录 Linghua 迁移 %d：%w", item.version, err)
				}
				return nil
			}); err != nil {
				return err
			}
		}
		return nil
	})
}

func moveUnreleasedLinghuaMigration(tx *gorm.DB) error {
	if !tx.Migrator().HasTable(&schemaMigration{}) {
		return nil
	}
	legacy := []migration{
		{version: 111, name: "community_home", checksum: "sha256:linghua-community-home-v111-20261125"},
		{version: 112, name: "personalized_navigation_menu", checksum: "sha256:linghua-navigation-menu-v112-20261125"},
	}
	matched := make([]migration, 0, len(legacy))
	for _, expected := range legacy {
		var row schemaMigration
		err := tx.First(&row, "version = ?", expected.version).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		if row.Name == expected.name && row.Checksum == expected.checksum {
			matched = append(matched, expected)
		}
	}
	if len(matched) == 0 {
		return nil
	}
	if len(matched) != len(legacy) {
		return fmt.Errorf("旧 Linghua 迁移账本不完整：仅匹配到 %d/%d 条记录", len(matched), len(legacy))
	}
	for _, pair := range [][2]string{
		{"community_works", "linghua_community_works"},
		{"community_categories", "linghua_community_categories"},
		{"creator_challenges", "linghua_creator_challenges"},
		{"home_carousel_settings", "linghua_home_carousel_settings"},
		{"navigation_menu_items", "linghua_navigation_menu_items"},
	} {
		oldExists := tx.Migrator().HasTable(pair[0])
		newExists := tx.Migrator().HasTable(pair[1])
		if oldExists && newExists {
			return fmt.Errorf("Linghua 表迁移目标已存在：%s", pair[1])
		}
		if oldExists {
			if err := tx.Migrator().RenameTable(pair[0], pair[1]); err != nil {
				return fmt.Errorf("迁移 Linghua 表 %s：%w", pair[0], err)
			}
		}
	}
	if tx.Migrator().HasTable(&model.NavigationMenuItem{}) {
		if err := tx.Where("built_in = ? AND id NOT IN ?", true, []string{"learning", "community-works", "challenges"}).Delete(&model.NavigationMenuItem{}).Error; err != nil {
			return fmt.Errorf("移除旧迁移中预置的上游导航项：%w", err)
		}
		for id, path := range map[string]string{"learning": "/linghua/learning", "community-works": "/linghua/community", "challenges": "/linghua/challenges"} {
			if err := tx.Model(&model.NavigationMenuItem{}).Where("id = ?", id).Update("path", path).Error; err != nil {
				return fmt.Errorf("更新 Linghua 导航路径 %s：%w", id, err)
			}
		}
	}
	for _, expected := range matched {
		if err := tx.Delete(&schemaMigration{}, "version = ?", expected.version).Error; err != nil {
			return fmt.Errorf("移除未发布的 Linghua 主迁移记录 %d：%w", expected.version, err)
		}
	}
	return nil
}

func migrateLegacyLinghuaContent(tx *gorm.DB) error {
	if err := copyLegacyLinghuaRows(tx, "community_categories", "linghua_community_categories", []string{"id", "name", "description", "sort_order", "enabled", "created_at", "updated_at"}); err != nil {
		return err
	}
	if err := copyLegacyLinghuaRows(tx, "creator_challenges", "linghua_creator_challenges", []string{"id", "title", "description", "activity_tag", "tracks_json", "starts_at", "ends_at", "enabled", "created_at", "updated_at"}); err != nil {
		return err
	}
	if err := copyLegacyLinghuaRows(tx, "community_works", "linghua_community_works", []string{"id", "user_id", "team_id", "canvas_project_id", "video_resource_id", "cover_resource_id", "title", "description", "creator_name", "social_url", "challenge_id", "challenge_title", "track_id", "track_title", "category_id", "category_title", "position", "public_canvas", "status", "review_note", "reviewed_by", "reviewed_at", "created_at", "updated_at"}); err != nil {
		return err
	}
	if err := copyLegacyLinghuaRows(tx, "home_carousel_settings", "linghua_home_carousel_settings", []string{"id", "config_json", "updated_by", "updated_at"}); err != nil {
		return err
	}
	if err := copyLegacyLinghuaRows(tx, "learning_square_settings", "linghua_learning_square_settings", []string{"id", "config_json", "updated_by", "updated_at"}); err != nil {
		return err
	}
	if err := copyLegacyLinghuaRows(tx, "navigation_menu_items", "linghua_navigation_menu_items", []string{"id", "title", "path", "group_title", "group_order", "sort_order", "icon", "enabled", "built_in", "contact_cards", "created_at", "updated_at"}); err != nil {
		return err
	}
	return nil
}

func copyLegacyLinghuaRows(tx *gorm.DB, oldTable, newTable string, columns []string) error {
	if !tx.Migrator().HasTable(oldTable) {
		return nil
	}
	if !tx.Migrator().HasTable(newTable) {
		return fmt.Errorf("Linghua 迁移目标表不存在：%s", newTable)
	}
	quotedColumns := make([]string, len(columns))
	for index, column := range columns {
		quotedColumns[index] = tx.Statement.Quote(column)
	}
	columnList := strings.Join(quotedColumns, ", ")
	if err := tx.Exec(fmt.Sprintf("INSERT INTO %s (%s) SELECT %s FROM %s WHERE true ON CONFLICT (%s) DO NOTHING", tx.Statement.Quote(newTable), columnList, columnList, tx.Statement.Quote(oldTable), tx.Statement.Quote("id"))).Error; err != nil {
		return fmt.Errorf("同步旧 Linghua 表 %s：%w", oldTable, err)
	}
	var oldCount, newCount int64
	if err := tx.Table(oldTable).Count(&oldCount).Error; err != nil {
		return fmt.Errorf("统计旧 Linghua 表 %s：%w", oldTable, err)
	}
	if err := tx.Table(newTable).Count(&newCount).Error; err != nil {
		return fmt.Errorf("统计 Linghua 表 %s：%w", newTable, err)
	}
	if newCount < oldCount {
		return fmt.Errorf("Linghua 表 %s 同步不完整：旧表 %d 条，新表 %d 条", oldTable, oldCount, newCount)
	}
	var missingCount int64
	if err := tx.Table(oldTable).Joins("LEFT JOIN " + tx.Statement.Quote(newTable) + " ON " + tx.Statement.Quote(newTable) + ".id = " + tx.Statement.Quote(oldTable) + ".id").Where(tx.Statement.Quote(newTable) + ".id IS NULL").Count(&missingCount).Error; err != nil {
		return fmt.Errorf("核对旧 Linghua 表 %s：%w", oldTable, err)
	}
	if missingCount > 0 {
		return fmt.Errorf("Linghua 表 %s 仍有 %d 条记录未同步", oldTable, missingCount)
	}
	if err := tx.Migrator().DropTable(oldTable); err != nil {
		return fmt.Errorf("移除已同步的旧 Linghua 表 %s：%w", oldTable, err)
	}
	return nil
}

func validateLinghuaMigrationRecordsFromRows(rows []linghuaSchemaMigration) error {
	expectedByVersion := make(map[int64]migration, len(linghuaSchemaMigrations))
	for _, item := range linghuaSchemaMigrations {
		expectedByVersion[item.version] = item
	}
	byVersion := make(map[int64]linghuaSchemaMigration, len(rows))
	var maxVersion int64
	for _, row := range rows {
		expected, ok := expectedByVersion[row.Version]
		if !ok {
			return fmt.Errorf("数据库存在未知的 Linghua 迁移记录 %d（%s）", row.Version, row.Name)
		}
		if err := validateMigrationRecord(schemaMigration(row), expected); err != nil {
			return err
		}
		byVersion[row.Version] = row
		if row.Version > maxVersion {
			maxVersion = row.Version
		}
	}
	for _, item := range linghuaSchemaMigrations {
		if item.version > maxVersion {
			continue
		}
		if _, ok := byVersion[item.version]; !ok {
			return fmt.Errorf("Linghua 数据库缺少迁移记录 %d（%s）", item.version, item.name)
		}
	}
	return nil
}
