package main

import (
	"bytes"
	"errors"
	"strings"
	"testing"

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
