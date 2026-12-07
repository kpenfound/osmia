package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/kpenfound/osmia/internal/pulls"
)

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(81)
	}
}

func send(value any) { must(json.NewEncoder(os.Stdout).Encode(value)) }

func write(path string, value any) {
	b, err := json.Marshal(value)
	must(err)
	tmp := path + ".tmp"
	must(os.WriteFile(tmp, b, 0600))
	must(os.Rename(tmp, path))
}

func main() {
	backend, args := os.Args[1], os.Args[2:]
	if slices.Contains(args, "--version") {
		if backend == "claude" {
			fmt.Println("2.1.321 (Claude Code)")
		} else {
			fmt.Println("codex-cli 0.174.0")
		}
		return
	}
	if slices.Contains(args, "--help") {
		fmt.Println("--config --strict-mcp-config --mcp-config --settings --print --verbose --input-format --output-format stream-json --replay-user-messages --session-id --dangerously-skip-permissions --resume --add-dir --json --dangerously-bypass-approvals-and-sandbox --skip-git-repo-check status")
		return
	}
	if slices.Contains(args, "mcp") {
		fmt.Println("[]")
		return
	}
	if slices.Contains(args, "auth") {
		fmt.Println("{\"loggedIn\":true}")
		return
	}
	if slices.Contains(args, "login") {
		return
	}
	if backend == "gh" {
		fmt.Println("[]")
		return
	}
	dir, err := os.Getwd()
	must(err)
	home := os.Getenv("HOME")
	session := ""
	input := ""
	var user map[string]any
	if backend == "claude" {
		must(json.NewDecoder(os.Stdin).Decode(&user))
		session = user["session_id"].(string)
		input = user["message"].(map[string]any)["content"].(string)
	} else {
		b, err := io.ReadAll(os.Stdin)
		must(err)
		input = string(b)
		if at := slices.Index(args, "resume"); at >= 0 {
			session = args[len(args)-2]
		} else {
			session = uuid.NewString()
		}
	}
	resume := slices.Contains(args, "--resume") || slices.Contains(args, "resume")
	evidence := map[string]any{"backend": backend, "input": input, "session": session, "directory": dir,
		"home": home, "codex_home": os.Getenv("CODEX_HOME"), "claude_config": os.Getenv("CLAUDE_CONFIG_DIR"),
		"args": args, "memory": os.Getenv("CLAUDE_CODE_DISABLE_AUTO_MEMORY"), "mcp": os.Getenv("ENABLE_CLAUDEAI_MCP_SERVERS")}
	must(os.MkdirAll(filepath.Join(home, "launch-evidence"), 0700))
	stage := "start"
	if resume {
		stage = "reply"
	}
	write(filepath.Join(home, "launch-evidence", session+"-"+stage+".json"), evidence)
	if backend == "claude" {
		send(map[string]any{"type": "system", "subtype": "init", "session_id": session, "model": "controlled-cli"})
		user["isReplay"] = true
		send(user)
	} else {
		send(map[string]any{"type": "thread.started", "thread_id": session})
		send(map[string]any{"type": "turn.started"})
	}
	git := func(arguments ...string) string {
		cmd := exec.Command("git", append([]string{"-C", filepath.Join(dir, "project-1")}, arguments...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			fmt.Fprintln(os.Stderr, string(out))
			must(err)
		}
		return strings.TrimSpace(string(out))
	}
	must(os.WriteFile(filepath.Join(dir, "project-1", "filters.txt"), []byte(stage+" "+session+"\n"), 0600))
	git("add", "filters.txt")
	git("-c", "user.name=Controlled chef", "-c", "user.email=chef@example.invalid", "commit", "-qm", stage)
	pr := pulls.PullRequest{Number: 7, URL: "https://github.com/owner/client/pull/7", State: "open", Draft: true,
		Head: git("symbolic-ref", "--short", "HEAD"), HeadRepository: "owner/client", HeadCommit: git("rev-parse", "HEAD"), Base: "main"}
	write(filepath.Join(home, "observed-pr.json"), pr)
	text := "Should the filters stay inline? Draft: " + pr.URL
	if resume {
		text = "Kept the filters inline and updated the draft PR. " + pr.URL
	}
	if backend == "claude" {
		send(map[string]any{"type": "assistant", "session_id": session, "message": map[string]any{"role": "assistant", "content": []any{map[string]string{"type": "text", "text": text}}}})
		send(map[string]any{"type": "result", "subtype": "success", "session_id": session, "is_error": false, "total_cost_usd": 0.01, "num_turns": 1})
	} else {
		send(map[string]any{"type": "item.completed", "item": map[string]any{"id": "answer", "type": "agent_message", "text": text}})
		send(map[string]any{"type": "turn.completed", "usage": map[string]int{"input_tokens": 10, "output_tokens": 5}})
	}
	time.Sleep(20 * time.Millisecond)
}
