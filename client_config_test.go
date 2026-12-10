package osmia_test

import (
	_ "embed"
	"os"
	"path/filepath"
	"testing"

	"github.com/kpenfound/osmia/internal/config"
)

//go:embed docs/client.toml
var clientTemplate []byte

func TestTheClientConfigurationTemplateIsAValidConfigurationThatGivesBuildersTheEngine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, clientTemplate, 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadFile(path)
	if err != nil {
		t.Fatalf("docs/client.toml is refused: %v", err)
	}
	if !cfg.Dagger.Builders {
		t.Error("docs/client.toml leaves dagger.builders false, so a client that copies it gives its builders no engine")
	}
}
