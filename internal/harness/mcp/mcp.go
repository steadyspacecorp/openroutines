// Package mcp connects a run to the remote MCP servers its routine was
// granted and presents their tools to the model.
package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/steadyspacecorp/openroutines/internal/harness/contract"
	"github.com/steadyspacecorp/openroutines/internal/harness/tool"
	"github.com/steadyspacecorp/openroutines/internal/version"
)

const (
	connectTimeout = 30 * time.Second
	callTimeout    = 5 * time.Minute
	maxResultBytes = 100_000
)

type Session struct {
	name    string
	session *sdk.ClientSession
}

// Connect opens a session, expanding {env:NAME} references in the server's
// headers with getenv. Streamable HTTP is tried first, then the older SSE
// transport that some servers still only speak.
func Connect(ctx context.Context, server contract.MCPServer, getenv func(string) string) (*Session, error) {
	headers, err := expandHeaders(server.Headers, getenv)
	if err != nil {
		return nil, fmt.Errorf("mcp server %s: %w", server.Name, err)
	}
	httpClient := &http.Client{Transport: headerTransport{headers: headers, next: http.DefaultTransport}}
	client := sdk.NewClient(&sdk.Implementation{Name: "openroutines", Version: version.Version}, nil)

	ctx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	session, err := client.Connect(ctx, &sdk.StreamableClientTransport{Endpoint: server.URL, HTTPClient: httpClient}, nil)
	if err != nil {
		var sseErr error
		session, sseErr = client.Connect(ctx, &sdk.SSEClientTransport{Endpoint: server.URL, HTTPClient: httpClient}, nil)
		if sseErr != nil {
			return nil, fmt.Errorf("mcp server %s: %w", server.Name, err)
		}
	}
	return &Session{name: server.Name, session: session}, nil
}

func (s *Session) Close() { _ = s.session.Close() }

// Tools lists the server's tools, each named <server>_<tool> so two servers
// cannot collide and a transcript shows where a call went.
func (s *Session) Tools(ctx context.Context) ([]tool.Tool, error) {
	var tools []tool.Tool
	for remote, err := range s.session.Tools(ctx, nil) {
		if err != nil {
			return nil, fmt.Errorf("mcp server %s: listing tools: %w", s.name, err)
		}
		tools = append(tools, tool.Tool{
			Name:        toolName(s.name, remote.Name),
			Description: remote.Description,
			Parameters:  schemaOf(remote.InputSchema),
			Run: func(ctx context.Context, input json.RawMessage) tool.Result {
				return s.Call(ctx, remote.Name, input)
			},
		})
	}
	return tools, nil
}

func (s *Session) Call(ctx context.Context, name string, input json.RawMessage) tool.Result {
	var args map[string]any
	if len(input) > 0 {
		if err := json.Unmarshal(input, &args); err != nil {
			return tool.Errorf("invalid input for %s: %v", name, err)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	result, err := s.session.CallTool(ctx, &sdk.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		return tool.Errorf("mcp server %s: %v", s.name, err)
	}
	text := resultText(result)
	if len(text) > maxResultBytes {
		text = fmt.Sprintf("%s\n\n[... truncated, %d more bytes ...]", text[:maxResultBytes], len(text)-maxResultBytes)
	}
	return tool.Result{Text: text, IsError: result.IsError}
}

func resultText(result *sdk.CallToolResult) string {
	var parts []string
	for _, content := range result.Content {
		if text, ok := content.(*sdk.TextContent); ok {
			parts = append(parts, text.Text)
		} else {
			parts = append(parts, fmt.Sprintf("[%T content omitted]", content))
		}
	}
	if len(parts) == 0 && result.StructuredContent != nil {
		if raw, err := json.Marshal(result.StructuredContent); err == nil {
			return string(raw)
		}
	}
	return strings.Join(parts, "\n")
}

func schemaOf(inputSchema any) tool.Schema {
	schema := tool.Schema{Properties: map[string]any{}}
	object, _ := inputSchema.(map[string]any)
	if properties, ok := object["properties"].(map[string]any); ok {
		schema.Properties = properties
	}
	required, _ := object["required"].([]any)
	for _, name := range required {
		if s, ok := name.(string); ok {
			schema.Required = append(schema.Required, s)
		}
	}
	return schema
}

var unsafeNameChars = regexp.MustCompile(`[^a-zA-Z0-9_-]`)

// Model providers accept only this alphabet in a tool name, and at most 64 characters.
func toolName(server, name string) string {
	full := unsafeNameChars.ReplaceAllString(server+"_"+name, "_")
	if len(full) > 64 {
		full = full[:64]
	}
	return full
}

var envReference = regexp.MustCompile(`\{env:([A-Za-z_][A-Za-z0-9_]*)\}`)

func expandHeaders(headers map[string]string, getenv func(string) string) (map[string]string, error) {
	out := make(map[string]string, len(headers))
	for name, value := range headers {
		var missing string
		out[name] = envReference.ReplaceAllStringFunc(value, func(ref string) string {
			variable := envReference.FindStringSubmatch(ref)[1]
			resolved := getenv(variable)
			if resolved == "" {
				missing = variable
			}
			return resolved
		})
		if missing != "" {
			return nil, fmt.Errorf("header %s needs %s, which is not set -- grant the credential in the routine's frontmatter", name, missing)
		}
	}
	return out, nil
}

type headerTransport struct {
	headers map[string]string
	next    http.RoundTripper
}

func (t headerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	for name, value := range t.headers {
		req.Header.Set(name, value)
	}
	return t.next.RoundTrip(req)
}
