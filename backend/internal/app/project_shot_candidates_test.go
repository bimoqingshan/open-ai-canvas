package app

import (
	"fmt"
	"strings"
	"testing"

	"yingce/backend/internal/model"

	"gorm.io/gorm"
)

func TestCreateProjectAssetCandidatesIsAtomicWhenLaterCandidateFails(t *testing.T) {
	svc, db := newProjectWorkflowV2TestService(t)
	project, unit := seedWorkflowProject(t, db)

	var before model.Project
	if err := db.First(&before, "id = ?", project.ID).Error; err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name       string
		candidates []AssetCandidateInput
	}{
		{
			name: "second candidate has invalid name",
			candidates: []AssetCandidateInput{
				{UnitID: unit.ID, Name: "合法场景", Category: string(model.AssetCategoryEnvironment)},
				{UnitID: unit.ID, Name: "   ", Category: string(model.AssetCategoryEnvironment)},
			},
		},
		{
			name: "second candidate has invalid character details",
			candidates: []AssetCandidateInput{
				{UnitID: unit.ID, Name: "合法角色", Category: string(model.AssetCategoryCharacter), Details: validCharacterCandidateDetails(nil)},
				{UnitID: unit.ID, Name: "缺失详情角色", Category: string(model.AssetCategoryCharacter), Details: map[string]any{"role": "配角"}},
			},
		},
		{
			name: "second candidate references nonexistent unit",
			candidates: []AssetCandidateInput{
				{UnitID: unit.ID, Name: "合法道具", Category: string(model.AssetCategoryProp)},
				{UnitID: "missing-unit", Name: "无效单元道具", Category: string(model.AssetCategoryProp)},
			},
		},
		{
			name: "second candidate references nonexistent shot",
			candidates: []AssetCandidateInput{
				{UnitID: unit.ID, Name: "合法道具2", Category: string(model.AssetCategoryProp)},
				{UnitID: unit.ID, ShotID: "missing-shot", Name: "无效镜头道具", Category: string(model.AssetCategoryProp)},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			created, err := svc.CreateProjectAssetCandidates("user-1", project.ID, CreateAssetCandidatesRequest{
				Source:     assetCandidateSourceChapterCharacter,
				Candidates: tc.candidates,
			})
			if err == nil {
				t.Fatalf("expected error, got %d created candidates", len(created))
			}

			var count int64
			if err := db.Model(&model.ProjectAssetCandidate{}).Where("project_id = ?", project.ID).Count(&count).Error; err != nil {
				t.Fatal(err)
			}
			if count != 0 {
				t.Fatalf("persisted %d candidates after failed batch, want 0", count)
			}

			var after model.Project
			if err := db.First(&after, "id = ?", project.ID).Error; err != nil {
				t.Fatal(err)
			}
			if after.Revision != before.Revision {
				t.Fatalf("project revision bumped from %d to %d on failed batch", before.Revision, after.Revision)
			}
		})
	}
}

func TestCreateProjectAssetCandidatesBatchesUnitAndShotExistenceChecks(t *testing.T) {
	svc, db := newProjectWorkflowV2TestService(t)
	project, unit := seedWorkflowProject(t, db)
	shot := model.Shot{ID: "shot-1", ProjectID: project.ID, UnitID: unit.ID, Title: "镜头一", Position: 1}
	if err := db.Create(&shot).Error; err != nil {
		t.Fatal(err)
	}

	var before model.Project
	if err := db.First(&before, "id = ?", project.ID).Error; err != nil {
		t.Fatal(err)
	}

	var unitQueries, shotQueries int
	if err := db.Callback().Query().After("gorm:query").Register("test:count_candidate_ref_checks", func(tx *gorm.DB) {
		if tx.Statement == nil {
			return
		}
		sqlText := tx.Statement.SQL.String()
		if strings.Contains(sqlText, "project_units") {
			unitQueries++
		}
		if strings.Contains(sqlText, "shots") {
			shotQueries++
		}
	}); err != nil {
		t.Fatal(err)
	}

	inputs := make([]AssetCandidateInput, 0, 11)
	for i := 0; i < 10; i++ {
		inputs = append(inputs, AssetCandidateInput{
			UnitID:   unit.ID,
			ShotID:   shot.ID,
			Name:     fmt.Sprintf("角色-%02d", i),
			Category: string(model.AssetCategoryCharacter),
			Details:  validCharacterCandidateDetails([]any{fmt.Sprintf("别名-%02d", i)}),
		})
	}
	// Duplicate via alias of 角色-00 in the same batch must be skipped.
	inputs = append(inputs, AssetCandidateInput{
		UnitID:   unit.ID,
		ShotID:   shot.ID,
		Name:     "别名-00",
		Category: string(model.AssetCategoryCharacter),
		Details:  validCharacterCandidateDetails(nil),
	})

	created, err := svc.CreateProjectAssetCandidates("user-1", project.ID, CreateAssetCandidatesRequest{
		Source:     assetCandidateSourceChapterCharacter,
		Candidates: inputs,
	})
	if err != nil {
		t.Fatalf("CreateProjectAssetCandidates failed: %v", err)
	}
	if len(created) != 10 {
		t.Fatalf("created = %d, want 10 (alias duplicate should be skipped)", len(created))
	}
	if unitQueries != 1 || shotQueries != 1 {
		t.Fatalf("existence queries = (units=%d, shots=%d), want (1, 1)", unitQueries, shotQueries)
	}

	var after model.Project
	if err := db.First(&after, "id = ?", project.ID).Error; err != nil {
		t.Fatal(err)
	}
	if after.Revision != before.Revision+1 {
		t.Fatalf("project revision = %d, want %d", after.Revision, before.Revision+1)
	}
}
