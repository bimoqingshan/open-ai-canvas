package main

import (
	"strings"
	"testing"

	"yingce/backend/internal/model"
)

func TestValidateLegacyModelIDsRejectsCorruptPlanBeforeApply(t *testing.T) {
	plans := []sourcePlan{
		{logicalModel: model.LogicalModel{Code: "image-pro"}},
		{logicalModel: model.LogicalModel{Code: "video-pro", LegacyModelIDsJSON: `["old-video"]`}},
		{logicalModel: model.LogicalModel{Code: "audio-pro", LegacyModelIDsJSON: `{"old":"audio"}`}},
	}

	err := validateLegacyModelIDs(plans)
	if err == nil {
		t.Fatal("validateLegacyModelIDs should reject a malformed legacy model ID list")
	}
	if !strings.Contains(err.Error(), "audio-pro") {
		t.Fatalf("error = %q, want logical model code", err)
	}
	if !strings.Contains(err.Error(), "旧模型 ID") {
		t.Fatalf("error = %q, want legacy model ID context", err)
	}
}

func TestValidateLegacyModelIDsAllowsEmptyAndValidPlans(t *testing.T) {
	plans := []sourcePlan{
		{logicalModel: model.LogicalModel{Code: "image-pro"}},
		{logicalModel: model.LogicalModel{Code: "video-pro", LegacyModelIDsJSON: `["old-video", "old-video-v2"]`}},
	}

	if err := validateLegacyModelIDs(plans); err != nil {
		t.Fatalf("validateLegacyModelIDs returned error: %v", err)
	}
	if plans[0].legacyModelIDs != nil {
		t.Fatalf("empty mapping = %#v, want nil", plans[0].legacyModelIDs)
	}
	if got, want := strings.Join(plans[1].legacyModelIDs, ","), "old-video,old-video-v2"; got != want {
		t.Fatalf("valid mapping = %q, want %q", got, want)
	}
}
