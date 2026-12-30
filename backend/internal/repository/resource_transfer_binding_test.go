package repository

import (
	"errors"
	"fmt"
	"testing"

	"yingce/backend/internal/model"
)

func TestBindUntrackedResourceStoragesSQLite(t *testing.T) {
	testResourceStorageBinding(t, objectTestRepository(t))
}

func TestBindUntrackedResourceStoragesPostgres(t *testing.T) {
	db := ecommerceBatchTestPostgres(t)
	if err := db.AutoMigrate(&model.Resource{}); err != nil {
		t.Fatal(err)
	}
	testResourceStorageBinding(t, New(db))
}

func testResourceStorageBinding(t *testing.T, repo *Repository) {
	t.Helper()
	rows := make([]model.Resource, 203)
	for i := range rows {
		id := fmt.Sprintf("r-%d", i+1)
		rows[i] = model.Resource{ID: id, UserID: "u", Provider: "aliyun", Bucket: "b", ObjectKey: id, Status: model.ResourceStatusReady}
	}
	if err := repo.db.CreateInBatches(rows, 50).Error; err != nil {
		t.Fatal(err)
	}
	// 第二批中间一行被其他请求先绑定到相同位置，事后查 storage_setting_id 无法判断该行是否更新。
	changed := rows[201]
	if err := repo.db.Model(&changed).Update("storage_setting_id", "loc").Error; err != nil {
		t.Fatal(err)
	}
	err := repo.BindUntrackedResourceStorages(rows, "loc")
	var failure *ResourceTransferError
	if !errors.As(err, &failure) || failure.ResourceID != changed.ID || !errors.Is(err, ErrResourceObjectUnavailable) {
		t.Fatalf("binding failure = %+v, want %q", failure, changed.ID)
	}
	var bound int64
	if err := repo.db.Model(&model.Resource{}).Where("storage_setting_id = ?", "loc").Count(&bound).Error; err != nil || bound != 1 {
		t.Fatalf("batch rollback: bound = %d, err = %v", bound, err)
	}
	if err := repo.db.Model(&changed).Update("storage_setting_id", "").Error; err != nil {
		t.Fatal(err)
	}
	if err := repo.BindUntrackedResourceStorages(rows, "loc"); err != nil {
		t.Fatal(err)
	}
	if err := repo.db.Model(&model.Resource{}).Where("storage_setting_id = ?", "loc").Count(&bound).Error; err != nil || bound != int64(len(rows)) {
		t.Fatalf("batch commit: bound = %d, err = %v", bound, err)
	}
}
