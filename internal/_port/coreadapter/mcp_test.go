package coreadapter

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/kpenfound/agentcore/agent"
	"github.com/kpenfound/agentcore/mcphost"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type memoryTransport struct {
	client *mcp.ClientSession
	starts int
}

func (f *memoryTransport) Start(ctx context.Context, server *mcp.Server) (Endpoint, Lease, error) {
	f.starts++
	serverSide, clientSide := mcp.NewInMemoryTransports()
	session, err := server.Connect(ctx, serverSide, nil)
	if err != nil {
		return Endpoint{}, nil, err
	}
	client, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, clientSide, nil)
	if err != nil {
		_ = session.Close()
		return Endpoint{}, nil, err
	}
	f.client = client
	return Endpoint{URL: "http://fake/mcp"}, &releaseLease{release: func(context.Context) error { _ = client.Close(); return session.Close() }}, nil
}
func TestMCPRoleScopedCalls(t *testing.T) {
	ctx := context.Background()
	calls := 0
	handler := func(_ context.Context, input json.RawMessage) (json.RawMessage, error) { calls++; return input, nil }
	request := HostRequest{Scope: Scope{Role: "mason"}, Capabilities: Capabilities{Tools: []string{"allowed", "unregistered"}}, Tools: []Tool{
		{Name: "allowed", Effect: ToolRead, InputSchema: json.RawMessage(`{"type":"object","properties":{"value":{"type":"string"}},"required":["value"],"additionalProperties":false}`), Handle: handler},
		{Name: "hidden", InputSchema: json.RawMessage(`{"type":"object"}`), Handle: handler},
	}}
	transport := &memoryTransport{}
	hosted, err := (&MCPHost{Transport: transport}).Host(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	defer hosted.Lease.Release(ctx)
	listed, err := transport.client.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed.Tools) != 1 || listed.Tools[0].Name != "allowed" {
		t.Fatalf("tools: %+v", listed)
	}
	for _, name := range []string{"allowed", "hidden", "unregistered", "unknown"} {
		result, err := transport.client.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: map[string]any{"value": "ok"}})
		if name == "allowed" {
			if err != nil || result.IsError {
				t.Fatalf("%v %v", result, err)
			}
		} else if err == nil && !result.IsError {
			t.Fatalf("%s was callable", name)
		}
	}
	result, err := transport.client.CallTool(ctx, &mcp.CallToolParams{Name: "allowed", Arguments: map[string]any{"value": 12}})
	if err == nil && !result.IsError {
		t.Fatal("schema not enforced")
	}
	if calls != 1 {
		t.Fatalf("handler calls: %d", calls)
	}
}
func TestMCPResultIsTheToolTextAlone(t *testing.T) {
	ctx := context.Background()
	handler := func(context.Context, json.RawMessage) (json.RawMessage, error) {
		return json.Marshal("# spec\n\nfile contents")
	}
	request := HostRequest{Scope: Scope{Role: "committee"}, Capabilities: Capabilities{Tools: []string{"file_read"}}, Tools: []Tool{
		{Name: "file_read", Effect: ToolRead, InputSchema: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}},"required":["path"],"additionalProperties":false}`), Handle: handler},
	}}
	transport := &memoryTransport{}
	hosted, err := (&MCPHost{Transport: transport}).Host(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	defer hosted.Lease.Release(ctx)
	listed, err := transport.client.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed.Tools) != 1 || listed.Tools[0].OutputSchema != nil {
		t.Fatalf("tool advertises an output schema: %+v", listed.Tools)
	}
	result, err := transport.client.CallTool(ctx, &mcp.CallToolParams{Name: "file_read", Arguments: map[string]any{"path": "spec.md"}})
	if err != nil || result.IsError {
		t.Fatalf("%v %v", result, err)
	}
	if result.StructuredContent != nil {
		t.Fatalf("structured content hides the text result: %#v", result.StructuredContent)
	}
	if len(result.Content) != 1 {
		t.Fatalf("content: %+v", result.Content)
	}
	text, ok := result.Content[0].(*mcp.TextContent)
	if !ok || text.Text != `"# spec\n\nfile contents"` {
		t.Fatalf("content: %#v", result.Content[0])
	}
}

func TestMCPRejectsInvalidBeforeHosting(t *testing.T) {
	for _, req := range []HostRequest{
		{},
		{Scope: Scope{Role: "mason"}, Capabilities: Capabilities{Tools: []string{"bad"}}, Tools: []Tool{{Name: "bad", Effect: ToolRead, InputSchema: json.RawMessage(`{}`)}}},
		{Scope: Scope{Role: "mason"}, Capabilities: Capabilities{Tools: []string{"bad"}}, Tools: []Tool{{Name: "bad", Effect: ToolRead, InputSchema: json.RawMessage(`{`), Handle: func(context.Context, json.RawMessage) (json.RawMessage, error) { return nil, nil }}}},
	} {
		transport := &memoryTransport{}
		_, err := (&MCPHost{Transport: transport}).Host(context.Background(), req)
		if err == nil || transport.starts != 0 {
			t.Fatalf("err=%v starts=%d", err, transport.starts)
		}
	}
}
func TestMCPEmptyAllowlistExposesNothing(t *testing.T) {
	transport := &memoryTransport{}
	host, err := (&MCPHost{Transport: transport}).Host(context.Background(), HostRequest{Scope: Scope{Role: "committee"}, Tools: []Tool{{Name: "hidden"}}})
	if err != nil {
		t.Fatal(err)
	}
	defer host.Lease.Release(context.Background())
	listed, err := transport.client.ListTools(context.Background(), nil)
	if err != nil || len(listed.Tools) != 0 {
		t.Fatalf("%+v %v", listed, err)
	}
}

func TestMCPRejectsEffectEscalationAndDuplicates(t *testing.T) {
	for _, effect := range []ToolEffect{ToolWrite, ToolExecute, ToolFetch, ToolVCS, "", "unknown"} {
		transport := &memoryTransport{}
		tool := Tool{Name: "apparently_read_only", Effect: effect, InputSchema: json.RawMessage(`{"type":"object"}`), Handle: func(context.Context, json.RawMessage) (json.RawMessage, error) {
			t.Fatal("denied handler called")
			return nil, nil
		}}
		_, err := (&MCPHost{Transport: transport}).Host(context.Background(), HostRequest{Scope: Scope{Role: "committee"}, Capabilities: Capabilities{Tools: []string{tool.Name}}, Tools: []Tool{tool}})
		if err == nil || transport.starts != 0 {
			t.Fatalf("effect %q reached transport: %v", effect, err)
		}
	}
	transport := &memoryTransport{}
	tool := Tool{Name: "read", Effect: ToolRead, InputSchema: json.RawMessage(`{"type":"object"}`), Handle: func(_ context.Context, raw json.RawMessage) (json.RawMessage, error) { return raw, nil }}
	_, err := (&MCPHost{Transport: transport}).Host(context.Background(), HostRequest{Scope: Scope{Role: "committee"}, Capabilities: Capabilities{Tools: []string{tool.Name}}, Tools: []Tool{tool, tool}})
	if err == nil || transport.starts != 0 {
		t.Fatal("duplicate tool accepted")
	}
}

func TestCoreTransportServesUntilReleased(t *testing.T) {
	ctx := context.Background()
	tool := Tool{Name: "notes_read", Effect: ToolRead, InputSchema: json.RawMessage(`{"type":"object"}`),
		Handle: func(context.Context, json.RawMessage) (json.RawMessage, error) {
			return json.RawMessage(`"notes"`), nil
		}}
	hosted, err := (&MCPHost{Transport: CoreTransport{}}).Host(ctx, HostRequest{Scope: Scope{Role: "architect"}, Capabilities: Capabilities{Tools: []string{"notes_read"}}, Tools: []Tool{tool}})
	if err != nil {
		t.Fatal(err)
	}
	endpoint := hosted.Endpoint
	parsed, err := url.Parse(endpoint.URL)
	if err != nil || parsed.Scheme != "http" || parsed.Hostname() != "127.0.0.1" || endpoint.Token == "" || endpoint.BearerTokenEnvironment != TokenEnvironment {
		t.Fatalf("endpoint: %+v", endpoint)
	}
	connect := func(token string) (*mcp.ClientSession, error) {
		return mcp.NewClient(&mcp.Implementation{Name: "agent", Version: "1"}, nil).Connect(ctx, &mcp.StreamableClientTransport{
			Endpoint: endpoint.URL, HTTPClient: &http.Client{Transport: mcphost.BearerTransport(token, nil)}, MaxRetries: -1}, nil)
	}
	client, err := connect(endpoint.Token)
	if err != nil {
		t.Fatal(err)
	}
	listed, err := client.ListTools(ctx, nil)
	if err != nil || len(listed.Tools) != 1 || listed.Tools[0].Name != "notes_read" {
		t.Fatalf("tools: %+v %v", listed, err)
	}
	result, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "notes_read", Arguments: map[string]any{}})
	if err != nil || result.IsError || result.Content[0].(*mcp.TextContent).Text != `"notes"` {
		t.Fatalf("call: %+v %v", result, err)
	}
	_ = client.Close()
	if _, err := connect("other-token"); err == nil {
		t.Fatal("another token reached the server")
	}
	if err := hosted.Lease.Release(ctx); err != nil {
		t.Fatal(err)
	}
	if err := hosted.Lease.Release(ctx); err != nil {
		t.Fatal(err)
	}
	if conn, err := net.Dial("tcp", parsed.Host); err == nil {
		conn.Close()
		t.Fatal("server still listens after release")
	}
}

func TestReviewerMCPGrantsReadAndVerdictWithoutWorkspaceWrites(t *testing.T) {
	ctx := t.Context()
	var writes, verdicts atomic.Int32
	schema := json.RawMessage(`{"type":"object"}`)
	hosted, err := (&MCPHost{Transport: CoreTransport{}}).Host(ctx, HostRequest{
		Scope:        Scope{Role: "reviewer"},
		Capabilities: Capabilities{Tools: []string{"file_read", "verdict"}},
		Tools: []Tool{
			{Name: "file_read", Effect: ToolRead, InputSchema: schema,
				Handle: func(context.Context, json.RawMessage) (json.RawMessage, error) {
					return json.RawMessage(`"review evidence"`), nil
				}},
			{Name: "file_write", Effect: ToolWrite, InputSchema: schema,
				Handle: func(context.Context, json.RawMessage) (json.RawMessage, error) {
					writes.Add(1)
					return json.RawMessage(`{}`), nil
				}},
			{Name: "verdict", Effect: ToolMemory, InputSchema: schema,
				Handle: func(context.Context, json.RawMessage) (json.RawMessage, error) {
					verdicts.Add(1)
					return json.RawMessage(`"approved"`), nil
				}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer hosted.Lease.Release(context.WithoutCancel(ctx))
	client, err := mcp.NewClient(&mcp.Implementation{Name: "reviewer", Version: "1"}, nil).Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint: hosted.Endpoint.URL, HTTPClient: &http.Client{Transport: mcphost.BearerTransport(hosted.Endpoint.Token, nil)}, MaxRetries: -1,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	listed, err := client.ListTools(ctx, nil)
	if err != nil || len(listed.Tools) != 2 || listed.Tools[0].Name != "file_read" || listed.Tools[1].Name != "verdict" {
		t.Fatalf("reviewer tools: %+v, %v", listed, err)
	}
	for name, want := range map[string]string{"file_read": `"review evidence"`, "verdict": `"approved"`} {
		result, err := client.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: map[string]any{}})
		if err != nil || result.IsError || len(result.Content) != 1 || result.Content[0].(*mcp.TextContent).Text != want {
			t.Fatalf("%s: %+v, %v", name, result, err)
		}
	}
	result, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "file_write", Arguments: map[string]any{}})
	if (err == nil && !result.IsError) || writes.Load() != 0 || verdicts.Load() != 1 {
		t.Fatalf("write result=%+v, err=%v, workspace writes=%d, verdicts=%d", result, err, writes.Load(), verdicts.Load())
	}
}

func TestCoreTransportAdvertisesVia(t *testing.T) {
	ctx := context.Background()
	server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	endpoint, lease, err := (CoreTransport{Via: "host.docker.internal"}).Start(ctx, server)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release(ctx)
	parsed, err := url.Parse(endpoint.URL)
	if err != nil || parsed.Scheme != "http" || parsed.Hostname() != "host.docker.internal" || parsed.Port() == "" || parsed.Path != mcphost.EndpointPath {
		t.Fatalf("endpoint: %+v", endpoint)
	}
	conn, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", parsed.Port()))
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
}

func TestCoreTransportRejectsAnEndpointWithoutToken(t *testing.T) {
	closed := false
	start := func(ctx context.Context, srv *mcp.Server) (mcphost.Endpoint, mcphost.Lease, error) {
		endpoint, lease, err := mcphost.StartMemory(ctx, srv)
		endpoint.Token = ""
		return endpoint, closeTracker{lease, &closed}, err
	}
	_, lease, err := (CoreTransport{Serve: start}).Start(context.Background(), mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil))
	if err == nil || lease != nil || !closed {
		t.Fatalf("lease=%v err=%v closed=%v", lease, err, closed)
	}
}

type closeTracker struct {
	mcphost.Lease
	closed *bool
}

func (c closeTracker) Close() error { *c.closed = true; return c.Lease.Close() }

func TestMCPHostServesContainerTurnsWithContainerTransport(t *testing.T) {
	ctx := context.Background()
	request := func(mode string) HostRequest {
		return HostRequest{Scope: Scope{Role: "architect"}, Execution: ExecutionSettings{Mode: mode, Image: "image"}}
	}
	host, container := &memoryTransport{}, &memoryTransport{}
	for _, mode := range []string{agent.SandboxNone, agent.SandboxClaude, agent.SandboxContainer} {
		hosted, err := (&MCPHost{Transport: host, Container: container}).Host(ctx, request(mode))
		if err != nil {
			t.Fatal(err)
		}
		if err := hosted.Lease.Release(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if host.starts != 2 || container.starts != 1 {
		t.Fatalf("host starts %d, container starts %d", host.starts, container.starts)
	}
	hosted, err := (&MCPHost{Transport: host}).Host(ctx, request(agent.SandboxContainer))
	if err != nil {
		t.Fatal(err)
	}
	if err := hosted.Lease.Release(ctx); err != nil {
		t.Fatal(err)
	}
	if host.starts != 3 {
		t.Fatalf("host starts %d", host.starts)
	}
	if _, err := (&MCPHost{Container: container}).Host(ctx, request(agent.SandboxNone)); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("host turn without a default transport: %v", err)
	}
}

func TestSbxMCPUsesSandboxTransportAndLoopback(t *testing.T) {
	ctx := context.Background()
	host, container, sandbox := &memoryTransport{}, &memoryTransport{}, &memoryTransport{}
	req := HostRequest{Scope: Scope{Role: "architect"}, Execution: ExecutionSettings{Mode: agent.SandboxSbx}}
	hosted, err := (&MCPHost{Transport: host, Container: container, Sbx: sandbox}).Host(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	defer hosted.Lease.Release(ctx)
	if host.starts != 0 || container.starts != 0 || sandbox.starts != 1 {
		t.Fatal("sbx used a host or Docker bridge transport")
	}
	if _, err := (&MCPHost{Transport: host, Container: container}).Host(ctx, req); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("missing sandbox transport: %v", err)
	}
	transport := SbxTransport()
	if transport.Serve != nil || transport.Via != ContainerHost {
		t.Fatal("sandbox transport must use core's authenticated loopback listener")
	}
	endpoint, lease, err := transport.Start(ctx, mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil))
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release(ctx)
	parsed, err := url.Parse(endpoint.URL)
	if err != nil || parsed.Hostname() != ContainerHost || endpoint.Token == "" || endpoint.BearerTokenEnvironment != TokenEnvironment {
		t.Fatalf("sandbox endpoint %+v: %v", endpoint, err)
	}
}

func TestContainerTransportOnMacOS(t *testing.T) {
	defer func(os string) { hostOS = os }(hostOS)
	hostOS = "darwin"
	ctx := context.Background()
	endpoint, lease, err := ContainerTransport(filepath.Join(t.TempDir(), "missing-engine")).Start(ctx, mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil))
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release(ctx)
	parsed, err := url.Parse(endpoint.URL)
	if err != nil || parsed.Hostname() != ContainerHost || endpoint.Token == "" {
		t.Fatalf("endpoint: %+v", endpoint)
	}
	conn, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", parsed.Port()))
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
}

func TestContainerTransportOnLinux(t *testing.T) {
	defer func(os string) { hostOS = os }(hostOS)
	hostOS = "linux"
	ctx := context.Background()
	server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	engine := func(body string) string {
		p := filepath.Join(t.TempDir(), "docker")
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	args := filepath.Join(t.TempDir(), "args")
	endpoint, lease, err := ContainerTransport(engine(`printf '%s\n' "$@" > `+args+"\necho ' 127.0.0.1 '\n")).Start(ctx, server)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release(ctx)
	parsed, err := url.Parse(endpoint.URL)
	if err != nil || parsed.Hostname() != ContainerHost {
		t.Fatalf("endpoint: %+v", endpoint)
	}
	conn, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", parsed.Port()))
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
	got, err := os.ReadFile(args)
	if err != nil || string(got) != "network\ninspect\nbridge\n--format\n{{(index .IPAM.Config 0).Gateway}}\n" {
		t.Fatalf("engine arguments %q %v", got, err)
	}
	for body, want := range map[string]string{"exit 1\n": "network inspect bridge", "echo bridge\n": `reported "bridge", not an address`} {
		if _, _, err := ContainerTransport(engine(body)).Start(ctx, server); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("engine %q: %v", body, err)
		}
	}
}
