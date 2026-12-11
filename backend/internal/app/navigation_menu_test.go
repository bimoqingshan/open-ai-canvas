package app

import (
	"encoding/json"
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
	input.ContactCards[0].ImageURL = "javascript:alert(1)"
	if _, err := normalizeNavigationMenuItem(input); err == nil {
		t.Fatal("unsafe image URL should be rejected")
	}
}
