package workspace

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type failedProfileRunner struct{ step, fail int }

func (*failedProfileRunner) StreamsInput() bool       { return true }
func (*failedProfileRunner) DetectedPlatform() string { return "windows/amd64" }
func (r *failedProfileRunner) Run(_ context.Context, _ Command, _ LineHandler) (Result, error) {
	r.step++
	if r.step == r.fail {
		return Result{Stderr: "private-output"}, errors.Join(context.DeadlineExceeded, errors.New("private-detail"))
	}
	return Result{Stdout: `C:\profile`}, nil
}

func TestAgyPreparationReportsStepWithoutRunnerOutput(t *testing.T) {
	for i, step := range []string{"home lookup", "directory setup", "atomic write"} {
		runner := &failedProfileRunner{fail: i + 1}
		profile, err := PrepareAgyProfile(t.Context(), runner, "synthetic", "")
		if !errors.Is(err, ErrAgyProfilePrepare) || !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), step) || strings.Contains(err.Error(), "private-") {
			t.Fatalf("unsafe or missing preparation diagnostic for %s", step)
		}
		if runner.step != runner.fail || (profile.Dir != "") != (i == 2) {
			t.Fatal("unexpected retry or lost cleanup handle")
		}
	}
}
