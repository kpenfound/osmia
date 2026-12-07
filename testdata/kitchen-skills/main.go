// Package main is a bounded external supplier model used only by conformance checks.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/kpenfound/osmia/internal/kitchen/skills"
)

func main() {
	mode := "complete"
	if len(os.Args) > 1 {
		mode = os.Args[1]
	}
	if mode == "artifact-one" || mode == "artifact-two" {
		a, _ := fixture(strings.TrimPrefix(mode, "artifact-"))
		write(a)
		return
	}
	connected := mode == "connected"
	if connected && len(os.Args) > 3 {
		mode = os.Args[3]
	}
	var request skills.WireRequest
	must(json.NewDecoder(os.Stdin).Decode(&request))
	if request.Protocol != skills.Protocol {
		fail()
	}
	switch request.Operation {
	case "acquire":
		if os.Getenv("HOME") != "" || os.Getenv("GH_TOKEN") != "" {
			fail()
		}
		var i skills.Intent
		must(json.Unmarshal(request.Input, &i))
		b, err := os.ReadFile(i.Locator)
		must(err)
		var a skills.Artifact
		must(json.Unmarshal(b, &a))
		source := a.Source
		if mode == "wrong-source" {
			source.Revision = strings.Repeat("f", 40)
		}
		if mode == "acquire-fail" {
			fail()
		}
		write(skills.Acquired{Path: i.Locator, Source: source})
	case "check":
		if os.Getenv("HOME") != "" || os.Getenv("GH_TOKEN") != "" {
			fail()
		}
		var r skills.CheckRequest
		must(json.Unmarshal(request.Input, &r))
		a, _ := fixtureFor(r.Artifact)
		targets := r.Targets["claude"] == "fixture-claude" && r.Targets["codex"] == "fixture-codex"
		if connected {
			targets = r.Targets["claude"] == "2.1.321" && r.Targets["codex"] == "0.174.0"
		}
		if !reflect.DeepEqual(a, r.Artifact) || !targets {
			fail()
		}
		c := skills.Compatibility{
			Identity: r.Identity, Targets: r.Targets,
			Protocol: skills.Protocol, Runtime: runtime.GOOS + "/" + runtime.GOARCH,
			Agents:        []string{"claude", "codex"},
			Capabilities:  []string{"whole-catalog", "support-and-attribution", "both-user-indices", "explicit-home", "independent-copies", "managed-refresh-drop", "neutral-content", "refuse-collisions-redirects", "preserve-unmanaged-state", "inspect-recover-retry"},
			InspectionRef: "fixture-inspection", RetryRef: "fixture-retry",
		}
		if mode == "incompatible" {
			c.Capabilities = slices.Delete(c.Capabilities, 0, 1)
		}
		if mode == "leaky-extra-capability" {
			c.Capabilities = append(c.Capabilities, "supplier-secret-value")
		}
		write(c)
	case "sync":
		var r skills.Invocation
		must(json.Unmarshal(request.Input, &r))
		a, contents := fixtureFor(r.Artifact)
		if !reflect.DeepEqual(a, r.Artifact) || os.Getenv("HOME") != r.Home || os.Getenv("CODEX_HOME") != filepath.Join(r.Home, ".codex") || os.Getenv("CLAUDE_CONFIG_DIR") != filepath.Join(r.Home, ".claude") {
			fail()
		}
		if mode == "zero-empty" {
			return
		}
		if mode == "malformed" {
			fmt.Print("{supplier-secret-value")
			return
		}
		preflight(r)
		for n, e := range a.Entries {
			p := filepath.Join(r.Home, e.Path)
			must(os.MkdirAll(filepath.Dir(p), 0700))
			if mode == "hardlink" && n == 0 {
				must(os.Link(os.Args[2], p))
			} else {
				must(os.WriteFile(p, []byte(contents[e.Path]), 0600))
			}
			if n == 0 {
				if mode == "connected" && len(os.Args) > 2 {
					gate := os.Args[2]
					must(os.WriteFile(gate, []byte("controlled partial synchronization"), 0600))
					deadline := time.Now().Add(time.Minute)
					for {
						if _, err := os.Stat(gate + ".release"); err == nil {
							break
						}
						if time.Now().After(deadline) {
							fail()
						}
						time.Sleep(10 * time.Millisecond)
					}
				}
				switch mode {
				case "partial":
					write(skills.SyncResult{Status: "partial"})
					return
				case "interrupt":
					fail()
				case "wait":
					must(os.WriteFile(os.Args[2], []byte("partial"), 0600))
					ch := make(chan os.Signal, 1)
					signal.Notify(ch, syscall.SIGTERM)
					<-ch
					return
				}
			}
		}
		for _, e := range prior(r) {
			if !slices.ContainsFunc(a.Entries, func(want skills.Entry) bool { return want.Path == e.Path }) {
				if mode != "no-drop" {
					must(os.Remove(filepath.Join(r.Home, e.Path)))
				}
			}
		}
		i := &skills.Installation{Attempt: r.Attempt, Home: r.Home, Identity: r.Identity, Entries: a.Entries}
		switch mode {
		case "stale":
			i.Attempt = "older-attempt"
		case "wrong-home":
			i.Home += "-different"
		case "wrong-revision":
			i.Identity.Source.Revision = strings.Repeat("f", 40)
		case "missing-entry":
			i.Entries = i.Entries[:len(i.Entries)-1]
		}
		write(skills.SyncResult{Status: "complete", Installation: i})
	case "reconcile":
		var r skills.Invocation
		must(json.Unmarshal(request.Input, &r))
		if r.Incomplete == nil || r.Incomplete.Planned == nil {
			fail()
		}
		fixtureFor(*r.Incomplete.Planned)
		result := skills.RecoveryResult{
			Attempt: r.Incomplete.ID, Home: r.Home, Identity: r.Incomplete.Identity,
			Quiescent: mode != "recover-busy", SafeToRetry: mode != "recover-busy",
			InspectionRef: "fixture-inspection", RetryRef: "fixture-retry",
		}
		for _, e := range r.Incomplete.Planned.Entries {
			b, err := os.ReadFile(filepath.Join(r.Home, e.Path))
			if err == nil && hash(b) == e.Digest {
				result.OwnedEntries = append(result.OwnedEntries, e)
			}
		}
		if mode == "recover-stale" {
			result.Attempt = "older-attempt"
		}
		write(result)
	default:
		fail()
	}
}

func fixtureFor(a skills.Artifact) (skills.Artifact, map[string]string) {
	switch a.Source.Revision {
	case strings.Repeat("1", 40):
		return fixture("one")
	case strings.Repeat("2", 40):
		return fixture("two")
	default:
		fail()
		return skills.Artifact{}, nil
	}
}

func fixture(revision string) (skills.Artifact, map[string]string) {
	a := skills.Artifact{
		Protocol: skills.Protocol,
		Source:   skills.Source{Repository: "https://supplier.invalid/controlled-fixture", Revision: strings.Repeat("1", 40)},
		Catalog:  []string{"preview", "startup"}, InspectionRef: "fixture-inspection", RetryRef: "fixture-retry",
	}
	if revision == "two" {
		a.Source.Revision = strings.Repeat("2", 40)
		a.Catalog = []string{"preview"}
	} else if revision != "one" {
		fail()
	}
	contents := map[string]string{}
	add := func(path, catalog, kind, agent, content string) {
		a.Entries = append(a.Entries, skills.Entry{Path: path, Digest: hash([]byte(content)), Catalog: catalog, Kind: kind, Agent: agent})
		contents[path] = content
	}
	for _, item := range a.Catalog {
		text := "# " + item + "\nChoose useful checks and disclose what you did not exercise.\n"
		if revision == "two" {
			text += "Identify the service and build used for a preview.\n"
		}
		add(".claude/skills/"+item+"/SKILL.md", item, "skill", "claude", text)
		add(".agents/skills/"+item+"/SKILL.md", item, "skill", "codex", text)
		add("guidance/"+item+"/example.txt", item, "resource", "shared", "Local "+item+" example, with observed limits.\n")
		add("guidance/"+item+"/LICENSE", item, "attribution", "shared", "Controlled conformance fixture. CC0-1.0.\n")
	}
	index := "# Skills\n\n" + strings.Join(a.Catalog, ", ") + "\n"
	add(".claude/CLAUDE.md", "", "index", "claude", index)
	add(".codex/AGENTS.md", "", "index", "codex", index)
	return a, contents
}

func prior(r skills.Invocation) []skills.Entry {
	var entries []skills.Entry
	if r.Previous != nil {
		entries = append(entries, r.Previous.Entries...)
	}
	for _, e := range r.Recovered {
		if !slices.ContainsFunc(entries, func(old skills.Entry) bool { return old.Path == e.Path }) {
			entries = append(entries, e)
		}
	}
	return entries
}

func preflight(r skills.Invocation) {
	for _, e := range r.Artifact.Entries {
		p := filepath.Join(r.Home, e.Path)
		for cursor := p; ; cursor = filepath.Dir(cursor) {
			info, err := os.Lstat(cursor)
			if err == nil && info.Mode()&os.ModeSymlink != 0 {
				fail()
			}
			if cursor == r.Home {
				break
			}
		}
		if _, err := os.Lstat(p); err == nil && !slices.ContainsFunc(prior(r), func(old skills.Entry) bool { return old.Path == e.Path }) {
			fail()
		}
	}
}

func hash(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func write(v any) { must(json.NewEncoder(os.Stdout).Encode(v)) }
func must(err error) {
	if err != nil {
		fail()
	}
}
func fail() {
	fmt.Fprintln(os.Stderr, "supplier-secret-value https://token:private@supplier.invalid/?token=private")
	os.Exit(19)
}
