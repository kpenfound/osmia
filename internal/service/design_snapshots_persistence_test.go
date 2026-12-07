package service

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
)

func TestDesignSnapshotsRequireDurablePins(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newSnapshotFixture(t)
	registry := designSnapshotRegistry{directory: t.TempDir()}
	scope := snapshotScope()
	owner, err := registry.acquire(scope)
	fixturekit.Must(t, err)
	path := registry.path(scope)
	fixturekit.Must(t, os.Remove(path))
	fixturekit.Must(t, os.Mkdir(path, 0700))
	pin, err := owner.Resolve(ctx, f.project)
	if err == nil || pin != (intake.DesignSnapshot{}) {
		t.Fatalf("unrecorded snapshot returned: %+v %v", pin, err)
	}
	for _, detail := range []string{string(f.project.ID), f.project.Upstream, f.project.BaseBranch} {
		if !strings.Contains(err.Error(), detail) {
			t.Fatalf("persistence error lacks %s: %v", detail, err)
		}
	}
	registry.closeAll()
	restored := designSnapshotRegistry{directory: registry.directory}
	if _, err := restored.restore(ctx, scope); err == nil {
		t.Fatal("unrecorded pin restored")
	}
	fixturekit.Must(t, os.Remove(path))
	reopened := designSnapshotRegistry{directory: registry.directory}
	owner, err = reopened.acquire(scope)
	fixturekit.Must(t, err)
	pin, err = owner.Resolve(ctx, f.project)
	fixturekit.Must(t, err)
	reopened.closeAll()
	data, err := os.ReadFile(path)
	fixturekit.Must(t, err)
	var record designSnapshotRecord
	fixturekit.Must(t, json.Unmarshal(data, &record))
	if record.Projects[f.project.ID] != pin {
		t.Fatalf("durable pin differs: %+v", record)
	}
	restored = designSnapshotRegistry{directory: registry.directory}
	restoredOwner, err := restored.restore(ctx, scope)
	fixturekit.Must(t, err)
	fixturekit.Must(t, os.Rename(f.upstream, f.upstream+"-away"))
	got, err := restoredOwner.Resolve(ctx, f.project)
	if err != nil || got != pin {
		t.Fatalf("durable snapshot %+v: %v", got, err)
	}
	restored.release(scope)
	retired := designSnapshotRegistry{directory: registry.directory}
	if _, err := retired.restore(ctx, scope); err == nil {
		t.Fatal("retired snapshot restored")
	}
	if _, err := retired.acquire(scope); err == nil {
		t.Fatal("retired snapshot recreated")
	}
}

func TestDesignSnapshotRestoreRejectsInvalidState(t *testing.T) {
	t.Parallel()
	for _, failure := range []string{"missing", "json", "version", "scope", "project", "commit", "objects"} {
		t.Run(failure, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			f := newSnapshotFixture(t)
			registry := designSnapshotRegistry{directory: t.TempDir()}
			scope := snapshotScope()
			owner, err := registry.acquire(scope)
			fixturekit.Must(t, err)
			pin, err := owner.Resolve(ctx, f.project)
			fixturekit.Must(t, err)
			registry.closeAll()
			path := registry.path(scope)
			data, err := os.ReadFile(path)
			fixturekit.Must(t, err)
			var record designSnapshotRecord
			fixturekit.Must(t, json.Unmarshal(data, &record))
			switch failure {
			case "missing":
				fixturekit.Must(t, os.Remove(path))
			case "json":
				fixturekit.Must(t, os.WriteFile(path, []byte("{"), 0600))
			case "version":
				record.Version++
			case "scope":
				record.Scope.Turn = "foreign"
			case "project":
				pin.Project = "foreign"
				record.Projects[f.project.ID] = pin
			case "commit":
				pin.Commit = strings.Repeat("0", 40)
				record.Projects[f.project.ID] = pin
			case "objects":
				fixturekit.Must(t, os.Rename(filepath.Join(f.project.Clone, ".git", "objects"), filepath.Join(f.home, "objects-away")))
			}
			if failure != "missing" && failure != "json" {
				data, err = json.Marshal(record)
				fixturekit.Must(t, err)
				fixturekit.Must(t, os.WriteFile(path, data, 0600))
			}
			restored := designSnapshotRegistry{directory: registry.directory}
			if _, err := restored.restore(ctx, scope); err == nil {
				t.Fatal("invalid snapshot restored")
			}
			if _, err := restored.lookup(scope); err == nil {
				t.Fatal("failed restore published an owner")
			}
			if failure != "objects" {
				fixturekit.Must(t, os.WriteFile(path, []byte("{"), 0600))
				if _, err := restored.acquire(scope); err == nil {
					t.Fatal("invalid snapshot replaced by acquisition")
				}
			}
		})
	}
}
