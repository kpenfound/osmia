package runtime

import (
	"errors"
)

func identify(pid int) (ProcessIdentity, int, error) {
	return ProcessIdentity{}, 0, errors.New("process incarnation inspection is unavailable on this platform; retain local state for repair")
}

func interrupt(process Process) error {
	return errors.New("verified interruption is unavailable on this platform; no PID-only signal was sent")
}

func processCapability() error {
	return errors.New("verified process control is unavailable on this platform; no chef was launched")
}
