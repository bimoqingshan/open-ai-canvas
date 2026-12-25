package app

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
	"yingce/backend/internal/database"
	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"
)

func newCommunityRegressionService(t *testing.T) (*Service, *gorm.DB) {
	t.Helper()
	db := newSQLiteTestDB(t)
	if err := database.MigrateSchema(db); err != nil {
		t.Fatal(err)
	}
	svc := New(repository.New(db), t.TempDir())
	t.Cleanup(func() { _ = svc.Close() })
	return svc, db
}

func TestCreatorChallengeListHidesDisabledAndKeepsEnabledEnded(t *testing.T) {
	svc, db := newCommunityRegressionService(t)
	now := time.Now().UTC()
	pastStart := now.Add(-48 * time.Hour)
	pastEnd := now.Add(-24 * time.Hour)
	futureEnd := now.Add(48 * time.Hour)

	admin := &model.User{ID: "admin-ch", Username: "admin_ch", Role: model.UserRoleAdmin, Status: model.UserStatusActive}
	if err := db.Create(admin).Error; err != nil {
		t.Fatal(err)
	}
	challenges := []model.CreatorChallenge{
		{ID: "ch-active", Title: "进行中活动", ActivityTag: "active", TracksJSON: `[{"id":"t1","name":"主赛道"}]`, StartsAt: &pastStart, EndsAt: &futureEnd, Enabled: true, CreatedAt: now},
		{ID: "ch-ended", Title: "已结束活动", ActivityTag: "ended", TracksJSON: `[{"id":"t2","name":"主赛道"}]`, StartsAt: &pastStart, EndsAt: &pastEnd, Enabled: true, CreatedAt: now.Add(-time.Hour)},
		{ID: "ch-draft", Title: "草稿未开启活动", ActivityTag: "draft", TracksJSON: `[{"id":"t3","name":"主赛道"}]`, StartsAt: &pastStart, EndsAt: &futureEnd, Enabled: false, CreatedAt: now.Add(-2 * time.Hour)},
	}
	for i := range challenges {
		if err := db.Create(&challenges[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	// GORM skips zero-value booleans on Create if default is true, so explicitly persist Enabled=false.
	if err := db.Model(&model.CreatorChallenge{}).Where("id = ?", "ch-draft").Update("enabled", false).Error; err != nil {
		t.Fatal(err)
	}

	publicList, err := svc.CreatorChallengeList()
	if err != nil {
		t.Fatalf("CreatorChallengeList() error = %v", err)
	}
	seenPublic := map[string]string{}
	for _, item := range publicList {
		seenPublic[item.ID] = item.Status
	}
	if len(publicList) != 2 || seenPublic["ch-active"] != "active" || seenPublic["ch-ended"] != "ended" {
		t.Fatalf("public challenges = %+v, want active + ended only", seenPublic)
	}
	if _, leaked := seenPublic["ch-draft"]; leaked {
		t.Fatal("disabled/draft challenge leaked in public CreatorChallengeList()")
	}

	adminList, err := svc.AdminCreatorChallengeList(admin)
	if err != nil {
		t.Fatalf("AdminCreatorChallengeList() error = %v", err)
	}
	if len(adminList) != 3 {
		t.Fatalf("AdminCreatorChallengeList() len = %d, want 3", len(adminList))
	}
}

func TestAssignAndMoveCommunityWorkReturnNotFound(t *testing.T) {
	svc, db := newCommunityRegressionService(t)
	admin := &model.User{ID: "admin-nf", Username: "admin_nf", Role: model.UserRoleAdmin, Status: model.UserStatusActive}
	cat := &model.CommunityCategory{ID: "cat-1", Name: "短剧", Enabled: true}
	if err := db.Create(admin).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(cat).Error; err != nil {
		t.Fatal(err)
	}

	err := svc.AssignCommunityWorksCategory(admin, CommunityWorkCategoryRequest{
		WorkIDs:    []string{"missing-work-id"},
		CategoryID: cat.ID,
	})
	var appErr *AppError
	if !errors.As(err, &appErr) || appErr.Status != http.StatusNotFound {
		t.Fatalf("AssignCommunityWorksCategory() err = %#v, want 404 AppError", err)
	}

	moved, err := svc.MoveCommunityWork(admin, CommunityWorkReorderRequest{
		WorkID:     "missing-work-id",
		CategoryID: cat.ID,
		Direction:  -1,
	})
	appErr = nil
	if moved || !errors.As(err, &appErr) || appErr.Status != http.StatusNotFound {
		t.Fatalf("MoveCommunityWork() moved=%v err=%#v, want false and 404 AppError", moved, err)
	}
}

func TestSubmitCommunityWorkRollsBackNewlyCreatedCanvasShareOnFailure(t *testing.T) {
	svc, db := newCommunityRegressionService(t)
	StubStoredResourceMediaDurationForTest(t, 45_000)

	actor := &model.User{ID: "creator-rb", Username: "creator_rb", Role: model.UserRoleUser, Status: model.UserStatusActive}
	video := &model.Resource{ID: "vid-rb", UserID: actor.ID, Kind: "video", Status: model.ResourceStatusReady, DurationMs: 45_000}
	cover := &model.Resource{ID: "cov-rb", UserID: actor.ID, Kind: "image", Status: model.ResourceStatusReady}
	projectNew := &model.CanvasProject{ID: "canvas-rb-new", UserID: actor.ID, Title: "新建分享失败回滚"}
	projectPreActive := &model.CanvasProject{ID: "canvas-rb-active", UserID: actor.ID, Title: "已有分享保留"}
	projectPreDisabled := &model.CanvasProject{ID: "canvas-rb-disabled", UserID: actor.ID, Title: "已有禁用分享恢复"}
	for _, rec := range []any{actor, video, cover, projectNew, projectPreActive, projectPreDisabled} {
		if err := db.Create(rec).Error; err != nil {
			t.Fatal(err)
		}
	}

	// Pre-create an active share on projectPreActive.
	if _, err := svc.CreateCanvasShare(actor.ID, projectPreActive.ID, CanvasShareRequest{ExpiresDays: 0}); err != nil {
		t.Fatal(err)
	}
	// Pre-create a disabled share on projectPreDisabled.
	if _, err := svc.CreateCanvasShare(actor.ID, projectPreDisabled.ID, CanvasShareRequest{ExpiresDays: 0}); err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.CanvasShare{}).Where("user_id = ? AND project_id = ?", actor.ID, projectPreDisabled.ID).Update("enabled", false).Error; err != nil {
		t.Fatal(err)
	}

	// Install a trigger that forces CreateCommunityWork insert to fail after CreateCanvasShare succeeds.
	tableName := (model.CommunityWork{}).TableName()
	if err := db.Exec(`CREATE TRIGGER fail_community_work_insert BEFORE INSERT ON ` + tableName + ` BEGIN SELECT RAISE(ABORT, 'simulated insert failure'); END;`).Error; err != nil {
		t.Fatal(err)
	}

	baseReq := CommunityWorkSubmission{
		VideoResourceID: video.ID,
		CoverResourceID: cover.ID,
		Title:           "投稿失败测试",
		Description:     "验证失败时画布分享回滚策略",
		PublicCanvas:    true,
		TermsAccepted:   true,
	}

	// Case 1: No prior share -> newly created share must be cleaned up.
	req1 := baseReq
	req1.CanvasProjectID = projectNew.ID
	if _, err := svc.SubmitCommunityWorkContext(context.Background(), actor, req1); err == nil {
		t.Fatal("expected SubmitCommunityWorkContext to fail under simulated insert error")
	}
	if _, err := svc.repo.CanvasShareForProject(actor.ID, projectNew.ID); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("expected newly created canvas share to be deleted, got err=%v", err)
	}

	// Case 2: Prior active share -> must remain enabled and untouched.
	req2 := baseReq
	req2.CanvasProjectID = projectPreActive.ID
	if _, err := svc.SubmitCommunityWorkContext(context.Background(), actor, req2); err == nil {
		t.Fatal("expected SubmitCommunityWorkContext to fail under simulated insert error")
	}
	shareActive, err := svc.repo.CanvasShareForProject(actor.ID, projectPreActive.ID)
	if err != nil || !shareActive.Enabled {
		t.Fatalf("expected pre-existing active canvas share to stay enabled, share=%+v err=%v", shareActive, err)
	}

	// Case 3: Prior disabled share -> must be restored to disabled.
	req3 := baseReq
	req3.CanvasProjectID = projectPreDisabled.ID
	if _, err := svc.SubmitCommunityWorkContext(context.Background(), actor, req3); err == nil {
		t.Fatal("expected SubmitCommunityWorkContext to fail under simulated insert error")
	}
	shareDisabled, err := svc.repo.CanvasShareForProject(actor.ID, projectPreDisabled.ID)
	if err != nil || shareDisabled.Enabled {
		t.Fatalf("expected pre-existing disabled canvas share to be restored to disabled, share=%+v err=%v", shareDisabled, err)
	}
}

func TestValidateCommunitySocialURL(t *testing.T) {
	validCases := []struct {
		name string
		raw  string
		want string
	}{
		{"empty", "   ", ""},
		{"plain_https", "https://www.bilibili.com/video/BV1xx411c7mD", "https://www.bilibili.com/video/BV1xx411c7mD"},
		{"douyin_share_text", "7.48 复制打开抖音，看看【测试作品】 https://v.douyin.com/iRNBho6u/ 作品详情", "https://v.douyin.com/iRNBho6u/"},
		{"xhs_share_text_punct", "快来看看小红书作品（https://xhslink.com/a/abc123）。", "https://xhslink.com/a/abc123"},
		{"schemeless_domain", "www.bilibili.com/video/BV123", "https://www.bilibili.com/video/BV123"},
	}
	for _, tc := range validCases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := validateCommunitySocialURL(tc.raw)
			if err != nil {
				t.Fatalf("validateCommunitySocialURL(%q) unexpected error: %v", tc.raw, err)
			}
			if got != tc.want {
				t.Fatalf("validateCommunitySocialURL(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}

	invalidCases := []struct {
		name string
		raw  string
	}{
		{"javascript_scheme", "javascript:alert(1)"},
		{"ftp_scheme", "ftp://example.com/file"},
		{"userinfo_present", "https://user:pass@example.com/video"},
		{"bare_text", "抖音号12345"},
		{"no_dot_host", "https://localhost/video"},
		{"too_long", "https://example.com/" + strings.Repeat("a", 2048)},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := validateCommunitySocialURL(tc.raw); err == nil {
				t.Fatalf("validateCommunitySocialURL(%q) = %q, expected error", tc.raw, got)
			}
		})
	}
}
