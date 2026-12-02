//go:build daggercli

package checks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kpenfound/agentcore/agent"
	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/checkselect"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/isolation"
	"github.com/kpenfound/osmia/internal/verification"
)

func realCLIWorkspace(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	lock, err := os.ReadFile("../../dagger.lock")
	must(t, err)
	files := map[string]string{
		"dagger.lock":                        string(lock),
		"dagger.toml":                        "[modules.go]\nsource = \"dagger.io/go\"\n\n[modules.dang-sdk]\nsource = \"dagger.io/sdk/dang\"\n\n[sdks.dang]\nmodule = \"dang-sdk\"\n\n[modules.fixture]\nsource = \".dagger/fixture\"\n",
		".dagger/fixture/dagger-module.toml": "name = \"fixture\"\nengineVersion = \"v1.0.0-beta.15\"\n\n[runtime]\nsource = \"dang\"\n",
		".dagger/fixture/main.dang":          "type Fixture {\n  pub standalone: Void @check { null }\n}\n",
		"go.mod":                             "module fixture\n\ngo 1.26\n",
		"a/a.go":                             "package a\n",
		"a/a_test.go":                        "package a\n\nimport \"testing\"\n\nfunc TestOne(t *testing.T) {}\n\nfunc TestTwo(t *testing.T) {}\n",
		"b/b.go":                             "package b\n",
		"b/b_test.go":                        "package b\n\nimport \"testing\"\n\nfunc TestThree(t *testing.T) {}\n\nfunc TestFour(t *testing.T) {}\n",
		"broken/broken.go":                   "package broken\n",
		"broken/broken_test.go":              "package broken\n\nimport \"testing\"\n\nfunc TestBroken(t *testing.T) { t.Fatal(\"wrong answer\") }\n",
		"order/order.go":                     "package order\n",
		"order/order_test.go":                "package order\n\nimport (\"flag\"; \"strings\"; \"testing\")\n\nfunc TestLast(t *testing.T) {\n\tif strings.Contains(flag.Lookup(\"test.run\").Value.String(), \"TestNeighbour\") {\n\t\tt.Fatal(\"fails beside TestNeighbour\")\n\t}\n}\n\nfunc TestIdle(t *testing.T) {}\n",
		"neighbour/neighbour.go":             "package neighbour\n",
		"neighbour/neighbour_test.go":        "package neighbour\n\nimport \"testing\"\n\nfunc TestNeighbour(t *testing.T) {}\n",
		"lone/lone.go":                       "package lone\n",
		"lone/lone_test.go":                  "package lone\n\nimport \"testing\"\n\nfunc TestLone(t *testing.T) {}\n",
	}
	for name, content := range files {
		path := filepath.Join(dir, name)
		must(t, os.MkdirAll(filepath.Dir(path), 0700))
		must(t, os.WriteFile(path, []byte(content), 0600))
	}
	return dir
}

func installNestedDagger(t *testing.T) {
	t.Helper()
	cli, err := exec.LookPath("dagger")
	must(t, err)
	var script strings.Builder
	script.WriteString("#!/bin/sh\n")
	for _, name := range []string{"DAGGER_SESSION_PORT", "DAGGER_SESSION_TOKEN", "_DAGGER_NESTED_CLIENT_ID"} {
		fmt.Fprintf(&script, "export %s='%s'\n", name, os.Getenv(name))
	}
	fmt.Fprintf(&script, "if [ \"$1\" = version ]; then exec '%s' \"$@\"; fi\n", cli)
	fmt.Fprintf(&script, "exec '%s' -W \"$(pwd)\" \"$@\"\n", cli)
	bin := t.TempDir()
	must(t, os.WriteFile(filepath.Join(bin, "dagger"), []byte(script.String()), 0700))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func reportedTest(link string) string {
	return strings.Replace(link, "dag+check://go/modules/packages/tests/test?", "dag://?check=test&", 1)
}

func TestRealDaggerCLI(t *testing.T) {
	installNestedDagger(t)
	const (
		testOne       = "dag+check://go/modules/packages/tests/test?go-module=.&go-package=a&go-test=TestOne"
		packageB      = "dag+check://go/modules/packages/tests/test?go-module=.&go-package=b"
		packageA      = "dag+check://go/modules/packages/tests/test?go-module=.&go-package=a"
		broken        = "dag+check://go/modules/packages/tests/test?go-module=.&go-package=broken"
		noneMatch     = "dag+check://go/modules/packages/tests/test?go-module=.&go-package=does/not/exist"
		beside        = "dag+check://go/modules/packages/tests/test?go-module=.&go-package=neighbour&go-package=order&go-test=TestLast&go-test=TestNeighbour"
		last          = "dag://?check=test&go-module=.&go-package=order&go-test=TestLast"
		neighbourTest = "dag://?check=test&go-module=.&go-package=neighbour&go-test=TestNeighbour"
		lone          = "dag+check://go/modules/packages/tests/test?go-module=.&go-package=lone"
		loneTest      = "dag://?check=test&go-module=.&go-package=lone&go-test=TestLone"
	)
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Minute)
	defer cancel()
	dir := realCLIWorkspace(t)
	checks := DaggerChecks{}
	check := func(t *testing.T, links ...string) (CheckResult, string, []string, error) {
		t.Helper()
		result, err := checks.Check(ctx, dir, Identity{}, links)
		must(t, err)
		status, failed, reason := ClassifyChecks(result, nil)
		return result, status, failed, reason
	}

	t.Run("package addresses with different filters are refused", func(t *testing.T) {
		version, err := exec.CommandContext(ctx, "dagger", "version").CombinedOutput()
		if err != nil {
			t.Fatalf("dagger version: %v: %s", err, version)
		}
		var output bytes.Buffer
		started := time.Now()
		exit, _, err := checks.dagger(ctx, dir, Identity{}, false, &output, checkArgs([]string{packageA, packageB})...)
		must(t, err)
		t.Logf("CLI %s; two package-only links %q; exit %d in %s\n%s", version, []string{packageA, packageB}, exit, time.Since(started), output.String())
		if exit == 0 || !strings.Contains(output.String(), "addresses with different filters") || strings.Contains(output.String(), "CHECKS") {
			t.Fatalf("exit %d: %s", exit, output.String())
		}
	})
	t.Run("display links omit parents that metadata retains", func(t *testing.T) {
		var output bytes.Buffer
		exit, _, err := checks.dagger(ctx, dir, Identity{}, false, &output, "list", "checks", "--all", "--format=link")
		must(t, err)
		if exit != 0 || !slices.Contains(checkselect.Links(output.String()), "dag+check://?go-test=TestOne") {
			t.Fatalf("display listing exited %d: %s", exit, output.String())
		}
		links, err := checks.List(ctx, dir, Identity{})
		must(t, err)
		if !slices.Contains(links, testOne) {
			t.Fatalf("metadata lost TestOne's parents: %q", links)
		}
	})
	t.Run("lists every test as a link", func(t *testing.T) {
		links, err := checks.List(ctx, dir, Identity{})
		must(t, err)
		if !slices.Contains(links, testOne) || !slices.Contains(links, broken+"&go-test=TestBroken") {
			t.Fatalf("listed %q", links)
		}
	})
	t.Run("attributes expanded links to top-level checks", func(t *testing.T) {
		roots, err := checks.ListTopLevel(ctx, dir, Identity{})
		must(t, err)
		links, err := checks.List(ctx, dir, Identity{})
		must(t, err)
		wantRoots := []string{
			"dag+check://dang-sdk/generate/stale",
			"dag+check://fixture/standalone",
			"dag+check://go/modules/packages/generate/stale",
			"dag+check://go/modules/packages/tests/test",
		}
		if !slices.Equal(roots, wantRoots) {
			t.Fatalf("top-level listing %q, want %q", roots, wantRoots)
		}
		var stale, tests []string
		for _, pkg := range []string{"a", "b", "broken", "lone", "neighbour", "order"} {
			stale = append(stale, "dag+check://go/modules/packages/generate/stale?go-module=.&go-package="+pkg)
		}
		for _, item := range []struct {
			pkg, test string
		}{
			{"a", "TestOne"}, {"a", "TestTwo"},
			{"b", "TestFour"}, {"b", "TestThree"},
			{"broken", "TestBroken"}, {"lone", "TestLone"},
			{"neighbour", "TestNeighbour"},
			{"order", "TestIdle"}, {"order", "TestLast"},
		} {
			tests = append(tests, "dag+check://go/modules/packages/tests/test?go-module=.&go-package="+item.pkg+"&go-test="+item.test)
		}
		standalone := wantRoots[:2]
		wantLinks := slices.Concat(standalone, stale, tests)
		slices.Sort(wantLinks)
		if !slices.Equal(links, wantLinks) {
			t.Fatalf("expanded listing %q, want %q", links, wantLinks)
		}
		scoped := make(map[string][]string, len(roots))
		for _, root := range roots {
			started := time.Now()
			scoped[root], err = checks.ListScoped(ctx, dir, Identity{}, root)
			must(t, err)
			t.Logf("scoped --all listing %s took %s: %q", root, time.Since(started), scoped[root])
		}
		plan, err := checkselect.BreadthScoped(roots, links, scoped)
		must(t, err)
		if len(plan.Roots) != len(wantRoots) || len(plan.Uncovered) != 0 {
			t.Fatalf("attribution roots %+v, uncovered %q", plan.Roots, plan.Uncovered)
		}
		for i, root := range plan.Roots {
			want := tests
			if root.Link == wantRoots[2] {
				want = stale
			}
			if slices.Contains(standalone, root.Link) {
				want = []string{root.Link}
			}
			collection := !slices.Contains(standalone, root.Link)
			if !slices.Equal(scoped[root.Link], want) {
				t.Errorf("scoped listing for %s: %q, want %q", root.Link, scoped[root.Link], want)
			}
			if root.Link != wantRoots[i] || root.Collection != collection || !slices.Equal(root.Links, want) {
				t.Errorf("attribution for %s: %+v, want links %q", wantRoots[i], root, want)
			}
		}
		depth := checkselect.Depth(checkselect.BreadthResult{Collections: []checkselect.Root{{Link: wantRoots[3], Links: tests, Collection: true}}})
		if len(depth.Collections) != 1 || len(depth.Collections[0].Hierarchy) != 3 || depth.Collections[0].Hierarchy[1].Level != "go-package" {
			t.Fatalf("metadata hierarchy %+v", depth)
		}
		t.Logf("top-level listing %q; expanded listing %q; attribution roots %+v; uncovered %q", roots, links, plan.Roots, plan.Uncovered)
	})
	t.Run("offers narrow checks from the real listing", func(t *testing.T) {
		links, err := checks.List(ctx, dir, Identity{})
		must(t, err)
		candidates, ok := checkselect.Candidates(links, checkselect.MaxQuestions)
		if !ok || len(candidates) == 0 {
			t.Fatalf("no candidates from %q", links)
		}
		for _, broad := range []string{"dag+check://test", "dag+check://go/modules/packages/tests/test?go-module=."} {
			if slices.Contains(candidates, broad) {
				t.Errorf("broad option %s in %q", broad, candidates)
			}
		}
		if !slices.Contains(candidates, testOne) && !slices.Contains(candidates, packageA) {
			t.Fatalf("missing workspace tests or packages from %q; listed %q", candidates, links)
		}
		t.Logf("real listing %q; candidates %q", links, candidates)
	})
	for _, picks := range []int{0, 2} {
		t.Run(fmt.Sprintf("runs mixed selection with fallback picks %d", picks), func(t *testing.T) {
			selection := api.CheckSelection{Mode: SelectionSelected, Links: []string{testOne, packageB}, Candidates: 2, Judgment: "recorded-selection", FallbackPicks: picks}
			started := time.Now()
			result, ran, err := RunSelection(ctx, checks, dir, Identity{}, selection)
			must(t, err)
			status, failed, reason := ClassifyChecks(result, nil)
			if !slices.Equal(ran.Links, selection.Links) || ran.Judgment != selection.Judgment || ran.FallbackPicks != picks {
				t.Fatalf("selection changed: %+v", ran)
			}
			t.Logf("mixed selection took %s; actual commands %q\n%s", time.Since(started), result.Command, result.Output)
			if status != ChecksPassed || len(failed) != 0 || reason != nil {
				t.Fatalf("classified %s, %q, %v:\n%s", status, failed, reason, result.Output)
			}
			var actual []string
			for _, line := range strings.Split(result.Output, "\n") {
				if m := reportCheck.FindStringSubmatch(line); m != nil {
					actual = append(actual, m[3])
				}
			}
			want := []string{
				reportedTest(testOne),
				reportedTest(packageB) + "&go-test=TestThree",
				reportedTest(packageB) + "&go-test=TestFour",
			}
			slices.Sort(actual)
			slices.Sort(want)
			if !slices.Equal(actual, want) {
				t.Fatalf("ran %q, want exactly %q:\n%s", actual, want, result.Output)
			}
		})
	}
	t.Run("runs links that differ in one filter as one view", func(t *testing.T) {
		if got := Command([]string{packageA, packageB}); slices.Contains(got, "&&") {
			t.Fatalf("command %q", got)
		}
		started := time.Now()
		result, status, failed, reason := check(t, packageA, packageB)
		t.Logf("grouped packages took %s; actual commands %q\n%s", time.Since(started), result.Command, result.Output)
		if status != ChecksPassed || len(failed) != 0 || reason != nil {
			t.Fatalf("classified %s, %q, %v:\n%s", status, failed, reason, result.Output)
		}
		for _, want := range []string{"go-test=TestOne", "go-test=TestTwo", "go-test=TestThree", "go-test=TestFour"} {
			if !strings.Contains(result.Output, want) {
				t.Fatalf("output lacks %q:\n%s", want, result.Output)
			}
		}
	})
	t.Run("measures repeated workspace loading", func(t *testing.T) {
		started := time.Now()
		check(t, packageA)
		check(t, packageB)
		separate := time.Since(started)
		started = time.Now()
		check(t, packageA, packageB)
		t.Logf("same cached package selection: two commands %s; one exact grouped command %s", separate, time.Since(started))
	})
	t.Run("a failed check is retained while later invocations finish", func(t *testing.T) {
		result, status, failed, _ := check(t, broken+"&go-test=TestBroken", packageA)
		if status != ChecksFailed || result.ExitCode == 0 || !slices.Equal(failed, []string{reportedTest(broken) + "&go-test=TestBroken"}) {
			t.Fatalf("classified %s, exit %d, failed %q:\n%s", status, result.ExitCode, failed, result.Output)
		}
		if result.Refusal != "" || !strings.Contains(result.Output, "wrong answer") {
			t.Fatalf("refusal %q:\n%s", result.Refusal, result.Output)
		}
		_, _, passed := parseCheckReportResults(result.Output)
		for _, name := range []string{"TestOne", "TestTwo"} {
			if !slices.Contains(passed, reportedTest(packageA)+"&go-test="+name) {
				t.Fatalf("later invocation did not pass %s; passed %q:\n%s", name, passed, result.Output)
			}
		}
	})
	t.Run("a check that passes alone is a flake and the rest of its view runs", func(t *testing.T) {
		result, status, failed, reason := check(t, beside)
		t.Logf("flake reports, commands %q:\n%s", result.Command, result.Output)
		if status != ChecksPassed || len(failed) != 0 || reason != nil || result.ExitCode != 0 || !slices.Contains(result.Flaky, last) {
			t.Fatalf("classified %s, %q, %v, exit %d, flaky %q:\n%s", status, failed, reason, result.ExitCode, result.Flaky, result.Output)
		}
		_, failures := parseCheckReport(result.Output)
		for _, link := range result.Flaky {
			if (link != last && link != neighbourTest) || !slices.ContainsFunc(failures, func(f checkFailure) bool { return f.link == link }) {
				t.Fatalf("flake not backed by an allowed failed check: %s\n%s", link, result.Output)
			}
		}
		for _, want := range []string{"fails beside TestNeighbour", "go-test=TestNeighbour", "--skip " + last} {
			if !strings.Contains(result.Output, want) {
				t.Fatalf("output lacks %q:\n%s", want, result.Output)
			}
		}
		if summary, _ := SummarizeCheckOutput(result.Output, result.ExitCode); !strings.Contains(summary, "[passed on rerun]") || !strings.Contains(summary, "fails beside TestNeighbour") {
			t.Fatalf("summary: %q", summary)
		}
		if !strings.Contains(result.Output, "$ dagger "+strings.Join(checkArgs([]string{last}), " ")+"\n") {
			t.Fatalf("no isolated rerun for TestLast:\n%s", result.Output)
		}
		if strings.Contains(result.Output, "go-test=TestIdle") {
			t.Fatalf("selected view widened to TestIdle:\n%s", result.Output)
		}
	})
	t.Run("a failed rerun of the same address replays the failure", func(t *testing.T) {
		exact := broken + "&go-test=TestBroken"
		result, status, failed, _ := check(t, exact)
		if status != ChecksFailed || len(failed) != 1 || len(result.Flaky) != 0 || strings.Count(result.Output, "$ dagger") != 1 {
			t.Fatalf("classified %s, %q, flaky %q:\n%s", status, failed, result.Flaky, result.Output)
		}
	})
	t.Run("skipping every check of a view is recognised as nothing left to run", func(t *testing.T) {
		var addressed, bare bytes.Buffer
		exit, _, err := checks.dagger(ctx, dir, Identity{}, false, &addressed, skipArgs([]string{lone}, []string{loneTest})...)
		must(t, err)
		if !reportNothingSelected.MatchString(refusal(addressed.String(), exit)) {
			t.Fatalf("exit %d, refusal %q:\n%s", exit, refusal(addressed.String(), exit), addressed.String())
		}
		links, err := checks.List(ctx, dir, Identity{})
		must(t, err)
		exit, _, err = checks.dagger(ctx, dir, Identity{}, false, &bare, skipArgs(nil, links)...)
		must(t, err)
		if !reportNothingSelected.MatchString(refusal(bare.String(), exit)) {
			t.Fatalf("exit %d, refusal %q:\n%s", exit, refusal(bare.String(), exit), bare.String())
		}
	})
	t.Run("a link that matches nothing is refused with Dagger's error", func(t *testing.T) {
		result, status, _, reason := check(t, noneMatch)
		if status != ChecksIncomplete || result.Refusal == "" || reason == nil || !strings.Contains(reason.Error(), result.Refusal) {
			t.Fatalf("classified %s, refusal %q, reason %v:\n%s", status, result.Refusal, reason, result.Output)
		}
	})
	t.Run("addresses with different filters are recognised as refused", func(t *testing.T) {
		var output bytes.Buffer
		exit, _, err := checks.dagger(ctx, dir, Identity{}, false, &output, checkArgs([]string{testOne, packageB})...)
		must(t, err)
		if exit == 0 || !strings.Contains(output.String(), "addresses with different filters") || refusal(output.String(), exit) == "" {
			t.Fatalf("exit %d is not recognised as a refusal:\n%s", exit, output.String())
		}
	})
	t.Run("a refused selection runs every check", func(t *testing.T) {
		selection := api.CheckSelection{Mode: SelectionSelected, Links: []string{noneMatch}, Candidates: 1, Judgment: "judgment"}
		result, ran, err := RunSelection(ctx, checks, dir, Identity{}, selection)
		must(t, err)
		if ran.Mode != SelectionFull || ran.Reason != SelectionRefused || ran.Detail == "" || ran.Judgment != "judgment" {
			t.Fatalf("selection %+v", ran)
		}
		if status, _, _ := ClassifyChecks(result, nil); status != ChecksFailed || !strings.Contains(result.Output, "wrong answer") {
			t.Fatalf("classified %s:\n%s", status, result.Output)
		}
	})
}

func TestRealDaggerCLIServiceID(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "dagger", "query")
	cmd.Stdin = strings.NewReader(`{container{withDefaultArgs(args:["sleep","60"]){asService{id}}}}`)
	var diagnostic bytes.Buffer
	cmd.Stderr = &diagnostic
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("Service ID query: %v: %s", err, diagnostic.String())
	}
	var response struct {
		Container struct {
			WithDefaultArgs struct{ AsService struct{ ID string } }
		}
	}
	must(t, json.Unmarshal(output, &response))
	if !previewServiceID(response.Container.WithDefaultArgs.AsService.ID) {
		t.Fatalf("real CLI Service ID refused: %s", output)
	}
}

func TestRealDaggerCLITraceFetchCommandParses(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	for _, check := range []string{"", "test:a", "-x", "--help", "a b"} {
		args := append(TraceFetchCommand("2f123ba77bf7bd2d4db2f70ed20613e8", check), "--help")
		home := t.TempDir()
		cmd := exec.CommandContext(ctx, "dagger", args...)
		cmd.Dir = home
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "TMPDIR=" + home, "NO_COLOR=1"}
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("dagger %q: %v: %s", args, err, output)
		}
		if !strings.Contains(string(output), "dagger cloud traces view [trace]") || !strings.Contains(string(output), "--check string") {
			t.Fatalf("dagger %q did not show the trace command's help:\n%s", args, output)
		}
	}
}

func viewCLI(ctx context.Context, t *testing.T, root string, args ...string) (string, int) {
	t.Helper()
	cli, err := exec.LookPath("dagger")
	must(t, err)
	if head, err := os.ReadFile(cli); err != nil || bytes.HasPrefix(head, []byte("#!")) {
		t.Fatalf("%s is a wrapper, not the Dagger CLI: %v", cli, err)
	}
	for _, arg := range args {
		if arg == "-W" || strings.HasPrefix(arg, "--workspace") || strings.HasPrefix(arg, "-W=") {
			t.Fatalf("dagger %v names a workspace", args)
		}
	}
	core := func(last ...string) (string, error) {
		argv := append([]string{"core", "container", "from", "--address=golang:1.26-bookworm",
			"with-file", "--path=/usr/local/bin/dagger", "--source=" + cli, "--permissions=493",
			"with-directory", "--path=/view", "--source=" + root,
			"with-workdir", "--path=/view",
			"with-exec", "--args=" + strings.Join(append([]string{"dagger"}, args...), ","), "--experimental-privileged-nesting", "--expect=ANY"}, last...)
		cmd := exec.CommandContext(ctx, cli, argv...)
		for _, kv := range os.Environ() {
			if name, _, _ := strings.Cut(kv, "="); !strings.HasPrefix(name, "GIT_") && name != "DAGGER_WORKSPACE" {
				cmd.Env = append(cmd.Env, kv)
			}
		}
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err != nil {
			return "", fmt.Errorf("%w: %s", err, stderr.String())
		}
		return stdout.String(), nil
	}
	status, err := core("exit-code")
	must(t, err)
	var exit int
	_, err = fmt.Sscanf(strings.TrimSpace(status), "%d", &exit)
	must(t, err)
	output, err := core("combined-output")
	must(t, err)
	return output, exit
}

func enclosingRepository(dir string) string {
	for ; ; dir = filepath.Dir(dir) {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return dir
		}
		if filepath.Dir(dir) == dir {
			return ""
		}
	}
}

func TestRealDaggerCLIViewRepository(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Minute)
	defer cancel()
	project := realCLIWorkspace(t)
	toml, err := os.OpenFile(filepath.Join(project, "dagger.toml"), os.O_APPEND|os.O_WRONLY, 0)
	must(t, err)
	_, err = toml.WriteString("\n[env.flake.modules.go.settings]\ngoflags = \"-count=2\"\n")
	must(t, errors.Join(err, toml.Close()))
	entries, err := os.ReadDir(project)
	must(t, err)
	var paths []string
	for _, entry := range entries {
		paths = append(paths, entry.Name())
	}
	storage := t.TempDir()
	if enclosing := enclosingRepository(storage); enclosing != "" {
		t.Fatalf("view storage %s is inside the Git repository at %s", storage, enclosing)
	}
	build := func(t *testing.T, settings coreadapter.ExecutionSettings) string {
		t.Helper()
		view, err := (isolation.Views{Directory: storage}).CreateFor(ctx, coreadapter.Workspace{Directory: project, Access: coreadapter.ReadWrite}, paths, settings)
		must(t, err)
		t.Cleanup(func() { view.Release(context.WithoutCancel(ctx)) })
		return view.Workspace().Directory
	}
	mason := coreadapter.ExecutionSettings{Mode: agent.SandboxSbx, Dagger: &agent.Dagger{Engine: "tcp://127.0.0.1:1234", Version: "v0.20.5"}}
	listsChecks := checkselect.Links

	t.Run("a view without the repository does not find the project", func(t *testing.T) {
		root := build(t, coreadapter.ExecutionSettings{Mode: agent.SandboxSbx})
		if _, err := os.Lstat(filepath.Join(root, ".git")); err == nil {
			t.Fatal("the control view holds .git")
		}
		if _, err := os.Lstat(filepath.Join(root, "dagger.toml")); err != nil {
			t.Fatalf("the control view lacks the project: %v", err)
		}
		output, exit := viewCLI(ctx, t, root, "check", "-l", "--format=link")
		t.Logf("dagger check -l without the repository: exit %d\n%s", exit, output)
		if rows := listsChecks(output); len(rows) != 0 {
			t.Fatalf("checks %q are listed without the view's repository:\n%s", rows, output)
		}
	})

	root := build(t, mason)
	if _, err := os.Lstat(filepath.Join(root, ".git", "HEAD")); err != nil {
		t.Fatalf("the mason view holds no repository: %v", err)
	}
	if enclosing := enclosingRepository(filepath.Dir(root)); enclosing != "" {
		t.Fatalf("the view is inside the Git repository at %s", enclosing)
	}
	t.Run("dagger check lists the project's checks from the view root", func(t *testing.T) {
		output, exit := viewCLI(ctx, t, root, "check", "-l", "--format=link")
		t.Logf("dagger check -l: exit %d\n%s", exit, output)
		if exit != 0 {
			t.Fatalf("dagger check -l exited %d", exit)
		}
		rows := listsChecks(output)
		for _, want := range []string{"dag+check://go/modules/packages/tests/test", "dag+check://go/modules/packages/generate/stale", "dag+check://fixture/standalone", "dag+check://dang-sdk/generate/stale"} {
			if !slices.Contains(rows, want) {
				t.Fatalf("dagger check -l lists %q, lacking %s:\n%s", rows, want, output)
			}
		}
	})
	t.Run("dagger check accepts the Go check's flags", func(t *testing.T) {
		output, exit := viewCLI(ctx, t, root, "check", "--progress=report", "--go-package=a", "--go-test=TestOne", "--env=flake")
		t.Logf("dagger check --go-package --go-test --env: exit %d\n%s", exit, output)
		if exit != 0 || !strings.Contains(output, "go-test=TestOne") || strings.Contains(output, "TestTwo") {
			t.Fatalf("dagger check with the Go check's flags exited %d:\n%s", exit, output)
		}
	})
	t.Run("dagger generate runs", func(t *testing.T) {
		output, exit := viewCLI(ctx, t, root, "generate", "--progress=report")
		t.Logf("dagger generate: exit %d\n%s", exit, output)
		if exit != 0 {
			t.Fatalf("dagger generate exited %d", exit)
		}
	})
}

func verificationProject(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	must(t, os.CopyFS(root, os.DirFS(filepath.Join("..", "..", "testdata", "verification-fixture"))))
	must(t, os.CopyFS(filepath.Join(root, "modules", "web-driver"), os.DirFS(filepath.Join("..", "..", "modules", "web-driver"))))
	manifest := filepath.Join(root, "dagger.json")
	data, err := os.ReadFile(manifest)
	must(t, err)
	local := strings.ReplaceAll(string(data), "../../modules/web-driver", "modules/web-driver")
	if local == string(data) {
		t.Fatal("the fixture no longer depends on ../../modules/web-driver")
	}
	must(t, os.WriteFile(manifest, []byte(local), 0o600))
	return root
}

var instanceToken = regexp.MustCompile(`code \[ref=e[0-9]+\]: ([0-9a-f]{16})`)

func runInstanceToken(t *testing.T, run *LeverRun) string {
	t.Helper()
	var tokens []string
	for _, name := range run.EvidencePaths() {
		if filepath.Ext(name) != ".yml" {
			continue
		}
		data, err := os.ReadFile(name)
		must(t, err)
		if m := instanceToken.FindSubmatch(data); m != nil {
			tokens = append(tokens, string(m[1]))
		}
	}
	if len(tokens) == 0 {
		t.Fatalf("no snapshot evidence shows an instance token: %q", run.EvidencePaths())
	}
	return tokens[0]
}

func TestRealDaggerCLIVerificationLever(t *testing.T) {
	installNestedDagger(t)
	ctx, cancel := context.WithTimeout(context.Background(), 14*time.Minute)
	defer cancel()
	fixture := verificationProject(t)
	checks := DaggerChecks{}
	base := []string{"verification-fixture"}

	flows, err := checks.LeverFlows(ctx, fixture, base)
	must(t, err)
	for _, want := range []string{"home-page", "add-note"} {
		if !slices.Contains(flows, want) {
			t.Fatalf("the fixture lists %q, lacking %s", flows, want)
		}
	}

	lever := func(runID string, args ...string) *LeverRun {
		t.Helper()
		run, err := checks.RunLever(ctx, fixture, LeverCall{Base: base, Args: args, RunID: runID})
		must(t, err)
		t.Cleanup(func() { run.Close() })
		return run
	}
	first := lever("e2e-first", "verify", "--flow=home-page")
	second := lever("e2e-second", "verify", "--flow=home-page")

	for name, run := range map[string]*LeverRun{"first": first, "second": second} {
		if run.Result.Rejected != "" || len(run.Result.Claims) == 0 || run.Result.Status() != verification.Pass {
			t.Fatalf("%s run: rejected %q, status %s, claims %+v\n%s", name, run.Result.Rejected, run.Result.Status(), run.Result.Claims, run.Diagnostics)
		}
		report, err := os.ReadFile(filepath.Join(run.Dir, verification.ReportFile))
		must(t, err)
		var head struct{ Version int }
		must(t, json.Unmarshal(report, &head))
		if head.Version != verification.ReportVersion {
			t.Fatalf("%s report version %d", name, head.Version)
		}
		for _, claim := range run.Result.Claims {
			if claim.Flow != "home-page" || claim.Detail == "" || len(claim.Evidence) == 0 {
				t.Fatalf("%s claim %+v", name, claim)
			}
		}
		var png, snapshot, text bool
		for _, evidence := range run.Result.Evidence {
			data, err := os.ReadFile(filepath.Join(run.Dir, filepath.FromSlash(evidence)))
			if err != nil || len(data) == 0 {
				t.Fatalf("%s evidence %s: %v", name, evidence, err)
			}
			png = png || bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n"))
			snapshot = snapshot || bytes.Contains(data, []byte("ref=e1]"))
			text = text || strings.HasSuffix(evidence, ".txt")
		}
		if !png || !snapshot || !text {
			t.Fatalf("%s evidence %q lacks a screenshot (%v), a snapshot (%v) or a text log (%v)", name, run.Result.Evidence, png, snapshot, text)
		}
	}
	a, b := runInstanceToken(t, first), runInstanceToken(t, second)
	if a == b {
		t.Fatalf("two run IDs showed the same instance token %s: the app or the browser did not run anew", a)
	}
	t.Logf("instance tokens %s and %s differ", a, b)

	adhoc := lever("e2e-adhoc", "verify", "--steps=goto notes; snapshot")
	if adhoc.Result.Rejected != "" || adhoc.Result.Status() != verification.Pass || len(adhoc.Result.Claims) == 0 {
		t.Fatalf("ad-hoc run: %+v\n%s", adhoc.Result, adhoc.Diagnostics)
	}
	for _, claim := range adhoc.Result.Claims {
		if claim.Flow != "" {
			t.Fatalf("an ad-hoc claim carries the flow %q", claim.Flow)
		}
	}

	_, err = checks.RunLever(ctx, fixture, LeverCall{Base: base, Args: []string{"verify", "--run-id=mine", "--flow=home-page"}, RunID: "e2e-refused"})
	var limited *LeverLimitation
	if !errors.As(err, &limited) {
		t.Fatalf("an argument list that sets the run ID gave %v", err)
	}
}
