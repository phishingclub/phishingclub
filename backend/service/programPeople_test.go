package service

import (
	"testing"

	"github.com/phishingclub/phishingclub/model"
)

// TestAnonymousEnrollmentStatus checks the recipient page shows an anonymous
// program as enrolled, left or closed only
func TestAnonymousEnrollmentStatus(t *testing.T) {
	cases := []struct {
		status string
		closed bool
		want   string
	}{
		{model.ProgramEnrollmentActive, false, model.ProgramEnrollmentActive},
		{model.ProgramEnrollmentCompleted, false, model.ProgramEnrollmentActive},
		{model.ProgramEnrollmentExited, false, model.ProgramEnrollmentExited},
		{model.ProgramEnrollmentCompleted, true, model.ProgramEnrollmentStopped},
		{model.ProgramEnrollmentStopped, true, model.ProgramEnrollmentStopped},
		{model.ProgramEnrollmentExited, true, model.ProgramEnrollmentExited},
	}
	for _, c := range cases {
		if got := anonymousEnrollmentStatus(c.status, c.closed); got != c.want {
			t.Errorf("%s closed=%v: got %s, want %s", c.status, c.closed, got, c.want)
		}
	}
}
