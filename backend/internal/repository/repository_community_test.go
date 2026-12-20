package repository

import (
	"slices"
	"testing"
	"time"

	"yingce/backend/internal/model"
)

func TestCommunityWorkDisplayOrderConsistentAcrossPublicAdminAndReorder(t *testing.T) {
	repo := openRegressionRepo(t, &model.CommunityWork{})

	base := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	reviewedMid := base.Add(2 * time.Hour)
	reviewedOld := base.Add(1 * time.Hour)

	// All three share Position=0 in the same category; work-nil-newest has ReviewedAt=nil
	// with CreatedAt newer than work-reviewed-mid's ReviewedAt, while work-nil-oldest has
	// ReviewedAt=nil with CreatedAt older than both.
	works := []model.CommunityWork{
		{
			ID: "work-reviewed-old", UserID: "u1", Title: "Reviewed Old", CategoryID: "cat-order",
			Status: model.CommunityWorkApproved, Position: 0,
			CreatedAt: base, ReviewedAt: &reviewedOld,
		},
		{
			ID: "work-nil-newest", UserID: "u1", Title: "Nil Reviewed Newest", CategoryID: "cat-order",
			Status: model.CommunityWorkApproved, Position: 0,
			CreatedAt: base.Add(3 * time.Hour), ReviewedAt: nil,
		},
		{
			ID: "work-reviewed-mid", UserID: "u1", Title: "Reviewed Mid", CategoryID: "cat-order",
			Status: model.CommunityWorkApproved, Position: 0,
			CreatedAt: base.Add(-time.Hour), ReviewedAt: &reviewedMid,
		},
		{
			ID: "work-nil-oldest", UserID: "u1", Title: "Nil Reviewed Oldest", CategoryID: "cat-order",
			Status: model.CommunityWorkApproved, Position: 0,
			CreatedAt: base.Add(-2 * time.Hour), ReviewedAt: nil,
		},
	}
	for i := range works {
		if err := repo.db.Create(&works[i]).Error; err != nil {
			t.Fatal(err)
		}
	}

	wantOrder := []string{"work-nil-newest", "work-reviewed-mid", "work-reviewed-old", "work-nil-oldest"}
	extractIDs := func(items []model.CommunityWork) []string {
		ids := make([]string, len(items))
		for i, item := range items {
			ids[i] = item.ID
		}
		return ids
	}

	publicItems, err := repo.PublicCommunityWorksAfter("", "", "cat-order", nil, 10)
	if err != nil {
		t.Fatal(err)
	}
	if got := extractIDs(publicItems); !slices.Equal(got, wantOrder) {
		t.Fatalf("PublicCommunityWorksAfter order = %v, want %v", got, wantOrder)
	}

	adminItems, total, err := repo.AdminCommunityWorks(string(model.CommunityWorkApproved), "cat-order", "", 1, 10)
	if err != nil {
		t.Fatal(err)
	}
	if total != 4 {
		t.Fatalf("AdminCommunityWorks total = %d, want 4", total)
	}
	if got := extractIDs(adminItems); !slices.Equal(got, wantOrder) {
		t.Fatalf("AdminCommunityWorks order = %v, want %v", got, wantOrder)
	}

	memCopy := append([]model.CommunityWork(nil), works...)
	sortCommunityWorksByDisplayOrder(memCopy)
	if got := extractIDs(memCopy); !slices.Equal(got, wantOrder) {
		t.Fatalf("sortCommunityWorksByDisplayOrder order = %v, want %v", got, wantOrder)
	}

	// Moving work-reviewed-mid up (-1) should swap it with work-nil-newest.
	moved, err := repo.MoveCommunityWork("work-reviewed-mid", "cat-order", -1)
	if err != nil || !moved {
		t.Fatalf("MoveCommunityWork moved=%v err=%v", moved, err)
	}
	wantAfterMove := []string{"work-reviewed-mid", "work-nil-newest", "work-reviewed-old", "work-nil-oldest"}
	publicAfter, err := repo.PublicCommunityWorksAfter("", "", "cat-order", nil, 10)
	if err != nil {
		t.Fatal(err)
	}
	adminAfter, _, err := repo.AdminCommunityWorks(string(model.CommunityWorkApproved), "cat-order", "", 1, 10)
	if err != nil {
		t.Fatal(err)
	}
	if got := extractIDs(publicAfter); !slices.Equal(got, wantAfterMove) {
		t.Fatalf("PublicCommunityWorksAfter after move = %v, want %v", got, wantAfterMove)
	}
	if got := extractIDs(adminAfter); !slices.Equal(got, wantAfterMove) {
		t.Fatalf("AdminCommunityWorks after move = %v, want %v", got, wantAfterMove)
	}
}
