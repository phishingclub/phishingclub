package service

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/repository"
)

// TestProgramBackoff checks the wait doubles from one hour and stops at a day
func TestProgramBackoff(t *testing.T) {
	cases := map[int]time.Duration{
		1: time.Hour, 2: 2 * time.Hour, 3: 4 * time.Hour, 5: 16 * time.Hour,
		6: 24 * time.Hour, 50: 24 * time.Hour,
	}
	for failures, want := range cases {
		if got := programBackoff(failures); got != want {
			t.Errorf("failures %d: got %v want %v", failures, got, want)
		}
	}
}

func TestDeliveredStepsCountsEachRemovedStepOnce(t *testing.T) {
	templateID := uuid.New()
	stepA, stepB, removed := uuid.New(), uuid.New(), uuid.New()
	steps := []*model.ProgramStep{
		{ID: nullable.NewNullableWithValue(stepA), CampaignTemplateID: nullable.NewNullableWithValue(templateID), Position: nullable.NewNullableWithValue(0)},
		{ID: nullable.NewNullableWithValue(stepB), CampaignTemplateID: nullable.NewNullableWithValue(templateID), Position: nullable.NewNullableWithValue(1)},
	}
	// one send of a removed step with the same template covers one step only,
	// also when the send is listed twice
	got := deliveredSteps(steps, []repository.ProgramDelivery{
		{StepID: removed, TemplateID: &templateID},
		{StepID: removed, TemplateID: &templateID},
	})
	if len(got) != 1 || !got[stepA] {
		t.Fatalf("expected one step covered, got %v", got)
	}
	// a send of a step still in the list counts for that step only
	got = deliveredSteps(steps, []repository.ProgramDelivery{{StepID: stepB, TemplateID: &templateID}})
	if len(got) != 1 || !got[stepB] {
		t.Fatalf("expected step B only, got %v", got)
	}
}
