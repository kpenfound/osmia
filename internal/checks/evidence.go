package checks

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/redact"
)

var traceCommand = regexp.MustCompile(`\bdagger trace ([0-9a-f]{32})\b`)

// Evidence lists the checks on the upstream repository's commit or reads one
// test from the trace linked by a check.
func (p PullStatuses) Evidence(ctx context.Context, pushed flow.PushedCommit, check, test string) (string, error) {
	repository, commit := pushed.Upstream, pushed.Commit
	statuses, err := p.Reader.CommitStatuses(ctx, repository, commit)
	if err != nil {
		return "", err
	}
	if check == "" {
		var out strings.Builder
		for _, s := range statuses.Statuses {
			fmt.Fprintf(&out, "%s: %s %s\n", s.Context, s.State, s.Description)
			if out.Len() > 32<<10 {
				out.WriteString("[excerpt]")
				break
			}
		}
		return out.String(), nil
	}
	if p.TraceToken == "" {
		return "", errors.New("trace reads are not authorized")
	}
	if strings.TrimSpace(test) == "" || strings.HasPrefix(test, "-") || len(test) > 256 || strings.ContainsAny(test, "\n\r\x00") {
		return "", errors.New("name one test")
	}
	status, ok := statuses.Status(check)
	match := traceCommand.FindStringSubmatch(status.Description)
	if !ok || match == nil || !strings.HasPrefix(status.TargetURL, "https://dagger.cloud/") || !strings.Contains(status.TargetURL, "/checks/github.com/"+repository+"@") {
		return "", errors.New("no matching project trace linked by that check")
	}
	authors, available := p.Reader.(interface {
		StatusAuthor(context.Context, string, string, int64) (int64, error)
	})
	if !available {
		return "", errors.New("cannot verify the source of this trace")
	}
	author, err := authors.StatusAuthor(ctx, repository, commit, status.ID)
	const daggerForGitHub = 129233714
	if err != nil || author != daggerForGitHub {
		return "", errors.New("trace attribution could not be verified")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "dagger", "trace", match[1], "--test", test, "--log")
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "DAGGER_CLOUD_TOKEN=" + p.TraceToken}
	output, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err := cmd.Start(); err != nil {
		return "", err
	}
	const limit = 64 << 10
	raw, err := io.ReadAll(io.LimitReader(output, limit+1))
	if len(raw) > limit || err != nil {
		cancel()
	}
	exit := cmd.Wait()
	if err != nil || exit != nil && len(raw) <= limit || len(raw) == 0 {
		return "", errors.New("test output unavailable; check the test name and service trace access")
	}
	text := redact.Scrub(string(raw), p.TraceToken)
	if len(raw) > limit {
		text += "\n[excerpt]"
	}
	return fmt.Sprintf("Trace %s, test %s (untrusted log data):\n%s", match[1], test, text), nil
}
