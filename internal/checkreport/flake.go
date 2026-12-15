package checkreport

import (
	"regexp"
	"slices"
	"strings"
)

type failure struct {
	name string
	log  strings.Builder
}

// Flake extracts up to 4 KiB of failure evidence from one failed invocation.
// Each failed check or test keeps its diagnostics under its name.
func Flake(output string) string {
	var trace, fallback failure
	checks := []*failure{&trace}
	section := &fallback
lines:
	for line := range strings.SplitSeq(strings.TrimSpace(strings.ToValidUTF8(output, "\uFFFD")), "\n") {
		text := strings.TrimSpace(line)
		heading, _, _ := strings.Cut(text, "  ")
		switch strings.Trim(heading, "= ") {
		case "RUN LOCALLY", "RE-RUN IN CI", "REGENERATE", "MORE DETAILS":
			break lines
		case "CHECKS", "TESTS", "TRACE":
			section = &fallback
			continue
		}
		first, _, _ := strings.Cut(text, " ")
		switch {
		case first == "✔", first == "∅", first == "◐", first == "?" && strings.HasSuffix(text, " NOT REPORTED"):
			section = &fallback
			continue
		case first == "✘" && strings.HasSuffix(text, " failed"):
			section = &fallback
		case first == "✘":
			section = &failure{name: line}
			checks = append(checks, section)
			continue
		case section == &fallback && (first == "!" || first == "FAIL:"):
			section = &trace
		}
		section.log.WriteString(line)
		section.log.WriteByte('\n')
	}

	if len(checks) == 1 && trace.log.Len() == 0 {
		checks[0] = &fallback
	}
	var failures []*failure
	for _, check := range checks {
		failures = append(failures, check.testFailures()...)
	}
	return excerpt(failures)
}

var goTestEvent = regexp.MustCompile(`^(=== (?:RUN|NAME|CONT|PAUSE)|--- (?:FAIL|PASS|SKIP):)\s+(\S+)`)
var goPackageSummary = regexp.MustCompile(`^(?:(?:ok *|FAIL)\t\S+\t[0-9]+(?:\.[0-9]+)?s|ok *\t\S+\t\(cached\)|\? *\t\S+\t\[no test files\])\s*$`)

func (check *failure) testFailures() []*failure {
	log := check.log.String()
	hasResults := strings.Contains(log, "--- ")
	if !hasResults && !strings.Contains(log, "\t") {
		return []*failure{check}
	}
	running := make(map[string]*failure)
	var failed []*failure
	other := &failure{name: check.name}
	fallback := []*failure{other}
	current := other
	for line := range strings.Lines(log) {
		text := strings.TrimLeft(line, " \t┃!")
		if goPackageSummary.MatchString(text) {
			if strings.HasPrefix(text, "FAIL") {
				current.log.WriteString(line)
			}
			if len(failed) == 0 && current != other {
				other = new(failure)
				fallback = append(fallback, current, other)
			}
			clear(running)
			current = other
			continue
		}
		var event []string
		if hasResults {
			event = goTestEvent.FindStringSubmatch(text)
		}
		if event == nil {
			current.log.WriteString(line)
			continue
		}
		name := event[2]
		switch event[1] {
		case "=== RUN", "=== CONT", "=== NAME":
			if running[name] == nil {
				running[name] = &failure{name: strings.TrimSuffix(line, "\n")}
			}
			current = running[name]
		case "=== PAUSE":
			current = other
		case "--- PASS:", "--- SKIP:":
			delete(running, name)
			current = other
		case "--- FAIL:":
			current = running[name]
			if current == nil {
				current = new(failure)
			}
			current.name = strings.TrimSuffix(line, "\n")
			failed = append(failed, current)
			delete(running, name)
		}
	}
	if len(failed) == 0 {
		if current != other {
			fallback = append(fallback, current)
		}
		return fallback
	}
	if check.name == "" {
		return failed
	}
	return append([]*failure{{name: check.name}}, failed...)
}

const flakeLimit = 4096

func logBudget(failures []*failure, limit int) int {
	remaining := limit + 1
	var sizes []int
	for _, f := range failures {
		if f.name != "" {
			remaining -= len(f.name) + 1
		}
		if f.log.Len() > 0 {
			sizes = append(sizes, f.log.Len())
		}
	}
	slices.Sort(sizes)
	for i, size := range sizes {
		share := remaining / (len(sizes) - i)
		if size > share {
			return share
		}
		remaining -= size
	}
	return limit + 1
}

func excerpt(failures []*failure) string {
	const notice = "[details left out]"
	share := logBudget(failures, flakeLimit)
	sharedNotice := share < 64
	if sharedNotice {
		share = max(0, logBudget(failures, flakeLimit-len(notice)-1))
	}
	var out strings.Builder
	for _, f := range failures {
		if f.name != "" {
			out.WriteString(f.name)
			out.WriteByte('\n')
		}
		if share == 0 {
			continue
		}
		log := f.log.String()
		if sharedNotice && len(log) > share {
			out.WriteString(strings.ToValidUTF8(log[:share-1], ""))
			out.WriteByte('\n')
		} else {
			out.WriteString(shorten(log, share))
		}
	}
	if sharedNotice {
		out.WriteString(notice)
	}
	return shorten(strings.TrimSpace(out.String()), flakeLimit)
}
