package harness

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"sync"

	"github.com/steadyspacecorp/openroutines/internal/harness/builtin"
	"github.com/steadyspacecorp/openroutines/internal/harness/contract"
	"github.com/steadyspacecorp/openroutines/internal/harness/mcp"
)

const (
	exaEndpoint   = "https://mcp.exa.ai/mcp"
	exaSearchTool = "web_search_exa"
	// Optional: Exa's hosted endpoint answers without a key, at a lower rate limit.
	exaKeyVariable = "EXA_API_KEY"
)

// exaSearch backs the websearch tool with Exa's hosted MCP endpoint. The
// session opens on the first search, so a run that never searches never
// connects.
func exaSearch(getenv func(string) string) builtin.Searcher {
	endpoint := exaEndpoint
	if key := getenv(exaKeyVariable); key != "" {
		endpoint += "?exaApiKey=" + url.QueryEscape(key)
	}
	connect := sync.OnceValues(func() (*mcp.Session, error) {
		return mcp.Connect(context.Background(), contract.MCPServer{Name: "exa", URL: endpoint}, getenv)
	})
	return func(ctx context.Context, query string, results int) (string, error) {
		session, err := connect()
		if err != nil {
			return "", err
		}
		input, err := json.Marshal(map[string]any{"query": query, "numResults": results})
		if err != nil {
			return "", err
		}
		result := session.Call(ctx, exaSearchTool, input)
		if result.IsError {
			return "", fmt.Errorf("%s", result.Text)
		}
		return result.Text, nil
	}
}
