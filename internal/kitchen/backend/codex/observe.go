package codex

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/kpenfound/osmia/internal/kitchen/localstate"
	kr "github.com/kpenfound/osmia/internal/kitchen/runtime"
	"github.com/kpenfound/osmia/internal/kitchen/state"
)

type cliEvent struct {
	Type     string          `json:"type"`
	ThreadID string          `json:"thread_id"`
	Message  string          `json:"message"`
	Error    *cliError       `json:"error"`
	Item     json.RawMessage `json:"item"`
}

type cliError struct {
	Message string `json:"message"`
}

type stream struct {
	expected string
	session  string
	started  bool
	ended    bool
	limited  bool
	line     int
	observer kr.Observer
	seen     map[string]bool
}

func watch(child *kr.Child, expected string, observer kr.Observer, ready chan<- kr.Submission) {
	lock, lockErr := localstate.TryOpen(filepath.Dir(child.Process.Stdout), "codex-observe:"+child.Process.Stdout)
	if lockErr != nil {
		ready <- kr.Submission{Acceptance: kr.Unknown, Evidence: "Existing output observer owns reconciliation", Process: &child.Process}
		_ = child.Wait()
		return
	}
	defer lock.Close()
	waited := make(chan error, 1)
	go func() { waited <- child.Wait() }()
	s := stream{expected: expected, observer: observer, seen: map[string]bool{}}
	result := kr.Submission{Acceptance: kr.Unknown, Evidence: "CLI submission requires reconciliation of retained output", Process: &child.Process}
	acknowledged := false
	ack := func() {
		if !acknowledged {
			result.NativeSession = s.session
			ready <- result
			acknowledged = true
		}
	}
	emit := func(o kr.Observation) error {
		if o.At.IsZero() {
			o.At = time.Now().UTC()
		}
		return observer(o)
	}
	failure := emit(child.Started())
	file, err := os.Open(child.Process.Stdout)
	if err != nil {
		failure = errors.Join(failure, err)
	}
	if file != nil {
		defer file.Close()
	}
	if failure == nil {
		failure = emit(kr.Observation{ID: "cost-coverage", Kind: kr.Spend, Cost: unavailableCost(time.Now().UTC())})
	}
	if failure != nil {
		ack()
	}
	var pending []byte
	buffer := make([]byte, 32768)
	read := func(final bool) error {
		for {
			n, err := file.Read(buffer)
			pending = append(pending, buffer[:n]...)
			for {
				end := bytes.IndexByte(pending, '\n')
				if end < 0 {
					break
				}
				if err := s.consume(pending[:end]); err != nil {
					return err
				}
				pending = pending[end+1:]
				if s.started {
					result.Acceptance, result.Evidence = kr.Accepted, "CLI turn.started observed in the intended native thread"
					ack()
				}
			}
			if len(pending) > 8*1024*1024 {
				return errors.New("CLI event exceeds the observation limit; raw output retained")
			}
			if errors.Is(err, io.EOF) {
				if final && len(bytes.TrimSpace(pending)) != 0 {
					return errors.New("CLI output ended with an incomplete event; raw output retained")
				}
				return nil
			}
			if err != nil {
				return err
			}
		}
	}
	tick := time.NewTicker(15 * time.Millisecond)
	defer tick.Stop()
	var exitErr error
	for {
		final := false
		select {
		case exitErr = <-waited:
			final = true
		case <-tick.C:
		}
		if failure == nil {
			failure = read(final)
			if failure != nil {
				result.Acceptance, result.Evidence = kr.Unknown, "CLI observation failed; retained process/session/output require reconciliation"
				_ = emit(kr.Observation{ID: "observation-failed", Kind: kr.ExecutionUncertain, Error: failure.Error()})
				ack()
			}
		}
		if final {
			break
		}
	}
	if !s.ended || failure != nil {
		_ = emit(kr.Observation{ID: "missing-turn-end", Kind: kr.ExecutionUncertain, Error: "no reliable CLI turn end observed; process exit does not authorize replay"})
	}
	_ = emit(kr.Observation{ID: "process-exit", Kind: kr.ProcessExited, Error: processExit(exitErr), Process: &child.Process})
	ack()
}

func unavailableCost(at time.Time) *state.Cost {
	return &state.Cost{Coverage: state.Unavailable, Helpers: "unavailable: native helpers and shell-launched CLI helpers are not fully attributable", Source: state.Provenance{Source: "codex-exec-json: token usage is not dollar cost", ObservedAt: at}}
}

func (s *stream) consume(line []byte) error {
	s.line++
	if len(bytes.TrimSpace(line)) == 0 {
		return nil
	}
	var event cliEvent
	if err := json.Unmarshal(line, &event); err != nil || event.Type == "" {
		return errors.New("invalid CLI JSONL event; raw output retained")
	}
	at := time.Now().UTC()
	id := "jsonl-" + strconv.Itoa(s.line)
	emit := func(kind state.ObservationKind, text, problem string) error {
		return s.observer(kr.Observation{ID: id, At: at, Kind: kind, Text: text, Error: problem})
	}
	switch event.Type {
	case "thread.started":
		if s.session != "" || !sessionID.MatchString(event.ThreadID) || (s.expected != "" && !strings.EqualFold(event.ThreadID, s.expected)) {
			return errors.New("CLI thread identity differs from the intended native conversation")
		}
		s.session = event.ThreadID
		return s.observer(kr.Observation{ID: id, At: at, Kind: "native-session", NativeSession: s.session})
	case "turn.started":
		if s.session == "" || s.started {
			return errors.New("CLI turn start lacks an unambiguous native thread")
		}
		if err := emit(state.TurnStarted, "", ""); err != nil {
			return err
		}
		s.started = true
		return nil
	case "turn.completed", "turn.failed":
		if !s.started || s.ended {
			return errors.New("CLI turn end lacks an unambiguous observed start")
		}
		problem := ""
		if event.Error != nil {
			problem = event.Error.Message
		}
		if err := s.limit(id, at, problem); err != nil {
			return err
		}
		if err := emit(state.TurnEnded, "", problem); err != nil {
			return err
		}
		s.ended = true
		return nil
	case "item.completed":
		var item struct {
			ID      string `json:"id"`
			Type    string `json:"type"`
			Text    string `json:"text"`
			Message string `json:"message"`
		}
		if json.Unmarshal(event.Item, &item) != nil || item.ID == "" || item.Type == "" {
			return errors.New("invalid completed CLI item")
		}
		if s.seen[item.ID] {
			return nil
		}
		if item.Type == "agent_message" && strings.TrimSpace(item.Text) != "" {
			if !s.started || s.ended {
				return errors.New("CLI narration is outside the observed turn")
			}
			if err := emit(kr.Narration, item.Text, ""); err != nil {
				return err
			}
		} else {
			if err := emit("codex-item", string(event.Item), item.Message); err != nil {
				return err
			}
			if item.Type == "error" {
				if err := s.limit(id, at, item.Message); err != nil {
					return err
				}
			}
		}
		s.seen[item.ID] = true
		return nil
	case "error":
		if err := s.limit(id, at, event.Message); err != nil {
			return err
		}
		return emit("cli-error", "", event.Message)
	default:
		return emit("codex-event", string(line), "")
	}
}

func (s *stream) limit(id string, at time.Time, message string) error {
	if s.limited {
		return nil
	}
	lower := strings.ToLower(message)
	for _, marker := range []string{"you've hit your usage limit", "usage limit reached", "usage_limit_reached", "rate limit reached", "rate_limit_exceeded"} {
		if strings.Contains(lower, marker) {
			if err := s.observer(kr.Observation{ID: fmt.Sprintf("%s-limit", id), At: at, Kind: state.ProviderLimited, Error: message}); err != nil {
				return err
			}
			s.limited = true
			return nil
		}
	}
	return nil
}
