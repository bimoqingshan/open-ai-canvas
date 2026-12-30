package repository

import (
	"errors"
	"testing"
	"time"

	"gorm.io/gorm"
	"yingce/backend/internal/model"
)

func TestWorkflowProgressRollsBackWhenTargetDisappears(t *testing.T) {
	models := []any{&model.Project{}, &model.WorkflowInstance{}, &model.WorkflowStepInstance{}}
	t.Run("sqlite", func(t *testing.T) {
		testWorkflowProgressRollback(t, func(t *testing.T) *Repository {
			return openRegressionRepo(t, models...)
		})
	})
	t.Run("postgres", func(t *testing.T) {
		testWorkflowProgressRollback(t, func(t *testing.T) *Repository {
			db := ecommerceBatchTestPostgres(t)
			if err := db.AutoMigrate(models...); err != nil {
				t.Fatal(err)
			}
			return New(db)
		})
	})
}

func testWorkflowProgressRollback(t *testing.T, open func(*testing.T) *Repository) {
	t.Helper()
	for _, target := range []string{"current", "next", "instance", "project"} {
		t.Run(target, func(t *testing.T) {
			r := open(t)
			project := model.Project{ID: "p", UserID: "u", Revision: 1}
			instance := model.WorkflowInstance{ID: "w", ProjectID: project.ID, Status: model.WorkflowStatusActive, Revision: 1}
			step := model.WorkflowStepInstance{ID: "a", WorkflowInstanceID: instance.ID, StepKey: "first", Status: model.WorkflowStepStatusRunning}
			next := model.WorkflowStepInstance{ID: "b", WorkflowInstanceID: instance.ID, StepKey: "second", Status: model.WorkflowStepStatusPending}
			rows := map[string]any{"current": &step, "next": &next, "instance": &instance, "project": &project}
			for _, row := range []any{&project, &instance, &step, &next} {
				if err := r.db.Create(row).Error; err != nil {
					t.Fatal(err)
				}
			}
			if err := r.db.Delete(rows[target]).Error; err != nil {
				t.Fatal(err)
			}
			step.Status, step.UpdatedAt = model.WorkflowStepStatusCompleted, time.Now()
			next.Status, next.UpdatedAt = model.WorkflowStepStatusReady, step.UpdatedAt
			instance.Revision, instance.UpdatedAt = 2, step.UpdatedAt
			if target == "current" && !errors.Is(r.UpdateWorkflowStep(&step), gorm.ErrRecordNotFound) {
				t.Fatal("deleted step accepted")
			}
			if err := r.UpdateWorkflowProgress(&step, &next, &instance, project.ID); !errors.Is(err, gorm.ErrRecordNotFound) {
				t.Fatalf("missing %s accepted: %v", target, err)
			}
			for name, row := range rows {
				if name == target {
					continue
				}
				if err := r.db.First(row).Error; err != nil {
					t.Fatal(err)
				}
			}
			if target != "current" && step.Status != model.WorkflowStepStatusRunning ||
				target != "next" && next.Status != model.WorkflowStepStatusPending ||
				target != "instance" && instance.Revision != 1 || target != "project" && project.Revision != 1 {
				t.Fatalf("partial progress survived rollback: %s, %s, %d, %d", step.Status, next.Status, instance.Revision, project.Revision)
			}
		})
	}
}
