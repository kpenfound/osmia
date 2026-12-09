package osmia_test

import (
	"bytes"
	_ "embed"
	"testing"

	"github.com/kpenfound/osmia/internal/server"
)

//go:embed docs/openapi.json
var committedOpenAPI []byte

func TestTheCommittedOpenAPIDocumentIsTheGeneratedOne(t *testing.T) {
	built, err := server.BuildOpenAPI(server.Routes)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(committedOpenAPI, built) {
		t.Error("docs/openapi.json differs from the generated document; regenerate it with: go run ./cmd/osmia openapi > docs/openapi.json")
	}
}
