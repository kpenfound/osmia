package hillclimb

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kpenfound/osmia/internal/flow"
)

func TestAnEvaluatorCommandRunsInTheMeasuredDirectoryWithTheRunValueAndWithoutDeliveryCredentials(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "a-delivery-credential")
	dir := t.TempDir()
	script := "#!/bin/sh\nprintf '{\"run\":\"%s\",\"token\":\"%s\",\"fixture\":\"%s\"}' \"$OSMIA_RUN\" \"$GITHUB_TOKEN\" \"$(cat fixture.txt)\"\n"
	if err := os.WriteFile(filepath.Join(dir, "measure.sh"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "fixture.txt"), []byte("here"), 0600); err != nil {
		t.Fatal(err)
	}
	out, err := Command{}.Measure(context.Background(), flow.ProjectData{}, dir, "./measure.sh", "r42")
	if err != nil {
		t.Fatal(err)
	}
	if out != `{"run":"r42","token":"","fixture":"here"}` {
		t.Fatalf("the evaluator printed %s", out)
	}
}

func TestAnEvaluatorCommandThatFailsReportsWhatItWroteToStandardError(t *testing.T) {
	_, err := Command{}.Measure(context.Background(), flow.ProjectData{}, t.TempDir(), "echo no fixture >&2; exit 3", "r1")
	if err == nil || !strings.Contains(err.Error(), "no fixture") {
		t.Fatalf("a failing evaluator returned %v", err)
	}
}
