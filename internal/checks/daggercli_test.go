//go:build daggercli

package checks

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func nestedDagger(t *testing.T) {
	t.Helper()
	cli, err := exec.LookPath("dagger")
	if err != nil {
		t.Fatal(err)
	}
	var script strings.Builder
	script.WriteString("#!/bin/sh\n")
	fmt.Fprintf(&script, "if [ \"$1\" = version ]; then exec '%s' \"$@\"; fi\n", cli)
	fmt.Fprintf(&script, "exec env -i PATH=\"$PATH\" HOME=\"$HOME\" NO_COLOR=1 DAGGER_SESSION_PORT=\"$DAGGER_SESSION_PORT\" DAGGER_SESSION_TOKEN=\"$DAGGER_SESSION_TOKEN\" _DAGGER_NESTED_CLIENT_ID=\"$_DAGGER_NESTED_CLIENT_ID\" '%s' -W \"$(pwd)\" \"$@\"\n", cli)
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "dagger"), []byte(script.String()), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestRealDaggerCLI(t *testing.T) {
	nestedDagger(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	address, release, engineErr := Engine(ctx)
	t.Run("the engine is named for the release the CLI reports", func(t *testing.T) {
		out, err := exec.CommandContext(ctx, "dagger", "version").CombinedOutput()
		if err != nil {
			t.Fatalf("dagger version: %v: %s", err, out)
		}
		if engineErr != nil {
			t.Fatal(engineErr)
		}
		if !strings.Contains(string(out), release) || address != "docker-container://dagger-engine-"+release {
			t.Fatalf("engine %q at release %q; dagger version says:\n%s", address, release, out)
		}
	})
}
