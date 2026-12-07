package claude

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/kpenfound/osmia/internal/kitchen/localstate"
	kr "github.com/kpenfound/osmia/internal/kitchen/runtime"
	"github.com/kpenfound/osmia/internal/kitchen/state"
)

type costLedger struct{ Total *float64 }

type response struct {
	submission kr.Submission
	err        error
}

type frame struct {
	Type    string  `json:"type"`
	Subtype string  `json:"subtype"`
	Session string  `json:"session_id"`
	UUID    string  `json:"uuid"`
	Replay  bool    `json:"isReplay"`
	Parent  *string `json:"parent_tool_use_id"`
	Agent   string  `json:"agent_id"`
	Model   string  `json:"model"`
	Message struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
		Model   string          `json:"model"`
	} `json:"message"`
	Error          string   `json:"error"`
	Errors         []string `json:"errors"`
	Result         string   `json:"result"`
	IsError        *bool    `json:"is_error"`
	APIError       int      `json:"api_error_status"`
	UserMessage    string   `json:"user_message_uuid"`
	Total          *float64 `json:"total_cost_usd"`
	StartupFailure string   `json:"startup_failure_reason"`
	RateLimit      struct {
		Status string   `json:"status"`
		Resets *float64 `json:"resetsAt"`
	} `json:"rate_limit_info"`
}

type stream struct {
	in       invocation
	observer kr.Observer
	ready    chan<- response
	answered bool
	accepted bool
	ended    bool
	sawText  bool
	baseline *float64
	costFile *localstate.File
}

func (s *stream) answer(acceptance kr.Acceptance, evidence string, err error) {
	if s.answered {
		return
	}
	s.answered = true
	s.ready <- response{kr.Submission{Acceptance: acceptance, Evidence: evidence, NativeSession: s.in.Input.Session, Process: s.in.Process}, err}
}

func (s *stream) emit(id string, kind state.ObservationKind, text, detail string) error {
	return s.observer(kr.Observation{ID: id, At: time.Now().UTC(), Kind: kind, Text: text, Error: detail, NativeSession: s.in.Input.Session})
}

func (b *Backend) follow(child *kr.Child, in invocation, baseline *float64, costFile *localstate.File, observer kr.Observer, ready chan<- response) {
	s := stream{in: in, baseline: baseline, costFile: costFile, observer: observer, ready: ready}
	exit := make(chan error, 1)
	go func() { exit <- child.Wait() }()
	output, err := os.Open(child.Process.Stdout)
	if err != nil {
		s.answer(kr.Unknown, "Claude output cannot be read; reconcile native state before retrying", err)
		<-exit
		costFile.Close()
		return
	}
	defer output.Close()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	var pending []byte
	buf := make([]byte, 32768)
	line := 0
	var parseErr error
	var exitErr error
	exited := false
	for {
		n, readErr := output.Read(buf)
		if n > 0 && parseErr == nil {
			pending = append(pending, buf[:n]...)
			for {
				at := bytes.IndexByte(pending, '\n')
				if at < 0 {
					break
				}
				line++
				parseErr = s.consume(pending[:at], "line-"+strconv.Itoa(line))
				pending = pending[at+1:]
				if parseErr != nil {
					break
				}
			}
			if len(pending) > 8*1024*1024 {
				parseErr = errors.New("the Claude output frame exceeds 8 MiB; raw output retained")
			}
		}
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			parseErr = readErr
		}
		if parseErr != nil {
			s.answer(kr.Unknown, "Claude output or observation persistence failed; reconcile retained output before retrying", parseErr)
		}
		if n > 0 {
			continue
		}
		if exited {
			break
		}
		select {
		case exitErr = <-exit:
			exited = true
		case <-ticker.C:
		}
	}
	if len(bytes.TrimSpace(pending)) > 0 && parseErr == nil {
		parseErr = errors.New("the Claude output ended with an incomplete frame")
	}
	if !s.ended {
		parseErr = errors.Join(parseErr, s.cost("unavailable-cost", nil))
	}
	costFile.Close()
	detail := ""
	if exitErr != nil {
		detail = exitErr.Error()
	}
	if err := s.emit("process-exit", kr.ProcessExited, "", detail); err != nil {
		parseErr = errors.Join(parseErr, err)
	}
	if !s.ended || parseErr != nil {
		detail = "Claude process ended without a fully observed turn; inspect retained output and native session"
		if parseErr != nil {
			detail = parseErr.Error()
		}
		_ = s.emit("execution-uncertain", kr.ExecutionUncertain, "", detail)
	}
	s.answer(kr.Unknown, "Claude exited without proving submission to the intended conversation; no replay or replacement is authorized", errors.Join(exitErr, parseErr))
}

func (s *stream) consume(data []byte, id string) error {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	var f frame
	if err := json.Unmarshal(data, &f); err != nil {
		return errors.New("the Claude CLI emitted invalid stream JSON; inspect retained raw output")
	}
	if f.Type == "" {
		return errors.New("the Claude stream frame has no type")
	}
	if f.Session != "" && f.Session != s.in.Input.Session {
		return errors.New("the Claude output names another native session; reconcile before submitting again")
	}
	if f.Parent != nil || f.Agent != "" {
		return nil
	}
	switch f.Type {
	case "user":
		if !f.Replay || f.Session != s.in.Input.Session || f.UUID != s.in.Input.UUID || f.Message.Role != "user" ||
			!sameText(f.Message.Content, s.in.Input.Message.Content) {
			return nil
		}
		return s.accept(id)
	case "system":
		if f.Subtype == "init" && f.Session == s.in.Input.Session {
			return s.observer(kr.Observation{ID: id, At: time.Now().UTC(), Kind: "session-observed", NativeSession: f.Session, Model: f.Model})
		}
	case "assistant":
		if f.Session == "" {
			return errors.New("the Claude assistant frame lacks native session identity")
		}
		if f.Error == "rate_limit" {
			if err := s.emit(id+"-limit", state.ProviderLimited, "", f.Error); err != nil {
				return err
			}
		}
		var blocks []struct {
			Type string `json:"type"`
			Text string `json:"text"`
			Name string `json:"name"`
		}
		if err := json.Unmarshal(f.Message.Content, &blocks); err != nil {
			return errors.New("the Claude assistant content is not a block array")
		}
		for i, block := range blocks {
			key := fmt.Sprintf("%s-%d", id, i)
			switch block.Type {
			case "text":
				if strings.TrimSpace(block.Text) == "" {
					continue
				}
				s.sawText = true
				if err := s.observer(kr.Observation{ID: key, At: time.Now().UTC(), Kind: kr.Narration, Text: block.Text, Error: f.Error, NativeSession: f.Session, Model: f.Message.Model}); err != nil {
					return err
				}
			case "tool_use":
				if err := s.emit(key, "tool-use", block.Name, ""); err != nil {
					return err
				}
			}
		}
		if f.Error != "" {
			return s.emit(id+"-error", "cli-error", "", f.Error)
		}
	case "rate_limit_event":
		if f.Session == "" || f.RateLimit.Status != "rejected" {
			return nil
		}
		o := kr.Observation{ID: id, At: time.Now().UTC(), Kind: state.ProviderLimited, NativeSession: f.Session, Error: "Claude rate limit rejected"}
		if reset := f.RateLimit.Resets; reset != nil && !math.IsNaN(*reset) && !math.IsInf(*reset, 0) && *reset > 0 && *reset < 253402300800 {
			at := time.Unix(int64(*reset), 0).UTC()
			if at.After(o.At) {
				o.ProviderReset = &at
			}
		}
		return s.observer(o)
	case "result":
		if f.Session == "" || f.IsError == nil || (f.Subtype != "success" && !strings.HasPrefix(f.Subtype, "error_")) {
			return errors.New("the Claude result lacks supported turn-end fields")
		}
		if f.UserMessage == s.in.Input.UUID && !s.accepted {
			if err := s.accept(id + "-submission"); err != nil {
				return err
			}
		}
		if f.APIError == 429 {
			if err := s.emit(id+"-limit", state.ProviderLimited, "", "Claude result reports HTTP 429"); err != nil {
				return err
			}
		}
		if !s.sawText && strings.TrimSpace(f.Result) != "" {
			if err := s.emit(id+"-text", kr.Narration, f.Result, ""); err != nil {
				return err
			}
		}
		total := f.Total
		if !s.accepted || f.StartupFailure != "" {
			total = nil
		}
		if err := s.cost(id+"-cost", total); err != nil {
			return err
		}
		detail := strings.Join(f.Errors, "\n")
		if *f.IsError && detail == "" {
			detail = f.Result
			if detail == "" {
				detail = f.Subtype
			}
		}
		if err := s.emit(id, state.TurnEnded, "", detail); err != nil {
			return err
		}
		s.ended = true
	}
	return nil
}

func sameText(content json.RawMessage, expected string) bool {
	var text string
	if json.Unmarshal(content, &text) == nil {
		return text == expected
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(content, &blocks) != nil {
		return false
	}
	var combined strings.Builder
	for _, block := range blocks {
		if block.Type != "text" {
			return false
		}
		combined.WriteString(block.Text)
	}
	return combined.String() == expected
}

func (s *stream) accept(id string) error {
	if s.accepted {
		return nil
	}
	if err := s.emit(id, state.TurnStarted, "", ""); err != nil {
		return err
	}
	s.accepted = true
	s.answer(kr.Accepted, "Claude acknowledged the exact user message in the intended native session", nil)
	return nil
}

func (s *stream) cost(id string, total *float64) error {
	at := time.Now().UTC()
	cost := state.Cost{Coverage: state.Unavailable, Helpers: "CLI query pipeline only; external CLI helpers and auxiliary calls unavailable", Source: state.Provenance{Source: "claude-stream-json total_cost_usd cumulative estimate", ObservedAt: at}}
	if total != nil && *total >= 0 && !math.IsNaN(*total) && !math.IsInf(*total, 0) {
		if s.baseline != nil && *total >= *s.baseline {
			delta := *total - *s.baseline
			cost.USD, cost.Coverage = &delta, state.Approximate
		}
		retained := total
		if s.baseline != nil && *total < *s.baseline {
			retained = nil
		}
		if err := s.costFile.Save(costLedger{Total: retained}); err != nil {
			return err
		}
		s.baseline = total
	}
	return s.observer(kr.Observation{ID: id, At: at, Kind: kr.Spend, NativeSession: s.in.Input.Session, Cost: &cost})
}
