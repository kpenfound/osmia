package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"strings"

	kitchenhome "github.com/kpenfound/osmia/internal/kitchen/home"
)

const kitchenHomeUsage = `Usage: osmia client kitchen prepare --home PATH [--workdir PATH] [--json]
       osmia client kitchen shell --home PATH [-- COMMAND ARG...]
Preparation inventories the designated environment and preserves existing state.
The repair shell runs without startup files in the same home as chef/helper tools.
Preparation is configuration separation, not isolation or a skills/readiness gate.
A missing login permits order hand-in; execution waits for local login repair.
`

type kitchenHomeOptions struct {
	home, dir, backend string
	json, help         bool
	command            []string
}

func parseKitchenHome(args []string) (kitchenHomeOptions, error) {
	var o kitchenHomeOptions
	seen := map[string]bool{}
	for i := 0; i < len(args); i++ {
		if args[i] == "--" {
			o.command = args[i+1:]
			break
		}
		key, value, has := strings.Cut(args[i], "=")
		if seen[key] {
			return o, errors.New("duplicate kitchen flag; use osmia client kitchen --help")
		}
		seen[key] = true
		switch key {
		case "--json", "--help", "-h":
			if has {
				return o, errors.New("kitchen boolean flags take no value")
			}
			if key == "--json" {
				o.json = true
			} else {
				o.help = true
			}
		case "--home", "--workdir", "--backend":
			if !has {
				i++
				if i == len(args) {
					return o, errors.New("kitchen flag needs a value")
				}
				value = args[i]
			}
			if value == "" {
				return o, errors.New("kitchen flag needs a value")
			}
			switch key {
			case "--home":
				o.home = value
			case "--workdir":
				o.dir = value
			case "--backend":
				o.backend = value
			}
		default:
			return o, errors.New("unknown kitchen argument; use osmia client kitchen --help")
		}
	}
	return o, nil
}

func runKitchenHome(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprint(stdout, kitchenHomeUsage)
		return 0
	}
	action := args[0]
	o, err := parseKitchenHome(args[1:])
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	if o.help {
		fmt.Fprint(stdout, kitchenHomeUsage)
		return 0
	}
	if o.home == "" || (action != "prepare" && action != "shell" && action != "tool") ||
		(action == "prepare" && (len(o.command) > 0 || o.backend != "")) ||
		(action == "shell" && (o.json || o.dir != "" || o.backend != "")) ||
		(action == "tool" && (o.json || o.dir != "" || (o.backend != "claude" && o.backend != "codex"))) {
		fmt.Fprint(stderr, kitchenHomeUsage)
		return 2
	}
	account, err := user.Current()
	if err != nil {
		fmt.Fprintln(stderr, "cannot establish the personal home")
		return 1
	}
	launcher, err := os.Executable()
	if err != nil {
		fmt.Fprintln(stderr, "cannot locate the kitchen launcher")
		return 1
	}
	env, err := kitchenhome.Prepare(kitchenhome.Options{Home: o.home, PersonalHome: account.HomeDir, Environ: os.Environ(), Launcher: launcher})
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if action == "prepare" {
		dir := o.dir
		if dir == "" {
			dir = env.Home
		}
		dir, err = filepath.EvalSymlinks(dir)
		if err != nil {
			fmt.Fprintln(stderr, "cannot resolve the inspection directory")
			return 1
		}
		info, err := os.Stat(dir)
		if err != nil || !info.IsDir() {
			fmt.Fprintln(stderr, "inspection workdir must be an existing directory")
			return 1
		}
		dir, err = filepath.Abs(dir)
		if err != nil {
			fmt.Fprintln(stderr, "cannot resolve the inspection directory")
			return 1
		}
		report := env.Inspect(ctx, dir)
		if o.json {
			if err := json.NewEncoder(stdout).Encode(report); err != nil {
				return 1
			}
		} else {
			fmt.Fprintf(stdout, "Designated kitchen home: %q\n", report.Home)
			for _, b := range report.Backends {
				fmt.Fprintln(stdout, b.String())
			}
			for _, c := range report.Capabilities {
				fmt.Fprintf(stdout, "%s %s: %s %s\n", c.Name, c.Version, c.Status, c.Reason)
			}
			for _, s := range report.Instructions {
				fmt.Fprintf(stdout, "%s: %q (%s)\n", s.Scope, s.Path, s.Status)
			}
			for _, limit := range report.Limits {
				fmt.Fprintln(stdout, limit)
			}
		}
		for _, b := range report.Backends {
			if report.ExecutionBlock(b.Backend) != "" {
				return 1
			}
		}
		return 0
	}
	cmd := env.Shell(ctx, o.command)
	if action == "tool" {
		dir, err := os.Getwd()
		if err != nil {
			fmt.Fprintln(stderr, "cannot establish the CLI working directory")
			return 1
		}
		cmd, err = env.BackendCommand(ctx, o.backend, dir, o.command)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
	} else {
		fmt.Fprintf(stderr, "Designated kitchen home: %q\n", env.Home)
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	if err := cmd.Run(); err != nil {
		if cmd.ProcessState != nil && cmd.ProcessState.ExitCode() > 0 {
			return cmd.ProcessState.ExitCode()
		}
		fmt.Fprintln(stderr, "kitchen command could not run; inspect tool installation and permissions")
		return 1
	}
	return 0
}
