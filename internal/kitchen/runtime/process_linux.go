package runtime

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

func identify(pid int) (ProcessIdentity, int, error) {
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return ProcessIdentity{}, 0, err
	}
	stat, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return ProcessIdentity{}, 0, err
	}
	end := strings.LastIndexByte(string(stat), ')')
	if end < 0 {
		return ProcessIdentity{}, 0, errors.New("process identity is uninspectable")
	}
	fields := strings.Fields(string(stat[end+1:]))
	if len(fields) < 20 {
		return ProcessIdentity{}, 0, errors.New("process identity is incomplete")
	}
	if fields[0] == "Z" || fields[0] == "X" {
		return ProcessIdentity{}, 0, os.ErrNotExist
	}
	parent, err := strconv.Atoi(fields[1])
	if err != nil {
		return ProcessIdentity{}, 0, err
	}
	return ProcessIdentity{PID: pid, Boot: strings.TrimSpace(string(boot)), Started: fields[19]}, parent, nil
}

func interrupt(process Process) error {
	fd, err := unix.PidfdOpen(process.Identity.PID, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	if Inspect(process) != Owned {
		return errors.New("recorded process incarnation is not owned")
	}
	return unix.PidfdSendSignal(fd, unix.SIGINT, nil, 0)
}

func processCapability() error {
	if _, _, err := identify(os.Getpid()); err != nil {
		return err
	}
	fd, err := unix.PidfdOpen(os.Getpid(), 0)
	if err != nil {
		return errors.New("kernel process handles unavailable; repair process ownership support before launch")
	}
	defer unix.Close(fd)
	if err := unix.PidfdSendSignal(fd, 0, nil, 0); err != nil {
		return errors.New("kernel process signalling unavailable; repair process ownership support before launch")
	}
	return nil
}
