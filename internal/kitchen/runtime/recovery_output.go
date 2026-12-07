package runtime

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"os"
)

// Recoverer inspects retained native output without launching a task or choosing retry policy.
type Recoverer interface {
	Recover(context.Context, Record, Observer) (Submission, Phase, error)
}

// AttemptProcess returns the current invocation's recorded process, never a previous lead.
func AttemptProcess(record Record) *Process {
	if record.Attempt.Submission.Process != nil {
		return record.Attempt.Submission.Process
	}
	for _, e := range record.Events {
		if e.Attempt == record.Attempt.ID && e.Observation.Process != nil {
			p := *e.Observation.Process
			return &p
		}
	}
	return nil
}

// RecoveryObserver retains immutable observations when output is reread after a crash.
func RecoveryObserver(record Record, observer Observer) Observer {
	seen := map[string]bool{}
	for _, e := range record.Events {
		if e.Attempt == record.Attempt.ID {
			seen[e.Observation.ID] = true
		}
	}
	return func(o Observation) error {
		if seen[o.ID] {
			return nil
		}
		if err := observer(o); err != nil {
			return err
		}
		seen[o.ID] = true
		return nil
	}
}

// ReadRecoveryOutput consumes complete JSONL frames and keeps an active process's partial tail local.
func ReadRecoveryOutput(ctx context.Context, process Process, consume func([]byte, int) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	file, err := os.Open(process.Stdout)
	if err != nil {
		return err
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 32768), 8<<20)
	scanner.Split(func(data []byte, final bool) (int, []byte, error) {
		if n := bytes.IndexByte(data, '\n'); n >= 0 {
			return n + 1, data[:n], nil
		}
		if final && len(bytes.TrimSpace(data)) > 0 {
			if Inspect(process) == Owned {
				return len(data), nil, nil
			}
			return 0, nil, errors.New("retained CLI output ends in an incomplete frame")
		}
		return 0, nil, nil
	})
	line := 0
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return err
		}
		line++
		if err := consume(scanner.Bytes(), line); err != nil {
			return err
		}
	}
	return scanner.Err()
}
