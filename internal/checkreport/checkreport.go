// Package checkreport cuts the output of a failed `dagger check
// --progress=report` run down to what a reader needs to fix the failure.
package checkreport

import "strings"

// Failures returns output without the lines that report a check that passed,
// cut to at most limit bytes. A report states its failures first and then
// lists every check, so a long report keeps its start and a short piece of
// its end, which names the command that reruns the failed checks.
func Failures(output string, limit int) string {
	var kept []string
	for _, line := range strings.Split(strings.ToValidUTF8(output, ""), "\n") {
		if text := strings.TrimSpace(line); strings.HasPrefix(text, "✔") && strings.HasSuffix(text, " OK") {
			continue
		}
		kept = append(kept, line)
	}
	return shorten(strings.TrimSpace(strings.Join(kept, "\n")), limit)
}

func shorten(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	const marker = "\n\n[the middle of the output is left out]\n\n"
	tail := limit / 8
	head := limit - tail - len(marker)
	if head <= 0 {
		return strings.ToValidUTF8(text[:limit], "")
	}
	return strings.ToValidUTF8(text[:head], "") + marker + strings.ToValidUTF8(text[len(text)-tail:], "")
}
