package config

import (
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/steadyspacecorp/openroutines/internal/creds"
)

// MCPServer is a remote MCP server a routine can be granted by name.
type MCPServer struct {
	URL string `yaml:"url"`
	// Credential names a stored credential sent as a bearer token. A routine
	// that grants the server must also grant the credential.
	Credential string `yaml:"credential,omitempty"`
	// Headers is for servers that do not take a bearer token. Values refer to
	// credentials as {env:NAME}, never hold them.
	Headers map[string]string `yaml:"headers,omitempty"`
}

// Provider configures a model provider that is not built in, or redirects one
// that is, to an OpenAI-compatible endpoint.
type Provider struct {
	BaseURL string `yaml:"base_url"`
}

var EffortPattern = regexp.MustCompile(`^[a-z0-9-]+$`)

func (a *Agent) MCPServerNames() []string { return slices.Sorted(maps.Keys(a.MCP)) }

func (a *Agent) ProviderBaseURL(id string) string { return a.Providers[id].BaseURL }

// RequestHeaders are the headers sent to the server, with credentials still
// as {env:NAME} references for the model process to expand.
func (s MCPServer) RequestHeaders() map[string]string {
	headers := maps.Clone(s.Headers)
	if s.Credential != "" {
		if headers == nil {
			headers = map[string]string{}
		}
		headers["Authorization"] = "Bearer {env:" + strings.ToUpper(s.Credential) + "}"
	}
	return headers
}

var MCPServerNamePattern = regexp.MustCompile(`^[a-z0-9]+([_-][a-z0-9]+)*$`)

func (a *Agent) harnessProblems() []string {
	var out []string
	for _, name := range a.MCPServerNames() {
		server := a.MCP[name]
		if !MCPServerNamePattern.MatchString(name) {
			out = append(out, fmt.Sprintf("mcp server name %q must be lowercase alphanumerics with hyphens or underscores", name))
		}
		if !isHTTPURL(server.URL) {
			out = append(out, fmt.Sprintf("mcp server %q needs an http(s) url -- only remote servers are supported", name))
		}
		if server.Credential != "" && !creds.NamePattern.MatchString(server.Credential) {
			out = append(out, fmt.Sprintf("mcp server %q: credential %q must name a stored credential in lowercase snake_case", name, server.Credential))
		}
		if _, clash := server.Headers["Authorization"]; clash && server.Credential != "" {
			out = append(out, fmt.Sprintf("mcp server %q sets both credential and an Authorization header -- keep one", name))
		}
	}
	for _, id := range slices.Sorted(maps.Keys(a.Providers)) {
		if !isHTTPURL(a.Providers[id].BaseURL) {
			out = append(out, fmt.Sprintf("provider %q needs an http(s) base_url", id))
		}
	}
	return out
}

func isHTTPURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

func MCPSnippet(name, serverURL, credential string) string {
	if credential == "" {
		return fmt.Sprintf("mcp: { %s: { url: %s } }", name, serverURL)
	}
	return fmt.Sprintf("mcp: { %s: { url: %s, credential: %s } }", name, serverURL, credential)
}

func AddMCPServer(dir, name, serverURL, credential string) error {
	agent, err := Load(dir)
	if err != nil {
		return err
	}
	if _, exists := agent.MCP[name]; exists {
		return fmt.Errorf("mcp server %q is already defined in %s", name, FileName)
	}
	if agent.MCP == nil {
		agent.MCP = map[string]MCPServer{}
	}
	agent.MCP[name] = MCPServer{URL: serverURL, Credential: credential}
	return agent.Save(dir)
}
