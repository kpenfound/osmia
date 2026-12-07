package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/engine"
)

func runConfigProbe(ctx context.Context, root, file, dockerHost string, stdout, stderr io.Writer) int {
	resolved, err := config.ResolveRoot(root, "")
	if err != nil {
		fmt.Fprintln(stderr, failureText(err))
		return 2
	}
	options := resolved.Options("")
	if file != "" {
		options.File, err = filepath.Abs(file)
		if err != nil {
			fmt.Fprintln(stderr, failureText(err))
			return 2
		}
	}
	cfg, err := config.LoadTopLevel(options)
	if err != nil {
		fmt.Fprintln(stderr, failureText(err))
		return 1
	}
	getenv := func(key string) string {
		if key == "DOCKER_HOST" && dockerHost != "" {
			return dockerHost
		}
		return os.Getenv(key)
	}
	if err := engine.New(cfg.Dagger.Resolve(), engine.Options{Getenv: getenv}).Probe(ctx); err != nil {
		fmt.Fprintln(stderr, "engine probe failed: "+failureText(err))
		return 1
	}
	fmt.Fprintln(stdout, "engine probe passed")
	return 0
}
