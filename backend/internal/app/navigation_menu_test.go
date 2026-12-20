package app

import (
	"encoding/json"
	"fmt"
	"testing"

	"yingce/backend/internal/database"
	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"
)

func TestSaveAdminNavigationMenuUpdatesBuiltInItems(t *testing.T) {
	db := newSQLiteTestDB(t)
	if err := database.MigrateLinghuaSchema(db); err != nil {
		t.Fatal(err)
	}
	svc := &Service{repo: repository.New(db)}
	admin := &model.User{Role: model.UserRoleAdmin}
	items, err := svc.AdminNavigationMenu(admin)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 4 {
		t.Fatalf("expected four built-in menus, got %d", len(items))
	}
	payload, err := json.Marshal(items)
	if err != nil {
		t.Fatal(err)
	}
	var inputs []NavigationMenuItemInput
	if err := json.Unmarshal(payload, &inputs); err != nil {
		t.Fatal(err)
	}
	for index := range inputs {
		if inputs[index].ID == "learning" {
			inputs[index].Enabled = false
			inputs[index].SortOrder = 15
		}
	}
	if _, err := svc.SaveAdminNavigationMenu(admin, inputs); err != nil {
		t.Fatalf("saving seeded menus: %v", err)
	}
	var learning model.NavigationMenuItem
	if err := db.First(&learning, "id = ?", "learning").Error; err != nil {
		t.Fatal(err)
	}
	if !learning.BuiltIn || learning.Enabled || learning.SortOrder != 15 {
		t.Fatalf("unexpected saved learning menu: %+v", learning)
	}
	for _, input := range inputs {
		if input.ID == "contact-us" {
			input.ContactCards = []model.NavigationContactCard{{Title: "客服", ImageURL: "/uploads/contact.png"}}
			contact, err := svc.SaveAdminNavigationMenuItem(admin, input)
			if err != nil || !contact.BuiltIn || len(contact.ContactCards) != 1 {
				t.Fatalf("saving contact cards: item=%+v, err=%v", contact, err)
			}
		}
	}

	reserved := NavigationMenuItemInput{ID: "home", Title: "自定义首页", Path: "/linghua/custom-home", GroupTitle: "社区", Icon: "Sparkles"}
	if _, err := svc.SaveAdminNavigationMenuItem(admin, reserved); err == nil {
		t.Fatal("reserved system ID was accepted for a new custom menu")
	}
}

func TestNormalizeNavigationMenuItemOnlyAllowsLinghuaPaths(t *testing.T) {
	base := NavigationMenuItemInput{ID: "custom-page", Title: "新增页面", Path: "/linghua/custom-page", GroupTitle: "社区", Icon: "Sparkles"}
	if _, err := normalizeNavigationMenuItem(base); err != nil {
		t.Fatalf("Linghua route rejected: %v", err)
	}

	for _, path := range []string{"/projects", "/", "//outside.example", "/linghua/page?tab=all", "/linghua\\page"} {
		input := base
		input.Path = path
		if _, err := normalizeNavigationMenuItem(input); err == nil {
			t.Errorf("path %q should be rejected", path)
		}
	}
}

func TestNormalizeContactNavigationMenuAllowsBottomPlacementAndValidCards(t *testing.T) {
	input := NavigationMenuItemInput{
		ID: "contact-us", Title: "联系我们", Path: "/linghua/contact", Icon: "MessageCircle",
		ContactCards: []model.NavigationContactCard{{Title: "飞书群", Description: "获取最新动态", ImageURL: "/uploads/contact.png"}},
	}
	if _, err := normalizeNavigationMenuItem(input); err != nil {
		t.Fatalf("valid contact menu rejected: %v", err)
	}
	for _, unsafeImage := range []string{
		"javascript:alert(1)",
		"//evil.example/qr.png",
		"/\\evil.example/qr.png",
		"/uploads/qr\\evil.png",
		"/uploads/qr\r\n.png",
		"/uploads/qr\t.png",
	} {
		input.ContactCards[0].ImageURL = unsafeImage
		if _, err := normalizeNavigationMenuItem(input); err == nil {
			t.Errorf("unsafe image URL %q should be rejected", unsafeImage)
		}
	}
}

func TestNavigationMenuBatchTotalCapAndQueryLimit(t *testing.T) {
	db := newSQLiteTestDB(t)
	if err := database.MigrateLinghuaSchema(db); err != nil {
		t.Fatal(err)
	}
	repo := repository.New(db)
	svc := &Service{repo: repo}
	admin := &model.User{Role: model.UserRoleAdmin}

	// Reject oversized batch (> 30).
	oversized := make([]NavigationMenuItemInput, maxNavigationMenuItems+1)
	for i := range oversized {
		oversized[i] = NavigationMenuItemInput{
			ID: fmt.Sprintf("custom-%d", i), Title: "菜单", Path: fmt.Sprintf("/linghua/custom-%d", i), GroupTitle: "社区", Icon: "Sparkles",
		}
	}
	if _, err := svc.SaveAdminNavigationMenu(admin, oversized); err == nil {
		t.Fatal("oversized navigation menu batch should be rejected")
	}

	// Seeded schema starts with 4 built-in items; fill up to maxNavigationMenuItems (30).
	existing, err := svc.AdminNavigationMenu(admin)
	if err != nil {
		t.Fatal(err)
	}
	remaining := maxNavigationMenuItems - len(existing)
	fill := make([]NavigationMenuItemInput, remaining)
	for i := range fill {
		fill[i] = NavigationMenuItemInput{
			ID: fmt.Sprintf("fill-%d", i), Title: "填充菜单", Path: fmt.Sprintf("/linghua/fill-%d", i), GroupTitle: "社区", Icon: "Sparkles", Enabled: true,
		}
	}
	if _, err := svc.SaveAdminNavigationMenu(admin, fill); err != nil {
		t.Fatalf("filling up to cap failed: %v", err)
	}

	// Updating an existing item at the cap still succeeds.
	fill[0].Title = "已更新菜单"
	if _, err := svc.SaveAdminNavigationMenuItem(admin, fill[0]); err != nil {
		t.Fatalf("updating existing menu item at cap failed: %v", err)
	}

	// Adding a 31st item is rejected.
	extra := NavigationMenuItemInput{
		ID: "over-cap", Title: "超出上限", Path: "/linghua/over-cap", GroupTitle: "社区", Icon: "Sparkles",
	}
	if _, err := svc.SaveAdminNavigationMenuItem(admin, extra); err == nil {
		t.Fatal("expected 31st navigation menu item to be rejected")
	}

	// Repository NavigationMenuItems enforces defensive Limit(100).
	for i := 0; i < 80; i++ {
		item := model.NavigationMenuItem{
			ID: fmt.Sprintf("direct-%03d", i), Title: "直插", Path: fmt.Sprintf("/linghua/direct-%03d", i), GroupTitle: "社区", Icon: "Sparkles", Enabled: true,
		}
		if err := db.Create(&item).Error; err != nil {
			t.Fatal(err)
		}
	}
	listed, err := repo.NavigationMenuItems(false)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != 100 {
		t.Fatalf("NavigationMenuItems returned %d rows, want defensive cap 100", len(listed))
	}
}
