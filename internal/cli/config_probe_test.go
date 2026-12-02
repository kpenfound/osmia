package cli

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestConfigEngineProbeReadsCandidateWithoutChangingState(t *testing.T) {
	for _, test := range []struct {
		name, output string
		exit, code   int
	}{
		{"missing", `no container with name or ID "osmia-dagger-engine" found: no such container`, 1, 0},
		{"running", `[{"State":{"Running":true}}]`, 0, 0},
		{"stopped", `[{"State":{"Running":false}}]`, 0, 0},
		{"unreachable", "daemon unreachable", 1, 1},
		{"unreadable", "invalid JSON", 0, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := shortDir(t)
			root := filepath.Join(dir, "root")
			file := filepath.Join(dir, "candidate.toml")
			writeFile(t, filepath.Join(root, "config.toml"), validTopLevel)
			writeFile(t, file, validTopLevel+"[dagger]\nengine='managed'\n")
			bin := t.TempDir()
			redirect := ""
			if test.exit != 0 {
				redirect = " >&2"
			}
			script := "#!/bin/sh\n[ \"$*\" = 'container inspect osmia-dagger-engine' ] || exit 90\n[ \"$DOCKER_HOST\" = 'tcp://probe.test:2375' ] || exit 91\nprintf '%s\\n' '" + test.output + "'" + redirect + "\nexit " + string(rune('0'+test.exit)) + "\n"
			must(t, os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0700))
			t.Setenv("PATH", bin)
			t.Setenv("DOCKER_CONTEXT", "")
			before := snapshot(t, dir)
			code, out, diag := validateRun(t, "config", "probe-engine", "--root", root, "--config", file, "--docker-host", "tcp://probe.test:2375")
			if code != test.code {
				t.Fatalf("code %d: %s %s", code, out, diag)
			}
			if test.name == "unreachable" && !strings.Contains(diag, "daemon unreachable") {
				t.Fatal(diag)
			}
			if !reflect.DeepEqual(before, snapshot(t, dir)) {
				t.Fatal("probe modified candidate or root")
			}
		})
	}
}

func TestCloudConfigEngineProbeNeedsNoDockerOrSecrets(t *testing.T) {
	file := filepath.Join(shortDir(t), "candidate.toml")
	writeFile(t, file, validTopLevel+"[dagger]\nengine='cloud'\ncloud_compute_token_env='OSMIA_PROBE_TOKEN'\n")
	t.Setenv("PATH", t.TempDir())
	t.Setenv("OSMIA_PROBE_TOKEN", "")
	if code, out, diag := validateRun(t, "config", "probe-engine", "--config", file); code != 0 || diag != "" {
		t.Fatalf("%d: %s %s", code, out, diag)
	}
}
