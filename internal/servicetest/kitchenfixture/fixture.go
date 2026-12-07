// Package kitchenfixture drives real kitchen service and client entries with controlled external programs.
package kitchenfixture

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/fleet"
	"github.com/kpenfound/osmia/internal/kitchen/localstate"
	kr "github.com/kpenfound/osmia/internal/kitchen/runtime"
	"github.com/kpenfound/osmia/internal/kitchen/skills"
	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/kitchen/transport"
	"github.com/kpenfound/osmia/internal/pulls"
	"github.com/kpenfound/osmia/internal/service"
	"github.com/kpenfound/osmia/internal/servicetest"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
)

// Rig retains operator commands, local repositories and fake external boundaries for connected journeys.
type Rig struct {
	Network                                            *Network
	S                                                  *service.Service
	C                                                  *service.Client
	Options                                            service.Options
	Home, Directory, Binary, SupplierConfig, Gate, Bin string
	Projects                                           []config.ProjectID
	Clones                                             []string
	Identity                                           skills.Identity
	Arguments                                          []string
	Environment                                        []string
	Command                                            *exec.Cmd
	Output                                             *lockedBuffer
	done                                               chan error
}

type lockedBuffer struct {
	sync.Mutex
	data []byte
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.Lock()
	defer b.Unlock()
	b.data = append(b.data, p...)
	return len(p), nil
}
func (b *lockedBuffer) String() string { b.Lock(); defer b.Unlock(); return string(b.data) }

// Put writes a fixture-owned local file, creating its parents.
func Put(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	fixturekit.Must(t, os.MkdirAll(filepath.Dir(path), 0700))
	fixturekit.Must(t, os.WriteFile(path, []byte(content), mode))
}

// Await polls a visible contract with a bounded deadline and diagnostic output.
func Await(t *testing.T, description string, condition func() bool, diagnostic func() string) {
	t.Helper()
	deadline := time.NewTimer(45 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for {
		if condition() {
			return
		}
		select {
		case <-deadline.C:
			t.Fatalf("%s did not arrive: %s", description, diagnostic())
		case <-tick.C:
		}
	}
}

func build(t *testing.T, path, pkg string) {
	t.Helper()
	_, source, _, _ := runtime.Caller(0)
	root := filepath.Join(filepath.Dir(source), "..", "..", "..")
	args := []string{"build", "-buildvcs=false", "-o", path, pkg}
	if pkg == "./cmd/osmia" {
		args = append([]string{"build", "-race"}, args[1:]...)
	}
	cmd := exec.Command("go", args...)
	cmd.Dir = root
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build %s: %v\n%s", pkg, err, out)
	}
}

func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }

// New starts production service listeners with fake tailnet identity, models and GitHub observations.
// The supplier artifact and approval are explicitly controlled evidence, never operator defaults.
func New(t *testing.T, backend string, configure ...func(*service.Options)) *Rig {
	t.Helper()
	base := t.TempDir()
	f := &Rig{Home: filepath.Join(base, "shared home"), Directory: filepath.Join(base, "client"), Bin: filepath.Join(base, "bin"), Output: &lockedBuffer{}}
	f.Binary = filepath.Join(base, "osmia")
	build(t, f.Binary, "./cmd/osmia")
	Put(t, filepath.Join(f.Bin, "osmia"), "#!/bin/sh\nexec "+quote(f.Binary)+" \"$@\"\n", 0700)
	cli := filepath.Join(base, "controlled-cli")
	build(t, cli, "./testdata/kitchen-cli")
	supplier := filepath.Join(base, "controlled-supplier")
	build(t, supplier, "./testdata/kitchen-skills")
	for _, backend := range []string{"claude", "codex", "gh"} {
		Put(t, filepath.Join(f.Bin, backend), "#!/bin/sh\nexport GORACE=atexit_sleep_ms=0\nexec "+quote(cli)+" "+backend+" \"$@\"\n", 0700)
	}
	supplierCommand := filepath.Join(base, "supplier-command")
	Put(t, supplierCommand, "#!/bin/sh\nexport GORACE=atexit_sleep_ms=0\nexec "+quote(supplier)+" \"$@\"\n", 0700)
	artifact, err := exec.Command(supplierCommand, "artifact-one").Output()
	fixturekit.Must(t, err)
	var declaration skills.Artifact
	fixturekit.Must(t, json.Unmarshal(artifact, &declaration))
	digest := sha256.Sum256(artifact)
	f.Identity = skills.Identity{Source: declaration.Source, Digest: hex.EncodeToString(digest[:]), ArtifactRef: "controlled-connected-artifact-one",
		ApprovalRef: "simulated-owner-approval-one", Scope: "catalog-index-content", Protocol: skills.Protocol}
	artifactPath := filepath.Join(base, "controlled-artifact.json")
	Put(t, artifactPath, string(artifact), 0600)
	approval := skills.Approval{Identity: f.Identity, Kind: "owner-approval", EvidenceRef: "simulated-independent-owner-decision"}
	approvalJSON, err := json.Marshal(approval)
	fixturekit.Must(t, err)
	approvalPath := filepath.Join(base, "simulated-owner-approval.json")
	Put(t, approvalPath, string(approvalJSON), 0600)
	f.Gate = filepath.Join(base, "supplier-sync")
	configJSON, err := json.Marshal(map[string]any{"Intent": skills.Intent{Identity: f.Identity, Locator: artifactPath}, "Executable": supplierCommand,
		"Arguments": []string{"connected", f.Gate}, "ApprovalFile": approvalPath})
	fixturekit.Must(t, err)
	f.SupplierConfig = filepath.Join(base, "supplier.json")
	Put(t, f.SupplierConfig, string(configJSON), 0600)
	d := servicetest.PrepareDesignEnforcement(t, "[listen]\nweb = \"127.0.0.1:0\"\ntailnet = \"connected-kitchen\"\n", "")
	d.Options = service.EnforceThreadsForTest(d.Options, d.Enforcement)
	join, _ := fixturekit.TailnetJoiner("connected-kitchen")
	d.Options.JoinTailnet = func(host, dir string) (service.TailnetListener, error) { return join(host, dir) }
	d.Options.ClientIdentity = func(*http.Request) (fleet.Identity, error) {
		return fleet.Identity{ID: "connected-machine", Name: "Controlled kitchen"}, nil
	}
	d.Options.KitchenPulls = Remote{Home: f.Home}
	d.Options.Logger = slog.New(slog.NewTextHandler(f.Output, &slog.HandlerOptions{Level: slog.LevelWarn}))
	for _, apply := range configure {
		apply(&d.Options)
	}
	f.Options = d.Options
	f.S, f.C = servicetest.Start(t, d.Options)
	f.Network, err = newNetwork("http://" + f.S.TailnetAddr())
	fixturekit.Must(t, err)
	t.Cleanup(func() { f.Network.Close() })
	f.Projects = append(f.Projects, servicetest.AddDesignProject(t, f.C, d.Clone))
	f.Clones = append(f.Clones, d.Clone)
	clone := filepath.Join(base, "client-source")
	fixturekit.DemoGit(t, base, "init", "--quiet", clone)
	Put(t, filepath.Join(clone, "README.md"), "client\n", 0600)
	fixturekit.DemoGit(t, base, "-C", clone, "add", "README.md")
	fixturekit.DemoGit(t, base, "-C", clone, "-c", "user.name=Owner", "-c", "user.email=owner@example.invalid", "commit", "-qm", "base")
	added, err := f.C.AddProject(context.Background(), api.ProjectAddRequest{Name: "client", Upstream: "owner/client", Clone: clone})
	fixturekit.Must(t, err)
	f.Projects = append([]config.ProjectID{added.Project.ID}, f.Projects...)
	f.Clones = append([]string{clone}, f.Clones...)
	gitPath, err := exec.LookPath("git")
	fixturekit.Must(t, err)
	script := "#!/bin/sh\nexec " + quote(gitPath) + " -c " + quote("url."+clone+".insteadOf=https://github.com/owner/client.git") + " -c " + quote("url."+d.Clone+".insteadOf=https://github.com/dagger/dagger.git") + " \"$@\"\n"
	Put(t, filepath.Join(f.Bin, "git"), script, 0700)
	f.Environment = append(os.Environ(), "PATH="+f.Bin+string(os.PathListSeparator)+os.Getenv("PATH"), "GORACE=atexit_sleep_ms=0")
	f.Arguments = []string{"client", "--server", f.Network.Address(), "--mode", "kitchen", "--home", f.Home, "--backend", backend, "--dir", f.Directory, "--skills-config", f.SupplierConfig}
	t.Cleanup(func() { f.Stop(t) })
	return f
}

// Start invokes the built foreground client with the real command parser and launch adapters.
func (f *Rig) Start(t *testing.T) {
	t.Helper()
	f.start(t, exec.Command(f.Binary, f.Arguments...))
}

// StartCommand runs a shell-quoted command supplied by the production preparation page.
func (f *Rig) StartCommand(t *testing.T, command string) {
	t.Helper()
	f.start(t, exec.Command("/bin/sh", "-c", "exec "+command))
}

func (f *Rig) start(t *testing.T, command *exec.Cmd) {
	t.Helper()
	f.Command = command
	f.Command.Env = f.Environment
	f.Command.Stdout = f.Output
	f.Command.Stderr = f.Output
	fixturekit.Must(t, f.Command.Start())
	f.done = make(chan error, 1)
	go func() { f.done <- f.Command.Wait() }()
}

// Stop disconnects the foreground client while retaining its local journal and runtime state.
func (f *Rig) Stop(t *testing.T) {
	t.Helper()
	if f.Command == nil {
		return
	}
	_ = f.Command.Process.Signal(os.Interrupt)
	select {
	case err := <-f.done:
		if err != nil {
			t.Errorf("client exited: %v\n%s", err, f.Output.String())
		}
	case <-time.After(15 * time.Second):
		_ = f.Command.Process.Signal(syscall.SIGQUIT)
		select {
		case <-f.done:
		case <-time.After(5 * time.Second):
			_ = f.Command.Process.Kill()
			<-f.done
		}
		t.Errorf("foreground client did not disconnect\n%s", f.Output.String())
	}
	f.Command = nil
}

// Connected waits for a durably registered kitchen through the owner's production API.
func (f *Rig) Connected(t *testing.T) transport.Connection {
	t.Helper()
	var out transport.ConnectionsResponse
	Await(t, "kitchen connection", func() bool {
		err := f.C.Do(context.Background(), "GET", api.Prefix+"/kitchens/connections", nil, &out)
		return err == nil && len(out.Kitchens) == 1 && out.Kitchens[0].Reconciled
	}, f.Output.String)
	return out.Kitchens[0]
}

// ReleaseSupplier lets the controlled external synchronizer return its full completion evidence.
func (f *Rig) ReleaseSupplier(t *testing.T) { t.Helper(); Put(t, f.Gate+".release", "release", 0600) }

// Remote exposes only fake GitHub read observations sourced from the controlled CLI's local PR marker.
type Remote struct{ Home string }

// Read returns the last external PR state without publishing anything.
func (r Remote) Read() (pulls.PullRequest, error) {
	var p pulls.PullRequest
	b, err := os.ReadFile(filepath.Join(r.Home, "observed-pr.json"))
	if err != nil {
		return p, err
	}
	err = json.Unmarshal(b, &p)
	return p, err
}

// Find returns controlled observations for the supplied branch.
func (r Remote) Find(_ context.Context, repository, _ string, branch string) ([]pulls.PullRequest, error) {
	p, err := r.Read()
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if repository != p.HeadRepository || branch != p.Head {
		return nil, nil
	}
	return []pulls.PullRequest{p}, nil
}

// ObservePull returns the current controlled head and no inferred review authorization.
func (r Remote) ObservePull(_ context.Context, repository string, number int) (pulls.PullObservation, error) {
	p, err := r.Read()
	if err == nil && (repository != p.HeadRepository || number != p.Number) {
		err = errors.New("unavailable controlled PR")
	}
	return pulls.PullObservation{Pull: p}, err
}

// CanWrite simulates only the fixture owner's authorization.
func (Remote) CanWrite(_ context.Context, _ string, login string) (bool, error) {
	return login == "owner", nil
}

// Login identifies the simulated owner.
func (Remote) Login(context.Context) (string, error) { return "owner", nil }

// KitchenID returns the durable registration identity of the simulated tailnet node.
func KitchenID() state.KitchenID { return transport.KitchenID("connected-machine") }

// LocalDirectory is the production per-server transport and execution bookkeeping directory.
func (f *Rig) LocalDirectory() string {
	sum := sha256.Sum256([]byte(f.Network.Address()))
	return filepath.Join(f.Directory, "kitchen-transport", fmt.Sprintf("%x", sum))
}

// Record reads retained runtime evidence without performing preparation or admission.
func (f *Rig) Record(t *testing.T, id state.OrderID) kr.Record {
	t.Helper()
	file, err := localstate.Open(filepath.Join(f.LocalDirectory(), "execution"), "record:"+string(id))
	fixturekit.Must(t, err)
	defer file.Close()
	var record kr.Record
	fixturekit.Must(t, file.Load(&record))
	return record
}

// RestartService reopens the same durable service root and retargets the client network.
func (f *Rig) RestartService(t *testing.T) {
	t.Helper()
	f.Network.Route("http://"+f.S.TailnetAddr(), true)
	f.C.Close()
	fixturekit.Must(t, f.S.Close())
	f.S, f.C = servicetest.Start(t, f.Options)
	f.Network.Route("http://"+f.S.TailnetAddr(), false)
}

// Crash terminates only the foreground client, leaving detached native work and local disk intact.
func (f *Rig) Crash(t *testing.T) {
	t.Helper()
	fixturekit.Must(t, f.Command.Process.Kill())
	<-f.done
	f.Command = nil
}
