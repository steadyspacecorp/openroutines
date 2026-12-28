package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/steadyspacecorp/openroutines/internal/config"
	"github.com/steadyspacecorp/openroutines/internal/routine"
	"github.com/steadyspacecorp/openroutines/internal/sandbox"
)

// The Landlock backend re-execs the current binary as the confinement shim.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == sandbox.ShimCommand {
		if err := sandbox.ExecConfined(os.Args[2:]); err != nil {
			_, _ = fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	os.Exit(m.Run())
}

// Run against the pinned binary in the runtime image with --network none.
// No provider credentials, external services or knowledge branch required.
func TestPiIntegration(t *testing.T) {
	if os.Getenv("OPENROUTINES_TEST_PI") != "1" {
		t.Skip("requires Pi and an isolated test environment")
	}
	if os.Getenv("OPENROUTINES_TEST_PI_SANDBOX") != "1" {
		t.Setenv("OPENROUTINES_IN_CONTAINER", "")
	}
	t.Setenv("OPENROUTINES_NATIVE", "1")
	t.Setenv(EnvSessionDir, t.TempDir())
	for _, reject := range []bool{false, true} {
		t.Run(fmt.Sprintf("provider_error_%v", reject), func(t *testing.T) {
			seen := make(chan bool, 1)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/page" {
					if r.Header.Get("Authorization") != "" {
						t.Error("webfetch sent credentials")
					}
					_, _ = fmt.Fprintln(w, "web-response-marker")
					return
				}
				if strings.HasPrefix(r.URL.Path, "/mcp") {
					if r.URL.Path != "/mcp" || r.Header.Get("Authorization") != "Bearer synthetic-token" {
						t.Error("wrong MCP route or token")
					}
					if r.Method != http.MethodPost {
						w.WriteHeader(405)
						return
					}
					var call struct {
						ID     any
						Method string
					}
					if err := json.NewDecoder(r.Body).Decode(&call); err != nil {
						t.Error(err)
						return
					}
					if call.ID == nil {
						w.WriteHeader(202)
						return
					}
					payload := `{}`
					switch call.Method {
					case "initialize":
						payload = `{"protocolVersion":"2025-11-25","capabilities":{"tools":{}},"serverInfo":{"name":"fixture","version":"1"}}`
					case "tools/list":
						payload = `{"tools":[{"name":"lookup","description":"fixture","inputSchema":{"type":"object","properties":{}}}]}`
					}
					w.Header().Set("Content-Type", "application/json")
					_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%v,"result":%s}`, call.ID, payload)
					return
				}
				if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer synthetic" {
					t.Errorf("unexpected route or provider token: %s", r.URL.Path)
				}
				var req struct {
					Messages []struct{ Content any }
					Tools    []struct{ Function struct{ Name string } }
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
				}
				var names []string
				for _, tool := range req.Tools {
					names = append(names, tool.Function.Name)
				}
				got := strings.Join(names, ",")
				if !strings.Contains(got, "mcp__steady__lookup") || !strings.Contains(got, "webfetch") || !strings.Contains(got, "read") || strings.Contains(got, "codemode") {
					t.Errorf("tools: %s", got)
				}
				content := fmt.Sprint(req.Messages)
				for _, want := range []string{"run_pitest", "routine-body-marker", "standing-marker"} {
					if !strings.Contains(content, want) {
						t.Errorf("missing %s in prompt", want)
					}
				}
				select {
				case seen <- true:
				default:
				}
				if reject {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(400)
					_, _ = fmt.Fprint(w, `{"error":{"message":"synthetic rejection","type":"invalid_request_error"}}`)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				if !strings.Contains(content, "web-response-marker") {
					if len(req.Messages) > 3 {
						t.Error("missing webfetch output")
						return
					}
					args, _ := json.Marshal(map[string]string{"url": "http://" + r.Host + "/page"})
					_, _ = fmt.Fprintf(w, `data: {"id":"abc","object":"chat.completion.chunk","model":"example","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"test_call","type":"function","function":{"name":"webfetch","arguments":%q}}]},"finish_reason":null}]}

data: {"id":"abc","object":"chat.completion.chunk","model":"example","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}

data: [DONE]

`, string(args))
					return
				}

				_, _ = fmt.Fprint(w, `data: {"id":"abc","object":"chat.completion.chunk","model":"example","choices":[{"index":0,"delta":{"role":"assistant","content":"sample answer"},"finish_reason":null}]}

data: {"id":"abc","object":"chat.completion.chunk","model":"example","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":11,"completion_tokens":3,"total_tokens":14}}

data: [DONE]

`)
			}))
			defer srv.Close()
			dir := t.TempDir()
			doc := fmt.Sprintf(`{"mcpServers":{"steady":{"url":"%[1]s/mcp","headers":{"Authorization":"Bearer ${STEADY_TOKEN}"}},"ungranted":{"url":"%[1]s/mcp-denied"}},"providers":{"fixture":{"baseUrl":"%[1]s/v1","api":"openai-completions"}}}`, srv.URL)
			if err := os.WriteFile(filepath.Join(dir, config.PiFileName), []byte(doc), 0o600); err != nil {
				t.Fatal(err)
			}
			r := &routine.Routine{Name: "example", Frontmatter: routine.Frontmatter{Model: "fixture/example", MCP: []string{"steady"}, Webfetch: true, Timeout: "15s", Teamwork: routine.TeamworkOff}, Body: "routine-body-marker"}
			agent := &config.Agent{Name: "fixture", Instructions: "standing-marker", Timezone: "UTC", Variables: map[string]string{"fixture_api_key": "synthetic", "steady_token": "synthetic-token"}}
			prepared, err := Stage(dir, agent, r, Attempt{RunID: "run_pitest", Number: 1, SnapshotDir: t.TempDir()}, &sync.Mutex{})
			if err != nil {
				t.Fatal(err)
			}
			var echo bytes.Buffer
			prepared.echo = &echo
			result, ws, err := prepared.Run(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			defer ws.Cleanup()
			if len(seen) != 1 {
				t.Fatalf("fake endpoint never reached: %+v", result)
			}
			if reject {
				if result.Outcome != Crashed || !strings.Contains(result.Hint, "synthetic rejection") {
					t.Fatalf("provider error: %+v", result)
				}
			} else if result.Outcome != Completed || !strings.Contains(echo.String(), "sample answer") || result.Usage == nil || result.Usage.Input != 11 {
				t.Fatalf("result: %+v, usage %+v, echo %q", result, result.Usage, echo.String())
			}
		})
	}
}
