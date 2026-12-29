package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/steadyspacecorp/openroutines/internal/harness/contract"
)

type lookupInput struct {
	ID string `json:"id" jsonschema:"the issue id"`
}

func issueServer(t *testing.T, wantAuthorization string) *httptest.Server {
	t.Helper()
	server := sdk.NewServer(&sdk.Implementation{Name: "issues", Version: "1"}, nil)
	sdk.AddTool(server, &sdk.Tool{Name: "get.issue", Description: "Look up an issue."},
		func(_ context.Context, _ *sdk.CallToolRequest, in lookupInput) (*sdk.CallToolResult, any, error) {
			if in.ID == "missing" {
				return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: "no such issue"}}}, nil, nil
			}
			return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "issue " + in.ID}}}, nil, nil
		})
	handler := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, nil)
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != wantAuthorization {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(httpServer.Close)
	return httpServer
}

func TestSessionListsAndCallsToolsWithExpandedHeaders(t *testing.T) {
	httpServer := issueServer(t, "Bearer s3cret")
	getenv := func(name string) string {
		if name == "TRACKER_TOKEN" {
			return "s3cret"
		}
		return ""
	}
	session, err := Connect(context.Background(), contract.MCPServer{
		Name:    "tracker",
		URL:     httpServer.URL,
		Headers: map[string]string{"Authorization": "Bearer {env:TRACKER_TOKEN}"},
	}, getenv)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()

	tools, err := session.Tools(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(tools) != 1 || tools[0].Name != "tracker_get_issue" {
		t.Fatalf("tools = %+v", tools)
	}
	if _, ok := tools[0].Parameters.Properties["id"]; !ok || len(tools[0].Parameters.Required) != 1 {
		t.Errorf("schema not carried over: %+v", tools[0].Parameters)
	}

	got := tools[0].Run(context.Background(), json.RawMessage(`{"id":"42"}`))
	if got.IsError || got.Text != "issue 42" {
		t.Errorf("call = %+v", got)
	}
	got = tools[0].Run(context.Background(), json.RawMessage(`{"id":"missing"}`))
	if !got.IsError || got.Text != "no such issue" {
		t.Errorf("a tool-level error should reach the model as an error result: %+v", got)
	}
}

func TestConnectFailsWhenAHeaderCredentialIsNotGranted(t *testing.T) {
	_, err := Connect(context.Background(), contract.MCPServer{
		Name:    "tracker",
		URL:     "http://127.0.0.1:1",
		Headers: map[string]string{"Authorization": "Bearer {env:TRACKER_TOKEN}"},
	}, func(string) string { return "" })
	if err == nil || !strings.Contains(err.Error(), "TRACKER_TOKEN") {
		t.Fatalf("err = %v, want one naming the missing variable", err)
	}
}

func TestConnectReportsAnUnreachableServer(t *testing.T) {
	httpServer := issueServer(t, "Bearer right")
	_, err := Connect(context.Background(), contract.MCPServer{Name: "tracker", URL: httpServer.URL}, func(string) string { return "" })
	if err == nil || !strings.Contains(err.Error(), "mcp server tracker") {
		t.Fatalf("err = %v, want a connection error naming the server", err)
	}
}

func TestToolNameFitsProviderLimits(t *testing.T) {
	name := toolName("my server", strings.Repeat("x", 80))
	if len(name) != 64 || strings.ContainsAny(name, " .") {
		t.Errorf("tool name %q is not provider-safe", name)
	}
}
