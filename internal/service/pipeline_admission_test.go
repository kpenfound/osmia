package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/config"
)

func TestDeferredWorkDoesNotStopTheRemainingPasses(t *testing.T) {
	t.Parallel()
	blocked := func(d admission.Disposition) error {
		return fmt.Errorf("workstream unit: %w", &admission.Blocked{Assessment: admission.Assessment{Disposition: d, Explanation: "waits"}})
	}
	broken := errors.New("the trace cannot be read")
	for _, tc := range []struct {
		name  string
		err   error
		later bool
	}{
		{"unknown", blocked(admission.Unknown), true},
		{"pending", blocked(admission.Pending), true},
		{"several", errors.Join(blocked(admission.Unknown), blocked(admission.Obsolete)), true},
		{"genuine", broken, false},
		{"genuine-among-deferred", errors.Join(blocked(admission.Unknown), broken), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var ran []string
			hook := func(name string, err error) scheduleHook {
				return scheduleHook{name, func(context.Context) error { ran = append(ran, name); return err }}
			}
			p := &pipeline{}
			p.current.Store(&stages{cfg: &config.Config{}, hooks: []scheduleHook{hook("answers", tc.err), hook("masons", nil), hook("dispatch", nil)}})
			err := p.schedule(context.Background())
			want := []string{"answers"}
			if tc.later {
				want = []string{"answers", "masons", "dispatch"}
			}
			if !slices.Equal(ran, want) || (err == nil) != tc.later || !tc.later && !errors.Is(err, broken) {
				t.Fatalf("ran %v with error %v, want %v", ran, err, want)
			}
		})
	}
}
