package checkreport_test

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/kpenfound/osmia/internal/checkreport"
)

func report(passed int) string {
	var b strings.Builder
	b.WriteString("== TRACE ==  ✘ FAILED\ndagger check --progress=report  23.3s\n! exit code 1\n! dag://?go-test=TestResume&name=test: Go tests in uploads: TestResume failed\n!     resume_test.go:5: boom: want 1 got 2\n\n== CHECKS ==  ✘ 1 failed  ✔ 3 passed\n✘ go/modules/packages/tests/test 18.5s ERROR\n")
	for i := range passed {
		fmt.Fprintf(&b, "    ✔ dag://?check=test&go-test=TestPassing%d 18.4s OK\n", i)
	}
	b.WriteString("        ✔ 2 passed\n\n== RUN LOCALLY ==\ndagger check \"dag://?check=test&go-test=TestResume\"\n")
	return b.String()
}

func TestAFailedRunsReportKeepsItsFailureAndItsRerunCommandHoweverManyChecksPassed(t *testing.T) {
	for _, passed := range []int{3, 5000} {
		got := checkreport.Failures(report(passed), 2000)
		for _, want := range []string{"resume_test.go:5: boom: want 1 got 2", "✘ go/modules/packages/tests/test", `dagger check "dag://?check=test&go-test=TestResume"`} {
			if !strings.Contains(got, want) {
				t.Errorf("with %d passing checks the report lost %q:\n%s", passed, want, got)
			}
		}
		if strings.Contains(got, "TestPassing") || len(got) > 2000 {
			t.Errorf("with %d passing checks the report is %d bytes and lists passing checks:\n%.400s", passed, len(got), got)
		}
	}
	long := checkreport.Failures(strings.Repeat("! a failure line that is long enough to fill the limit\n", 400)+"== RUN LOCALLY ==\ndagger check again\n", 2000)
	if len(long) > 2000 || !strings.HasPrefix(long, "! a failure line") || !strings.HasSuffix(long, "dagger check again") || !strings.Contains(long, "left out") {
		t.Errorf("a report of failures over the limit keeps %d bytes:\n%s", len(long), long)
	}
}

func TestFlakeKeepsNamedFailuresAndDiagnostics(t *testing.T) {
	for _, test := range []struct {
		report string
		want   []string
	}{
		{"! " + strings.Repeat("trace log", 2000) + "\n== CHECKS ==  ✘ 1 failed\n✘ upload 1s ERROR\n  ! TestResume: timed out", []string{"✘ upload", "TestResume: timed out", "left out"}},
		{report(5000), []string{"go/modules/packages/tests/test", "TestResume", "resume_test.go:5: boom: want 1 got 2"}},
		{strings.Repeat("loading workspace\n", 5000) + `CHECKS  ✘ 1 failed  ✔ 1 passed
✘ uploads 2.0s ERROR
  ! nested test failed
  TESTS
    ✘ uploads › TestResume FAIL
          resume_test.go:5: offset mismatch
    ∅ TestSkipped SKIP
          skipped test log
    ✔ 2 passed
✔ TestPassing 1.0s OK

RE-RUN IN CI
  dagger cloud checks rerun --check uploads

RUN LOCALLY
  dagger check uploads`, []string{"✘ uploads", "TestResume", "resume_test.go:5: offset mismatch"}},
		{"✘ first 1s ERROR\n  ! TestFirst: " + strings.Repeat("界", 5000) + "\n✘ second 1s ERROR\n  ! TestSecond: mismatch\n== MORE DETAILS ==\ndagger trace abc", []string{"first", "second", "TestFirst", "TestSecond", "left out"}},
	} {
		got := checkreport.Flake(test.report)
		if len(got) > 4096 || !utf8.ValidString(got) {
			t.Errorf("invalid excerpt of %d bytes", len(got))
		}
		for _, want := range test.want {
			if !strings.Contains(got, want) {
				t.Errorf("missing %q in %q", want, got)
			}
		}
		for _, omit := range []string{"loading workspace", "TestPassing", "✔", "skipped test", "RUN LOCALLY", "RE-RUN IN CI", "dagger check", "dagger cloud", "dagger trace"} {
			if strings.Contains(got, omit) {
				t.Errorf("included %q in %q", omit, got)
			}
		}
	}
}

func TestFlakeKeepsOnlyFailedGoTestsAndTheirDiagnostics(t *testing.T) {
	passing := strings.Repeat("    setup_test.go:8: warmed cache\n", 300)
	log := "=== RUN   TestUpload\n=== RUN   TestUpload/small\n" + passing +
		"=== RUN   TestUpload/resume\n    upload_test.go:42: offset mismatch\n" +
		"=== RUN   TestUpload/large\n" + passing +
		"--- FAIL: TestUpload (0.3s)\n    --- PASS: TestUpload/small (0.1s)\n" +
		"    --- FAIL: TestUpload/resume (0.1s)\n    --- PASS: TestUpload/large (0.1s)\n" +
		"=== RUN   TestList\n" + passing + "--- PASS: TestList (0.1s)"
	for _, report := range []string{
		log,
		"! " + strings.ReplaceAll(log, "\n", "\n! "),
		"✘ contract 1s ERROR\n  go test -v\n  ┃ " + strings.ReplaceAll(log, "\n", "\n  ┃ ") + "\n  ! exit code 1",
	} {
		got := checkreport.Flake(report)
		if strings.HasPrefix(report, "✘") && !strings.Contains(got, "✘ contract") {
			t.Errorf("missing failed check in %.300q", got)
		}
		if !strings.Contains(got, "TestUpload/resume") || !strings.Contains(got, "upload_test.go:42: offset mismatch") {
			t.Errorf("missing failed subtest or assertion in %.300q", got)
		}
		for _, omit := range []string{"/small", "/large", "TestList", "warmed cache", "PASS:"} {
			if strings.Contains(got, omit) {
				t.Errorf("included %q in %.300q", omit, got)
			}
		}
	}
}

func TestFlakeExcludesPassingGoPackages(t *testing.T) {
	var passing strings.Builder
	for i := range 60 {
		fmt.Fprintf(&passing, "ok  \texample/pass%d\t0.012s\nok  \texample/cached%d\t(cached)\n?   \texample/empty%d\t[no test files]\n", i, i, i)
	}
	const failure = "--- FAIL: TestUpload (0.1s)\n"
	const assertion = "    upload_test.go:42: offset mismatch\n"
	log := failure + assertion + "FAIL\nFAIL\texample/upload\t0.101s\n" + passing.String()
	for _, report := range []string{
		log,
		"✘ contract 1s ERROR\n  ┃ " + strings.ReplaceAll(strings.TrimSpace(log), "\n", "\n  ┃ "),
		"=== RUN   TestUpload\n" + assertion + failure + passing.String(),
	} {
		got := checkreport.Flake(report)
		if strings.HasPrefix(report, "✘") && !strings.Contains(got, "✘ contract") {
			t.Errorf("missing failed check in %.300q", got)
		}
		if !strings.Contains(got, "TestUpload") || !strings.Contains(got, "upload_test.go:42: offset mismatch") {
			t.Errorf("missing failed test or assertion in %.300q", got)
		}
		if len(got) > 256 || strings.Contains(got, "example/pass") || strings.Contains(got, "example/cached") || strings.Contains(got, "example/empty") {
			t.Errorf("passing packages in %d bytes of evidence: %.300q", len(got), got)
		}
	}
}

func TestFlakeStopsGoTestDiagnosticsAtPackageBoundaries(t *testing.T) {
	got := checkreport.Flake("--- FAIL: TestRead (0.1s)\n    read_test.go:8: unexpected EOF\n" +
		"FAIL\texample/read\t0.101s\nloading next package\nok  \texample/list\t(cached)\n" +
		"--- FAIL: TestWrite (0.1s)\n    write_test.go:5: short write\n?   \texample/empty\t[no test files]\ncleanup")
	read, write, found := strings.Cut(got, "--- FAIL: TestWrite")
	if !found || !strings.Contains(read, "TestRead") || !strings.Contains(read, "unexpected EOF") || !strings.Contains(write, "short write") {
		t.Errorf("misplaced package diagnostics in %q", got)
	}
	for _, omit := range []string{"loading next package", "example/list", "example/empty", "cleanup"} {
		if strings.Contains(got, omit) {
			t.Errorf("included %q in %q", omit, got)
		}
	}
}

func TestFlakeKeepsATimedOutTestWithoutAFailureEvent(t *testing.T) {
	got := checkreport.Flake("=== RUN   TestQuick\n--- PASS: TestQuick (0.01s)\n" +
		"=== RUN   TestHang\npanic: test timed out after 30s\nFAIL\texample/hang\t30.001s\n" +
		"ok  \texample/list\t(cached)\nFAIL")
	if !strings.Contains(got, "TestHang") || !strings.Contains(got, "panic: test timed out after 30s") || !strings.HasSuffix(got, "\nFAIL") {
		t.Errorf("missing timeout evidence in %q", got)
	}
	if strings.Contains(got, "TestQuick") || strings.Contains(got, "example/list") {
		t.Errorf("included passing output in %q", got)
	}
}

func TestFlakeDistinguishesGoPackageSummariesFromDiagnostics(t *testing.T) {
	const diagnostics = "ok to retry\n? missing input\nok  \tgot\twant\nok  example/list  0.012s"
	for _, prefix := range []string{"", "✘ contract 1s ERROR\n", "--- FAIL: TestRead (0.1s)\n"} {
		got := checkreport.Flake(prefix + diagnostics + "\nok  \texample/pass\t0.012s")
		if got != prefix+diagnostics {
			t.Errorf("unexpected diagnostics in %q", got)
		}
	}
	got := checkreport.Flake("connection lost\nok  \texample/list\t(cached)\n" + strings.Repeat("界", 2000) + "\nend of log")
	if len(got) > 4096 || !utf8.ValidString(got) || !strings.HasPrefix(got, "connection lost") || !strings.HasSuffix(got, "end of log") || !strings.Contains(got, "left out") || strings.Contains(got, "✘") {
		t.Errorf("unexpected fallback excerpt of %d bytes: %.300q", len(got), got)
	}
}

func TestFlakeKeepsParallelTestLogsWithTheirResults(t *testing.T) {
	got := checkreport.Flake(`=== RUN   TestRead
=== PAUSE TestRead
=== RUN   TestWrite
=== PAUSE TestWrite
=== CONT  TestRead
=== CONT  TestWrite
    write_test.go:5: short write
=== NAME  TestRead
    read_test.go:8: unexpected EOF
--- FAIL: TestWrite (0.1s)
--- FAIL: TestRead (0.1s)`)
	write, read, found := strings.Cut(got, "--- FAIL: TestRead")
	if !found || !strings.Contains(write, "TestWrite") || !strings.Contains(write, "short write") || !strings.Contains(read, "unexpected EOF") {
		t.Errorf("misplaced parallel test diagnostics in %q", got)
	}
}

func TestFlakeKeepsDiagnosticsWithTheFailureTheyExplain(t *testing.T) {
	for _, extra := range []string{"", strings.Repeat("界", 5000)} {
		report := "✘ first 1s ERROR\n  ! connection refused " + extra + "\n✘ second 1s ERROR\n" +
			"  TESTS\n    ✘ TestResume FAIL\n      offset mismatch " + extra + "\n    ✘ TestList FAIL"
		got := checkreport.Flake(report)
		if len(got) > 4096 || !utf8.ValidString(got) || (extra != "" && !strings.Contains(got, "left out")) {
			t.Errorf("invalid excerpt of %d bytes: %.300q", len(got), got)
		}
		rest := got
		for _, part := range []string{"✘ first", "connection refused", "✘ second", "TestResume", "offset mismatch", "TestList"} {
			var found bool
			_, rest, found = strings.Cut(rest, part)
			if !found {
				t.Fatalf("missing or misplaced %q in %.300q", part, got)
			}
		}
	}
}

func TestFlakeSharesSpaceAcrossManyFailedTests(t *testing.T) {
	var report strings.Builder
	for i := range 60 {
		fmt.Fprintf(&report, "✘ Test%d FAIL\n  error %d: %s\n", i, i, strings.Repeat("界", 100))
	}
	got := checkreport.Flake(report.String())
	if len(got) > 4096 || !utf8.ValidString(got) || !strings.Contains(got, "left out") {
		t.Fatalf("invalid excerpt of %d bytes: %.300q", len(got), got)
	}
	for i := range 60 {
		if !strings.Contains(got, fmt.Sprintf("Test%d FAIL\n  error %d:", i, i)) {
			t.Fatalf("missing test %d or its error in %q", i, got)
		}
	}
}

func TestFlakeBoundsUnstructuredOutputInBytes(t *testing.T) {
	for _, text := range []string{"", "TRACE connection reset", "✘ connection failed", strings.Repeat("界", 1365) + "x"} {
		if got := checkreport.Flake(text); got != text {
			t.Errorf("%d bytes became %q", len(text), got)
		}
	}
	if got := checkreport.Flake("connection\xff reset"); !utf8.ValidString(got) || !strings.Contains(got, "connection") || !strings.Contains(got, "reset") {
		t.Errorf("malformed log became %q", got)
	}
	for _, text := range []string{strings.Repeat("x", 4097), "timeout: " + strings.Repeat("界", 50000) + "\xffend"} {
		got := checkreport.Flake(text)
		if len(got) > 4096 || !utf8.ValidString(got) || !strings.HasPrefix(got, text[:8]) || !strings.Contains(got, "left out") {
			t.Errorf("excerpt of %d bytes: %q", len(text), got)
		}
	}
}
