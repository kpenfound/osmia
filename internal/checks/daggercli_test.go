//go:build daggercli

package checks

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/checkselect"
	"github.com/kpenfound/osmia/internal/flow"
)

const (
	testOne   = "dag+check://go/modules/packages/tests/test?go-module=.&go-package=a&go-test=TestOne"
	testBreak = "dag+check://go/modules/packages/tests/test?go-module=.&go-package=broken&go-test=TestBroken"
)

func fixture(t *testing.T, broken bool) string {
	t.Helper()
	dir := t.TempDir()
	lock, err := os.ReadFile("../../dagger.lock")
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"dagger.lock":                        string(lock),
		"dagger.toml":                        "[modules.go]\nsource = \"dagger.io/go\"\n\n[modules.dang-sdk]\nsource = \"dagger.io/sdk/dang\"\n\n[sdks.dang]\nmodule = \"dang-sdk\"\n\n[modules.fixture]\nsource = \".dagger/fixture\"\nmain = true\n",
		".dagger/fixture/dagger-module.toml": "name = \"fixture\"\nengineVersion = \"v1.0.0-beta.15\"\n\n[runtime]\nsource = \"dang\"\n",
		".dagger/fixture/main.dang":          "type Fixture {\n  pub standalone: Void @check { null }\n}\n",
		"go.mod":                             "module fixture\n\ngo 1.26\n",
		"a/a.go":                             "package a\n",
		"a/a_test.go":                        "package a\n\nimport \"testing\"\n\nfunc TestOne(t *testing.T) {}\n\nfunc TestTwo(t *testing.T) {}\n",
	}
	if broken {
		files["broken/broken.go"] = "package broken\n"
		files["broken/broken_test.go"] = "package broken\n\nimport \"testing\"\n\nfunc TestBroken(t *testing.T) { t.Fatal(\"wrong answer\") }\n"
	}
	for name, content := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func nestedDagger(t *testing.T) {
	t.Helper()
	cli, err := exec.LookPath("dagger")
	if err != nil {
		t.Fatal(err)
	}
	var script strings.Builder
	script.WriteString("#!/bin/sh\n")
	fmt.Fprintf(&script, "if [ \"$1\" = version ]; then exec '%s' \"$@\"; fi\n", cli)
	fmt.Fprintf(&script, "exec env -i PATH=\"$PATH\" HOME=\"$HOME\" NO_COLOR=1 DAGGER_SESSION_PORT=\"$DAGGER_SESSION_PORT\" DAGGER_SESSION_TOKEN=\"$DAGGER_SESSION_TOKEN\" _DAGGER_NESTED_CLIENT_ID=\"$_DAGGER_NESTED_CLIENT_ID\" '%s' -W \"$(pwd)\" \"$@\"\n", cli)
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "dagger"), []byte(script.String()), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestRealDaggerCLI(t *testing.T) {
	nestedDagger(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	d := Dagger{}
	passing, failing := fixture(t, false), fixture(t, true)

	t.Run("the engine is named for the release the CLI reports", func(t *testing.T) {
		out, err := exec.CommandContext(ctx, "dagger", "version").CombinedOutput()
		if err != nil {
			t.Fatalf("dagger version: %v: %s", err, out)
		}
		address, release, err := d.Engine(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(out), release) || address != "docker-container://dagger-engine-"+release {
			t.Fatalf("engine %q at release %q; dagger version says:\n%s", address, release, out)
		}
	})
	t.Run("a workspace whose checks pass is passed", func(t *testing.T) {
		result, output, err := d.Run(ctx, passing, flow.CheckInput{})
		if err != nil {
			t.Fatal(err)
		}
		if result.State != "passed" || len(result.Flaky) != 0 || len(result.Failed) != 0 {
			t.Fatalf("result %+v\n%s", result, output)
		}
	})
	t.Run("a failing test fails the run and its name is in the output", func(t *testing.T) {
		result, output, err := d.Run(ctx, failing, flow.CheckInput{})
		if err != nil {
			t.Fatal(err)
		}
		if result.State != "failed" || len(result.Failed) == 0 || !strings.Contains(output, "TestBroken") {
			t.Fatalf("result %+v\n%s", result, output)
		}
	})
	t.Run("the collections and every test are listed as links", func(t *testing.T) {
		roots, err := d.list(ctx, failing, checkselect.Descriptions{}, false)
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"dag+check://dang-sdk/generate/stale", "dag+check://go/modules/packages/generate/stale", "dag+check://go/modules/packages/tests/test", "dag+check://standalone"}
		if !slices.Equal(roots, want) {
			t.Fatalf("top-level checks %q, want %q", roots, want)
		}
		links, err := d.list(ctx, failing, checkselect.Descriptions{}, true)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(links, testOne) || !slices.Contains(links, testBreak) || !slices.Contains(links, "dag+check://standalone") {
			t.Fatalf("expanded checks %q", links)
		}
		scoped, err := d.list(ctx, failing, checkselect.Descriptions{}, true, want[2])
		if err != nil {
			t.Fatal(err)
		}
		if len(scoped) != 3 || !slices.Contains(scoped, testOne) || !slices.Contains(scoped, testBreak) {
			t.Fatalf("checks of %s: %q", want[2], scoped)
		}
	})
	t.Run("a selection runs its checks and no others", func(t *testing.T) {
		run := func(links ...string) (string, string) {
			t.Helper()
			plan := checkPlan{groups: checkselect.InvocationGroups(links)}
			result, output, err := d.runPlan(ctx, failing, flow.CheckInput{}, plan)
			if err != nil {
				t.Fatal(err)
			}
			return result.State, output
		}
		state, output := run(testOne)
		if state != "passed" || !strings.Contains(output, "TestOne") || strings.Contains(output, "TestBroken") {
			t.Fatalf("state %s\n%s", state, output)
		}
		state, output = run(testOne, testBreak)
		if state != "failed" || !strings.Contains(output, "TestBroken") {
			t.Fatalf("state %s\n%s", state, output)
		}
	})
}
