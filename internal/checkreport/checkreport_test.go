package checkreport_test

import (
	"fmt"
	"strings"
	"testing"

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
