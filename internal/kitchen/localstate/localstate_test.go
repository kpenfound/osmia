package localstate

import (
	"os"
	"syscall"
	"testing"
)

func TestOwnershipReleaseDoesNotWaitForInheritedDescriptor(t *testing.T) {
	directory := t.TempDir()
	file, err := TryOpen(directory, "invocation")
	if err != nil {
		t.Fatal(err)
	}
	inherited, err := syscall.Dup(int(file.lock.Fd()))
	if err != nil {
		file.Close()
		t.Fatal(err)
	}
	copy := os.NewFile(uintptr(inherited), "inherited-before-exec")
	defer copy.Close()
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	next, err := TryOpen(directory, "invocation")
	if err != nil {
		t.Fatalf("closed owner left an inherited descriptor holding dispatch: %v", err)
	}
	next.Close()
}
