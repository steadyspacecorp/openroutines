// Package loop runs one routine against a model: it sends the prompt, executes
// the tool calls the model makes, and repeats until the model stops, keeping
// the transcript and usage as it goes.
package loop

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"time"

	"charm.land/fantasy"

	"github.com/steadyspacecorp/openroutines/internal/harness/contract"
	"github.com/steadyspacecorp/openroutines/internal/harness/provider"
	"github.com/steadyspacecorp/openroutines/internal/harness/tool"
)

type Run struct {
	Spec  contract.Spec
	Model *provider.Model
	Tools []tool.Tool
	// Out receives the model's text as each step completes.
	Out io.Writer
	Log *slog.Logger
}

// session is the state of one run in progress.
type session struct {
	history    *history
	transcript contract.Transcript
	usage      contract.Usage
}

func (s *session) add(step contract.Step) {
	s.usage.Add(step.Usage)
	s.transcript.Steps = append(s.transcript.Steps, step)
}

// Do runs to completion and always returns a transcript: a run that failed
// partway still reports the steps it took and the tokens it spent.
func (r Run) Do(ctx context.Context) contract.Transcript {
	s := &session{
		history: newHistory(r.Spec.Prompt),
		transcript: contract.Transcript{
			Model:  r.Spec.Model,
			Effort: r.Spec.Effort,
			System: r.Spec.System,
			Prompt: r.Spec.Prompt,
		},
	}
	agent := fantasy.NewAgent(r.Model,
		fantasy.WithSystemPrompt(r.Spec.System),
		fantasy.WithTools(adaptAll(r.Tools)...),
	)

	err := r.work(ctx, agent, s)
	for compactions := 0; overflowed(err) && compactions < maxCompactions; compactions++ {
		if err = r.compact(ctx, agent, s); err != nil {
			break
		}
		err = r.work(ctx, agent, s)
	}

	record := &s.transcript.Record
	if len(s.transcript.Steps) > 0 {
		record.Usage = &s.usage
		record.Finish = s.transcript.Steps[len(s.transcript.Steps)-1].Finish
	}
	if err != nil {
		failure := provider.Classify(err)
		record.Failure = &failure
	}
	return s.transcript
}

// work lets the model take steps from the current history until it stops or a
// request fails.
func (r Run) work(ctx context.Context, agent fantasy.Agent, s *session) error {
	_, err := agent.Stream(ctx, fantasy.AgentStreamCall{
		Messages:        s.history.messages,
		MaxOutputTokens: r.Model.MaxOutputTokens,
		ProviderOptions: r.Model.Options,
		// The library rebuilds each step's messages from what it was first
		// given; the history is the source of truth, so that pruning done
		// between steps is what the model is actually sent.
		PrepareStep: r.prepare(func(step []fantasy.Message) []fantasy.Message {
			return append(systemMessages(step), s.history.messages...)
		}),
		OnToolCall: func(call fantasy.ToolCallContent) error {
			r.Log.Info("tool call", "tool", call.ToolName, "input", abbreviate(call.Input))
			return nil
		},
		OnRetry: r.logRetry,
		OnStepFinish: func(result fantasy.StepResult) error {
			step := r.record(result)
			s.add(step)
			s.history.append(result.Messages...)
			if step.Text != "" {
				_, _ = fmt.Fprintln(r.Out, step.Text)
			}
			r.Log.Debug("step finished", "finish", step.Finish, "input_tokens", step.Usage.Input, "output_tokens", step.Usage.Output)
			if promptTokens(step.Usage) > pruneAbovePromptTokens && s.history.clearToolOutput(keepRecentMessages) {
				r.Log.Info("cleared the output of older tool calls to keep the conversation within the context window")
			}
			return nil
		},
	})
	return err
}

// compact makes room after the provider rejected a request as too large:
// first by clearing old tool output, which costs nothing, and only when
// there is none left to clear by having the model summarize its own work.
func (r Run) compact(ctx context.Context, agent fantasy.Agent, s *session) error {
	if s.history.clearToolOutput(keepRecentMessages) {
		r.Log.Info("context window exceeded -- cleared the output of older tool calls")
		return nil
	}
	if len(s.history.messages) <= 1 {
		return fmt.Errorf("the routine's own prompt does not fit the model's context window")
	}
	// The request that just overflowed cannot carry a summary request too.
	s.history.clearToolOutput(0)

	var summary contract.Step
	_, err := agent.Stream(ctx, fantasy.AgentStreamCall{
		Messages:        append(slices.Clone(s.history.messages), fantasy.NewUserMessage(summaryRequest)),
		MaxOutputTokens: r.Model.MaxOutputTokens,
		ProviderOptions: r.Model.Options,
		// Tools stay defined because the history holds tool calls, which some
		// providers reject without their definitions; the model may not call one.
		ToolChoice:  new(fantasy.ToolChoiceNone),
		StopWhen:    []fantasy.StopCondition{fantasy.StepCountIs(1)},
		PrepareStep: r.prepare(func(step []fantasy.Message) []fantasy.Message { return step }),
		OnRetry:     r.logRetry,
		OnStepFinish: func(result fantasy.StepResult) error {
			summary = r.record(result)
			summary.Summary = true
			s.add(summary)
			return nil
		},
	})
	if err != nil {
		return fmt.Errorf("summarizing the run to fit the context window: %w", err)
	}
	if strings.TrimSpace(summary.Text) == "" {
		return fmt.Errorf("the model returned no summary when the run outgrew its context window")
	}
	s.history.restartFrom(r.Spec.Prompt, summary.Text)
	r.Log.Info("context window exceeded -- continuing from a summary of the work so far")
	return nil
}

func (r Run) logRetry(err *fantasy.ProviderError, delay time.Duration) {
	r.Log.Warn("provider request failed -- retrying", "error", err, "delay", delay)
}

func overflowed(err error) bool {
	providerErr, ok := errors.AsType[*fantasy.ProviderError](err)
	return ok && providerErr.IsContextTooLarge()
}

// Providers split the prompt across these three counters differently; their
// sum is its size everywhere.
func promptTokens(u contract.Usage) int64 { return u.Input + u.CacheRead + u.CacheWrite }

func (r Run) record(result fantasy.StepResult) contract.Step {
	step := contract.Step{
		Text:      result.Content.Text(),
		Reasoning: result.Content.ReasoningText(),
		Finish:    string(result.FinishReason),
		Usage: contract.Usage{
			Input:      result.Usage.InputTokens,
			Output:     result.Usage.OutputTokens,
			Reasoning:  result.Usage.ReasoningTokens,
			CacheRead:  result.Usage.CacheReadTokens,
			CacheWrite: result.Usage.CacheCreationTokens,
			Cost:       r.Model.Cost(result.ProviderMetadata),
		},
	}
	results := map[string]fantasy.ToolResultContent{}
	for _, toolResult := range result.Content.ToolResults() {
		results[toolResult.ToolCallID] = toolResult
	}
	for _, call := range result.Content.ToolCalls() {
		output, failed := resultText(results[call.ToolCallID])
		step.ToolCalls = append(step.ToolCalls, contract.ToolCall{
			ID:      call.ToolCallID,
			Name:    call.ToolName,
			Input:   call.Input,
			Output:  output,
			IsError: failed,
		})
	}
	return step
}

func resultText(result fantasy.ToolResultContent) (text string, failed bool) {
	switch output := result.Result.(type) {
	case fantasy.ToolResultOutputContentText:
		return output.Text, false
	case fantasy.ToolResultOutputContentError:
		if output.Error != nil {
			return output.Error.Error(), true
		}
		return "", true
	case nil:
		return "", false
	default:
		return fmt.Sprintf("[%s output omitted]", output.GetType()), false
	}
}

// prepare builds a step's messages with view and marks what to cache.
// Providers that cache only on request cache up to each marked message: the
// system prompt never changes, and the newest messages are the longest prefix
// the next step can reuse. Marking a copy keeps earlier steps' markers from
// accumulating past the provider's limit of four.
func (r Run) prepare(view func(step []fantasy.Message) []fantasy.Message) fantasy.PrepareStepFunction {
	return func(ctx context.Context, step fantasy.PrepareStepFunctionOptions) (context.Context, fantasy.PrepareStepResult, error) {
		messages := slices.Clone(view(step.Messages))
		if r.Model.CacheMarker != nil {
			for i := range messages {
				if (i == 0 && messages[i].Role == fantasy.MessageRoleSystem) || i >= len(messages)-2 {
					messages[i].ProviderOptions = r.Model.CacheMarker
				}
			}
		}
		return ctx, fantasy.PrepareStepResult{Messages: messages}, nil
	}
}

func systemMessages(step []fantasy.Message) []fantasy.Message {
	var system []fantasy.Message
	for _, message := range step {
		if message.Role == fantasy.MessageRoleSystem {
			system = append(system, message)
		}
	}
	return system
}

const maxLoggedInput = 300

func abbreviate(s string) string {
	if len(s) <= maxLoggedInput {
		return s
	}
	return s[:maxLoggedInput] + "..."
}

func adaptAll(tools []tool.Tool) []fantasy.AgentTool {
	adapted := make([]fantasy.AgentTool, len(tools))
	for i, t := range tools {
		adapted[i] = &agentTool{tool: t}
	}
	return adapted
}

// agentTool presents a tool.Tool to the model library; it is the only place
// the two meet.
type agentTool struct {
	tool    tool.Tool
	options fantasy.ProviderOptions
}

func (a *agentTool) Info() fantasy.ToolInfo {
	return fantasy.ToolInfo{
		Name:        a.tool.Name,
		Description: a.tool.Description,
		Parameters:  a.tool.Parameters.Properties,
		Required:    a.tool.Parameters.Required,
	}
}

func (a *agentTool) Run(ctx context.Context, call fantasy.ToolCall) (fantasy.ToolResponse, error) {
	input := call.Input
	if input == "" {
		input = "{}"
	}
	result := a.tool.Run(ctx, []byte(input))
	if result.IsError {
		return fantasy.NewTextErrorResponse(result.Text), nil
	}
	return fantasy.NewTextResponse(result.Text), nil
}

func (a *agentTool) ProviderOptions() fantasy.ProviderOptions { return a.options }

func (a *agentTool) SetProviderOptions(options fantasy.ProviderOptions) { a.options = options }
