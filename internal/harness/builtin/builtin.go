// Package builtin holds the tools every run can be given: a shell, file
// reading and editing, search, web access, and skill loading.
package builtin

import (
	"github.com/steadyspacecorp/openroutines/internal/harness/contract"
	"github.com/steadyspacecorp/openroutines/internal/harness/tool"
)

type Config struct {
	Workspace Workspace
	// ShellEnv is the environment of commands the shell tool starts.
	ShellEnv []string
	Search   Searcher
	Grants   contract.Grants
}

// Tools returns the tools a run's grants allow. Scoping is by absence: an
// ungranted tool is not in the list, so the model has nothing to call.
func Tools(cfg Config) []tool.Tool {
	readers := []tool.Tool{readTool(cfg.Workspace), globTool(cfg.Workspace), grepTool(cfg.Workspace)}
	if cfg.Grants.ReadOnly {
		return readers
	}
	tools := append([]tool.Tool{shellTool(cfg.Workspace, cfg.ShellEnv)}, readers...)
	tools = append(tools, writeTool(cfg.Workspace), editTool(cfg.Workspace))
	if cfg.Grants.Webfetch {
		tools = append(tools, webfetchTool())
	}
	if cfg.Grants.Websearch && cfg.Search != nil {
		tools = append(tools, websearchTool(cfg.Search))
	}
	if len(cfg.Grants.Skills) > 0 {
		tools = append(tools, skillTool(cfg.Workspace, cfg.Grants.Skills))
	}
	return tools
}
