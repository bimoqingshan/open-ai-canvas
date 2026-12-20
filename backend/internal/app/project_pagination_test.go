package app

import (
	"math"
	"testing"

	"yingce/backend/internal/model"
)

func TestListDramasAndListProjectsPageClampExtremePaginationWithoutOverflow(t *testing.T) {
	svc, db := newProjectWorkbenchReadTestService(t)
	if err := db.AutoMigrate(&model.DramaProduction{}, &model.DramaEpisode{}, &model.DramaCast{}, &model.Task{}, &model.BillingOrder{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.Project{ID: "p-drama", UserID: "owner", Name: "短剧一"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.DramaProduction{ProjectID: "p-drama", UserID: "owner", Status: model.DramaStatusDraft, SettingsJSON: `{}`}).Error; err != nil {
		t.Fatal(err)
	}

	// Extreme page & pageSize in ListDramas must clamp and not overflow HasMore.
	dramaRes, err := svc.ListDramas("owner", DramaListRequest{Page: math.MaxInt, PageSize: 1000000})
	if err != nil {
		t.Fatalf("ListDramas extreme pagination failed: %v", err)
	}
	if dramaRes["page"] != maxProjectQueryPage || dramaRes["pageSize"] != 100 || dramaRes["hasMore"] != false || dramaRes["total"] != int64(1) {
		t.Fatalf("unexpected ListDramas extreme response: %#v", dramaRes)
	}

	dramaDefault, err := svc.ListDramas("owner", DramaListRequest{Page: 0, PageSize: 0})
	if err != nil {
		t.Fatalf("ListDramas zero pagination failed: %v", err)
	}
	if dramaDefault["page"] != 1 || dramaDefault["pageSize"] != 24 || dramaDefault["hasMore"] != false {
		t.Fatalf("unexpected ListDramas default response: %#v", dramaDefault)
	}

	// Extreme page & pageSize in ListProjectsPage must clamp and not overflow HasMore.
	projRes, err := svc.ListProjectsPage("owner", math.MaxInt, 1000000)
	if err != nil {
		t.Fatalf("ListProjectsPage extreme pagination failed: %v", err)
	}
	if projRes.Page != maxProjectQueryPage || projRes.PageSize != 100 || projRes.HasMore || projRes.Total != 1 {
		t.Fatalf("unexpected ListProjectsPage extreme response: %+v", projRes)
	}

	projDefault, err := svc.ListProjectsPage("owner", 0, 0)
	if err != nil {
		t.Fatalf("ListProjectsPage zero pagination failed: %v", err)
	}
	if projDefault.Page != 1 || projDefault.PageSize != 40 || projDefault.HasMore || len(projDefault.Projects) != 1 {
		t.Fatalf("unexpected ListProjectsPage default response: %+v", projDefault)
	}
}
