package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/server"
)

func TestOpenAPIPrintsTheDocumentBuiltFromTheRoutesAndHelpListsIt(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	var out bytes.Buffer
	if err := run([]string{"openapi"}, &out); err != nil {
		t.Fatal(err)
	}
	built, err := server.BuildOpenAPI(server.Routes)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out.Bytes(), built) {
		t.Error("osmia openapi prints a different document from the one built from server.Routes")
	}
	var help bytes.Buffer
	if err := run([]string{"help"}, &help); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(help.String(), "osmia openapi") {
		t.Errorf("the usage text does not list osmia openapi:\n%s", help.String())
	}
}

func TestOpenAPIWritesNothingAndReturnsTheErrorWhenBuildingFails(t *testing.T) {
	build := buildOpenAPI
	t.Cleanup(func() { buildOpenAPI = build })
	buildOpenAPI = func() ([]byte, error) {
		return []byte(`{"openapi":"3.1.0","paths":{`), errors.New("GET /v1/broken: the operation has no success response")
	}
	var out bytes.Buffer
	err := run([]string{"openapi"}, &out)
	if err == nil || !strings.Contains(err.Error(), "GET /v1/broken: the operation has no success response") {
		t.Errorf("run returned %v, want the build error", err)
	}
	if out.Len() != 0 {
		t.Errorf("osmia openapi wrote %q to standard output when building failed", out.String())
	}
}

func TestTheMinimumOfActiveWorkgroupsIsACapacitySettingThatDefaultsToNoneAndIsNeverNegative(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	write := func(dir, text string) string {
		path := filepath.Join(dir, "config.toml")
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}

	set := write(t.TempDir(), "[capacity]\nmin_active_workgroups = 1\n")
	var out bytes.Buffer
	if err := run([]string{"config", "validate", "--config", set}, &out); err != nil || !strings.Contains(out.String(), "is valid") {
		t.Fatalf("validating a minimum of 1 answered %q, %v", out.String(), err)
	}
	if cfg, err := config.LoadFile(set); err != nil || cfg.Capacity.MinActiveWorkgroups != 1 {
		t.Fatalf("a minimum of 1 loads as %+v, %v", cfg.Capacity, err)
	}

	omitted := write(t.TempDir(), "[capacity]\nturns = 4\n")
	if err := run([]string{"config", "validate", "--config", omitted}, &out); err != nil {
		t.Fatalf("a [capacity] section without a minimum is refused: %v", err)
	}
	cfg, err := config.LoadFile(omitted)
	if err != nil {
		t.Fatal(err)
	}
	if c := cfg.Capacity; c.MinActiveWorkgroups != 0 || c.Turns != 4 || c.Checks != 2 || c.PerWorkstream != 3 || c.LocalSlots != nil {
		t.Fatalf("a [capacity] section without a minimum loads as %+v", c)
	}

	root := t.TempDir()
	negative := write(root, "[capacity]\nmin_active_workgroups = -1\n")
	const refused = "capacity.min_active_workgroups must not be negative"
	if err := run([]string{"config", "validate", "--config", negative}, &out); err == nil || !strings.Contains(err.Error(), refused) {
		t.Errorf("validating a negative minimum answered %v", err)
	}
	if err := run([]string{"serve", "--root", root}, &out); err == nil || !strings.Contains(err.Error(), refused) {
		t.Errorf("serving with a negative minimum answered %v", err)
	}
}
