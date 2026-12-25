package checks

import (
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/kpenfound/osmia/internal/redact"
)

const (
	logLimit   = 64 << 10
	logMargin  = 64 << 10
	logWindow  = 512 << 10
	logMaxRead = 128 << 20
)

func readLogTail(body io.Reader) (tail []byte, cut bool, err error) {
	held := make([]byte, 0, 2*logWindow)
	total := 0
	for {
		if len(held) == cap(held) {
			held = held[:copy(held, held[len(held)-logWindow:])]
		}
		n, err := body.Read(held[len(held):cap(held)])
		held, total = held[:len(held)+n], total+n
		if total > logMaxRead {
			return nil, false, fmt.Errorf("the log is over %d MiB, so its end was not reached", logMaxRead>>20)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, false, errors.New("the connection failed before the end of the log")
		}
	}
	tail = held[max(0, len(held)-logWindow):]
	return tail, total > len(tail), nil
}

func logExcerpt(tail []byte, cut bool, token string) (string, bool) {
	text := redact.Scrub(plainLog(string(tail)), token)
	if cut {
		start := strings.IndexByte(text, '\n') + 1
		if start == 0 || start > logMargin {
			start = min(logMargin, len(text))
		}
		text = text[start:]
	}
	if len(text) > logLimit {
		text, cut = text[len(text)-logLimit:], true
	}
	for text != "" && !utf8.RuneStart(text[0]) {
		text = text[1:]
	}
	return text, cut
}

var (
	lineEnds         = regexp.MustCompile(`\r+\n?`)
	terminalControls = regexp.MustCompile(`(?:` + strings.Join([]string{
		`\n[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:.]+Z [0-9a-f]{2}[EO]\+`,
		`(?:\x1b\]|\x{9d})[^\x07\x1b\x{9c}\n]*(?:\x07|\x1b\\|\x{9c})`,
		`(?:\x1b\[|\x{9b})[0-?]*[ -/]*[@-~]`,
		`\x1b(?:[ -/]+[0-~]|[78=>DEHMNOZc\\\[\]])`,
		`[\x00-\x08\x0b-\x1f\x7f-\x{9f}]`,
	}, "|") + `)+`)
	opensSecret, endsToken = secretsAtAnEdge()
)

func secretsAtAnEdge() (opens, ends []*regexp.Regexp) {
	for i, rule := range redact.ShapedRules {
		opens = append(opens, regexp.MustCompile(`^(?:`+rule.Re.String()+`)`))
		if i < redact.TokenRules {
			ends = append(ends, regexp.MustCompile(`(?:`+rule.Re.String()+`)$`))
		}
	}
	return opens, ends
}

func plainLog(raw string) string {
	raw = lineEnds.ReplaceAllString(strings.ToValidUTF8(raw, "\uFFFD"), "\n")
	var text strings.Builder
	var joints []int
	last := 0
	for _, control := range terminalControls.FindAllStringIndex(raw, -1) {
		text.WriteString(raw[last:control[0]])
		joints = append(joints, text.Len())
		last = control[1]
	}
	text.WriteString(raw[last:])
	joined := text.String()

	var out strings.Builder
	last = 0
	for _, joint := range joints {
		if joiningHidesASecret(joined, joint) {
			out.WriteString(joined[last:joint] + " ")
			last = joint
		}
	}
	return out.String() + joined[last:]
}

func joiningHidesASecret(text string, joint int) bool {
	const reach = 1 << 10
	if joint == 0 || joint == len(text) || !wordByte(text[joint-1]) || !wordByte(text[joint]) {
		return false
	}
	after := text[joint:min(len(text), joint+reach)]
	for _, rule := range opensSecret {
		if rule.MatchString(after) {
			return true
		}
	}
	before := text[max(0, joint-reach):joint]
	for i, rule := range endsToken {
		if match := rule.FindStringIndex(before); match != nil && !opensSecret[i].MatchString(before[match[0]:]+after) {
			return true
		}
	}
	return false
}

func wordByte(b byte) bool {
	return b == '_' || '0' <= b && b <= '9' || 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z'
}
