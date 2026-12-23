//go:build daggercli

package checks

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

//go:embed testdata/daggercli
var daggerCLIFixture embed.FS

func TestRealDaggerCLI(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	fixture := t.TempDir()
	if err := os.CopyFS(fixture, daggerCLIFixture); err != nil {
		t.Fatal(err)
	}
	t.Chdir(filepath.Join(fixture, "testdata", "daggercli"))
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Minute)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "git", "init", "--quiet").CombinedOutput(); err != nil {
		t.Fatalf("initialize fixture repository: %v\n%s", err, out)
	}

	t.Run("the engine is named for the release the CLI reports", func(t *testing.T) {
		cli := daggerOutput(t, ctx, "version")
		engine := strings.TrimSpace(daggerOutput(t, ctx, "core", "version"))
		t.Logf("CLI: %s\nEngine: %s", cli, engine)
		if !strings.HasPrefix(strings.Join(strings.Fields(cli), " "), "version: v1.0.0 commit:") {
			t.Fatalf("expected the v1.0.0 CLI, got:\n%s", cli)
		}
		if release, _, _ := strings.Cut(engine, "+"); release != "v1.0.0" {
			t.Fatalf("expected the v1.0.0 engine, got %q", engine)
		}
		address, release, err := Engine(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("Osmia engine: %s (%s)", address, release)
		if release != "v1.0.0" || address != "docker-container://dagger-engine-v1.0.0" {
			t.Fatalf("Osmia discovered engine %q at release %q", address, release)
		}
	})

	const standalone = "dag://#Fixture.standalone"
	const matrix = "dag://#FixtureItem.verify"
	const passing = matrix + "&fixture-group=left%20%26%20right&fixture-item=shared%2Bcase"
	const failing = matrix + "&fixture-group=other&fixture-item=shared%2Bcase"
	t.Run("listing distinguishes the standalone check, matrix and its items", func(t *testing.T) {
		summaries := strings.Fields(daggerOutput(t, ctx, "check", "-l", "--format=link"))
		if want := []string{standalone, matrix}; !slices.Equal(summaries, want) {
			t.Fatalf("check summaries = %q, want %q", summaries, want)
		}
		items := strings.Fields(daggerOutput(t, ctx, "check", "-la", "--format=link"))
		want := []string{
			standalone,
			passing,
			matrix + "&fixture-group=left%20%26%20right&fixture-item=sibling",
			failing,
			matrix + "&fixture-group=other&fixture-item=sibling",
		}
		if !slices.Equal(items, want) {
			t.Fatalf("expanded checks = %q, want %q", items, want)
		}
	})

	for _, item := range []struct {
		name, group, link, coordinates, result, failure string
	}{
		{
			name:        "passing item with escaped coordinates",
			group:       "left & right",
			link:        passing,
			coordinates: `✔ fixture-group="left & right" fixture-item=shared+case`,
			result:      "✔ 1 passed",
		},
		{
			name:        "intentional failure in a different group",
			group:       "other",
			link:        failing,
			coordinates: "✘ fixture-group=other fixture-item=shared+case",
			result:      "✘ 1 failed",
			failure:     "ran fixture <other> <shared+case>",
		},
	} {
		t.Run(item.name, func(t *testing.T) {
			link := strings.TrimSpace(daggerOutput(t, ctx, "check", "-la", "--format=link",
				"--fixture-group="+item.group, "--fixture-item=shared+case"))
			if link != item.link {
				t.Fatalf("scoped item = %q, want %q", link, item.link)
			}
			out, err := exec.CommandContext(ctx, "dagger", "--progress=report", "check", link).CombinedOutput()
			report := string(out)
			t.Log(report)
			if item.failure != "" {
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != 1 ||
					!strings.Contains(report, item.failure) ||
					!strings.Contains(report, "exit code: 17") {
					t.Fatalf("expected the selected item's deliberate failure, got %v:\n%s", err, report)
				}
			} else if err != nil {
				t.Fatalf("expected the selected item to pass, got %v:\n%s", err, report)
			}
			if strings.Count(report, "CHECKS  "+item.result+"\n") != 2 ||
				!strings.Contains(report, "\n    "+item.coordinates+" ") {
				t.Fatalf("expected only %s in the check results:\n%s", item.coordinates, report)
			}
		})
	}
}

func daggerOutput(t *testing.T, ctx context.Context, args ...string) string {
	t.Helper()
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "dagger", args...)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("dagger %q: %v\n%s%s", args, err, out, &stderr)
	}
	return string(out)
}
