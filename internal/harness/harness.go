// Package harness is the model process: the program the supervisor starts
// inside an attempt's sandbox to carry out one routine. It reads the spec the
// supervisor staged, runs the model loop with the tools the routine was
// granted, and leaves a record and transcript for the supervisor to read.
//
// It is a separate binary from the supervisor so that the model and MCP
// libraries it links never load into the process holding the agent's keys.
package harness

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"

	"github.com/steadyspacecorp/openroutines/internal/harness/builtin"
	"github.com/steadyspacecorp/openroutines/internal/harness/contract"
	"github.com/steadyspacecorp/openroutines/internal/harness/loop"
	"github.com/steadyspacecorp/openroutines/internal/harness/mcp"
	"github.com/steadyspacecorp/openroutines/internal/harness/provider"
	"github.com/steadyspacecorp/openroutines/internal/harness/tool"
)

const (
	exitOK = iota
	exitRunFailed
	exitNoRecord
)

// Main runs the attempt staged in the working directory and returns the
// process exit code. The record, not the exit code, is what the supervisor
// judges a run by; the code only distinguishes a run that could not report.
func Main(stdout, stderr io.Writer) int {
	workspace, err := os.Getwd()
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "openroutines-harness:", err)
		return exitNoRecord
	}
	spec, err := contract.ReadSpec(workspace)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "openroutines-harness: no attempt is staged here:", err)
		return exitNoRecord
	}
	log := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: logLevel(spec.LogLevel)}))

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	transcript := run(ctx, workspace, spec, stdout, log)
	if failure := transcript.Record.Failure; failure != nil {
		log.Error("run failed", "kind", failure.Kind, "error", failure.Message)
	}
	if err := contract.WriteJSON(workspace, contract.TranscriptFile, transcript); err != nil {
		log.Warn("transcript not written", "error", err)
	}
	if err := contract.WriteJSON(workspace, contract.RecordFile, transcript.Record); err != nil {
		log.Error("run record not written", "error", err)
		return exitNoRecord
	}
	if transcript.Record.Failure != nil {
		return exitRunFailed
	}
	return exitOK
}

func run(ctx context.Context, workspace string, spec contract.Spec, stdout io.Writer, log *slog.Logger) contract.Transcript {
	failed := func(kind contract.FailureKind, err error) contract.Transcript {
		return contract.Transcript{
			Model: spec.Model, Effort: spec.Effort, System: spec.System, Prompt: spec.Prompt,
			Record: contract.Record{Failure: &contract.Failure{Kind: kind, Message: err.Error()}},
		}
	}

	model, err := provider.Open(ctx, spec, os.Getenv)
	if err != nil {
		failure := provider.Classify(err)
		return failed(failure.Kind, err)
	}

	tools := builtin.Tools(builtin.Config{
		Workspace: builtin.Workspace{Root: workspace},
		ShellEnv:  shellEnv(os.Environ(), spec),
		Search:    exaSearch(os.Getenv),
		Grants:    spec.Grants,
	})
	if !spec.Grants.ReadOnly {
		for _, server := range spec.Grants.MCP {
			session, err := mcp.Connect(ctx, server, os.Getenv)
			if err != nil {
				return failed(contract.FailureMCP, err)
			}
			defer session.Close()
			remote, err := session.Tools(ctx)
			if err != nil {
				return failed(contract.FailureMCP, err)
			}
			tools = append(tools, remote...)
		}
	}
	if err := uniqueNames(tools); err != nil {
		return failed(contract.FailureSetup, err)
	}
	log.Debug("run starting", "model", spec.Model, "tools", len(tools))

	return loop.Run{Spec: spec, Model: model, Tools: tools, Out: stdout, Log: log}.Do(ctx)
}

// shellEnv is the harness's environment without the model provider's key:
// the harness needs it to call the provider, and nothing the model runs does.
func shellEnv(environ []string, spec contract.Spec) []string {
	providerName, _, _ := strings.Cut(spec.Model, "/")
	withheld := provider.KeyVariable(providerName) + "="
	return slices.DeleteFunc(slices.Clone(environ), func(kv string) bool {
		return strings.HasPrefix(kv, withheld)
	})
}

func uniqueNames(tools []tool.Tool) error {
	seen := map[string]bool{}
	for _, t := range tools {
		if seen[t.Name] {
			return fmt.Errorf("two tools are named %q -- rename one of the MCP servers that provide it", t.Name)
		}
		seen[t.Name] = true
	}
	return nil
}

func logLevel(name string) slog.Level {
	var level slog.Level
	if err := level.UnmarshalText([]byte(name)); err != nil {
		return slog.LevelInfo
	}
	return level
}
