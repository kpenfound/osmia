package runtime

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/kpenfound/osmia/internal/kitchen/localstate"
)

// ProcessIdentity identifies a process incarnation rather than a reusable PID.
type ProcessIdentity struct {
	PID     int
	Boot    string
	Started string
}

// Process records a directly launched or verified child process and its purpose.
// Apps are tracked independently from a chef turn; unknown helpers remain unaccounted for.
type Process struct {
	Identity ProcessIdentity
	Parent   *ProcessIdentity
	Kind     string
	Stdout   string
	Stderr   string
}

// Presence distinguishes verified ownership, absence, reuse and inspection failure.
type Presence string

const (
	// Owned proves the recorded process incarnation is still present.
	Owned Presence = "owned"
	// Gone records absence or an exited zombie, never a turn-completion verdict.
	Gone Presence = "gone"
	// Reused refuses an unrelated process occupying the recorded PID.
	Reused Presence = "reused"
	// Uninspectable prevents cleanup and blind interruption.
	Uninspectable Presence = "uninspectable"
)

// Child is an ordinary local process with durable file-backed output.
// Wait reaps this client's child; after restart use Inspect and native-session reconciliation.
type Child struct {
	Process Process
	command *exec.Cmd
}

// StartProcess starts an ordinary unsandboxed command in a separate session with durable output paths.
// Cancellation of the caller's context after launch does not stop already active work.
// Once Start succeeds, an identity-capture failure returns Unknown and leaves the process for reconciliation.
func StartProcess(command *exec.Cmd, outputDirectory string) (*Child, Submission, error) {
	noStart := func(err error) (*Child, Submission, error) {
		return nil, Submission{Acceptance: NotStarted, Evidence: "process creation was not attempted or the OS rejected exec"}, err
	}
	if err := ProcessCapability(); err != nil {
		return noStart(err)
	}
	if command == nil {
		return noStart(errors.New("process command unavailable"))
	}
	if err := localstate.Direct(outputDirectory); err != nil {
		return noStart(err)
	}
	if err := os.MkdirAll(outputDirectory, 0700); err != nil {
		return noStart(err)
	}
	name, err := localstate.Name()
	if err != nil {
		return noStart(err)
	}
	stdout := filepath.Join(outputDirectory, name+".stdout")
	stderr := filepath.Join(outputDirectory, name+".stderr")
	out, err := os.OpenFile(stdout, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return noStart(err)
	}
	defer out.Close()
	eout, err := os.OpenFile(stderr, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return noStart(err)
	}
	defer eout.Close()
	command.Stdout = out
	command.Stderr = eout
	if command.SysProcAttr == nil {
		command.SysProcAttr = &syscall.SysProcAttr{}
	}
	command.SysProcAttr.Setsid = true
	command.SysProcAttr.Setpgid = false
	command.SysProcAttr.Foreground = false
	command.Cancel = nil
	command.WaitDelay = 0
	if err := command.Start(); err != nil {
		return noStart(err)
	}
	child := &Child{command: command, Process: Process{Identity: ProcessIdentity{PID: command.Process.Pid}, Kind: "lead", Stdout: stdout, Stderr: stderr}}
	identity, _, err := identify(command.Process.Pid)
	if err != nil {
		return child, Submission{Acceptance: Unknown, Evidence: "process started but incarnation could not be captured; inspect native session and output", Process: &child.Process}, err
	}
	child.Process.Identity = identity
	return child, Submission{Acceptance: Unknown, Evidence: "OS process creation does not establish CLI submission", Process: &child.Process}, nil
}

// Wait reaps the process without inferring whether its agent turn ended.
func (c *Child) Wait() error { return c.command.Wait() }

// Started returns an external process-start observation for this child.
func (c *Child) Started() Observation {
	return Observation{ID: "process-start", At: time.Now().UTC(), Kind: ProcessStarted, Process: &c.Process}
}

// ProcessCapability checks whether incarnation inspection and safe signalling are supported.
// Unsupported platforms or kernels hold launch rather than falling back to PID-only control.
func ProcessCapability() error { return processCapability() }

// Inspect verifies incarnation before any destructive action.
func Inspect(process Process) Presence {
	if process.Identity.PID <= 0 || process.Identity.Boot == "" || process.Identity.Started == "" {
		return Uninspectable
	}
	identity, _, err := identify(process.Identity.PID)
	if errors.Is(err, os.ErrNotExist) {
		return Gone
	}
	if err != nil {
		return Uninspectable
	}
	if identity != process.Identity {
		return Reused
	}
	return Owned
}

// TrackChild records a helper or app only after verifying its direct parent's incarnation.
func TrackChild(parent Process, pid int, kind string) (Process, error) {
	if kind != "helper" && kind != "app" {
		return Process{}, errors.New("child purpose must be helper or app")
	}
	if Inspect(parent) != Owned {
		return Process{}, errors.New("parent ownership cannot be verified")
	}
	identity, ppid, err := identify(pid)
	if err != nil {
		return Process{}, err
	}
	if ppid != parent.Identity.PID || Inspect(parent) != Owned {
		return Process{}, errors.New("process is not a verified child of the owned parent")
	}
	return Process{Identity: identity, Parent: &parent.Identity, Kind: kind}, nil
}

// Interrupt requests SIGINT against a verified process incarnation.
// Successful signalling is requested, never confirmed stopped; adapters observe resumable cessation.
func Interrupt(process Process) (StopResult, error) {
	if process.Kind != "lead" && process.Kind != "helper" && process.Kind != "app" {
		return StopResult{Stage: "uncertain", Evidence: "process purpose is unknown"}, errors.New("cannot interrupt an unclassified process")
	}
	err := interrupt(process)
	if err != nil {
		return StopResult{Stage: "uncertain", Evidence: "process ownership or signal delivery could not be established"}, err
	}
	return StopResult{Stage: "requested", Evidence: "SIGINT delivered to the verified process incarnation; cessation and helper coverage require observation"}, nil
}
