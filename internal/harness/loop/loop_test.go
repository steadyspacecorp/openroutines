package loop

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"

	"charm.land/fantasy"
	"charm.land/fantasy/providers/anthropic"

	"github.com/steadyspacecorp/openroutines/internal/harness/contract"
	"github.com/steadyspacecorp/openroutines/internal/harness/provider"
	"github.com/steadyspacecorp/openroutines/internal/harness/tool"
)

// scriptedModel answers each call with the next scripted step and remembers
// what it was sent.
type scriptedModel struct {
	fantasy.LanguageModel
	steps []scriptedStep
	calls []fantasy.Call
}

type scriptedStep struct {
	parts []fantasy.StreamPart
	err   error
}

func (m *scriptedModel) Stream(_ context.Context, call fantasy.Call) (fantasy.StreamResponse, error) {
	step := m.steps[len(m.calls)]
	m.calls = append(m.calls, call)
	if step.err != nil {
		return nil, step.err
	}
	return func(yield func(fantasy.StreamPart) bool) {
		for _, part := range step.parts {
			if !yield(part) {
				return
			}
		}
	}, nil
}

func (m *scriptedModel) Provider() string { return "scripted" }
func (m *scriptedModel) Model() string    { return "scripted" }

func says(text string, finish fantasy.FinishReason, usage fantasy.Usage) []fantasy.StreamPart {
	return []fantasy.StreamPart{
		{Type: fantasy.StreamPartTypeTextStart, ID: "t"},
		{Type: fantasy.StreamPartTypeTextDelta, ID: "t", Delta: text},
		{Type: fantasy.StreamPartTypeTextEnd, ID: "t"},
		{Type: fantasy.StreamPartTypeFinish, FinishReason: finish, Usage: usage},
	}
}

func callsEcho(id, input string, usage fantasy.Usage) []fantasy.StreamPart {
	return []fantasy.StreamPart{
		{Type: fantasy.StreamPartTypeToolCall, ID: id, ToolCallName: "echo", ToolCallInput: input},
		{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonToolCalls, Usage: usage},
	}
}

func echoTool() tool.Tool {
	return tool.New("echo", "Echo the text back.",
		tool.Schema{Properties: map[string]any{"text": tool.String("text")}, Required: []string{"text"}},
		func(_ context.Context, in struct {
			Text string `json:"text"`
		}) (string, error) {
			return "echo: " + in.Text, nil
		})
}

func run(model *provider.Model, out io.Writer) contract.Transcript {
	return Run{
		Spec:  contract.Spec{Model: "scripted/scripted", System: "be brief", Prompt: "do the routine"},
		Model: model,
		Tools: []tool.Tool{echoTool()},
		Out:   out,
		Log:   slog.New(slog.DiscardHandler),
	}.Do(context.Background())
}

func TestRunExecutesToolCallsUntilTheModelStops(t *testing.T) {
	model := &scriptedModel{steps: []scriptedStep{
		{parts: callsEcho("call_1", `{"text":"hi"}`, fantasy.Usage{InputTokens: 100, OutputTokens: 10, CacheReadTokens: 5})},
		{parts: says("all done", fantasy.FinishReasonStop, fantasy.Usage{InputTokens: 120, OutputTokens: 4, ReasoningTokens: 2, CacheCreationTokens: 7})},
	}}
	var out bytes.Buffer
	transcript := run(&provider.Model{LanguageModel: model}, &out)

	record := transcript.Record
	if record.Failure != nil || record.Finish != contract.FinishStop {
		t.Fatalf("record = %+v", record)
	}
	if want := (contract.Usage{Input: 220, Output: 14, Reasoning: 2, CacheRead: 5, CacheWrite: 7}); *record.Usage != want {
		t.Errorf("usage = %+v, want %+v", *record.Usage, want)
	}
	if out.String() != "all done\n" {
		t.Errorf("output = %q", out.String())
	}
	if len(transcript.Steps) != 2 || len(transcript.Steps[0].ToolCalls) != 1 {
		t.Fatalf("steps = %+v", transcript.Steps)
	}
	if got := transcript.Steps[0].ToolCalls[0]; got.Name != "echo" || got.Output != "echo: hi" || got.IsError {
		t.Errorf("tool call = %+v", got)
	}

	if len(model.calls) != 2 {
		t.Fatalf("model was called %d times", len(model.calls))
	}
	if sent, _ := json.Marshal(model.calls[1].Prompt); !strings.Contains(string(sent), "echo: hi") {
		t.Errorf("the tool result was not sent back to the model: %s", sent)
	}
	if len(model.calls[0].Tools) != 1 || model.calls[0].Tools[0].GetName() != "echo" {
		t.Errorf("tools offered = %+v", model.calls[0].Tools)
	}
}

func TestRunReportsAFailedToolCallToTheModelAndCarriesOn(t *testing.T) {
	model := &scriptedModel{steps: []scriptedStep{
		{parts: callsEcho("call_1", `{"text":7}`, fantasy.Usage{})},
		{parts: says("recovered", fantasy.FinishReasonStop, fantasy.Usage{})},
	}}
	transcript := run(&provider.Model{LanguageModel: model}, io.Discard)
	if transcript.Record.Failure != nil || transcript.Record.Finish != contract.FinishStop {
		t.Fatalf("record = %+v", transcript.Record)
	}
	if got := transcript.Steps[0].ToolCalls[0]; !got.IsError || !strings.Contains(got.Output, "invalid input") {
		t.Errorf("tool call = %+v", got)
	}
}

func TestRunKeepsUsageAndClassifiesAProviderFailure(t *testing.T) {
	model := &scriptedModel{steps: []scriptedStep{
		{parts: callsEcho("call_1", `{"text":"hi"}`, fantasy.Usage{InputTokens: 50, OutputTokens: 5})},
		{err: &fantasy.ProviderError{Message: "invalid x-api-key", StatusCode: 401}},
	}}
	transcript := run(&provider.Model{LanguageModel: model}, io.Discard)

	failure := transcript.Record.Failure
	if failure == nil || failure.Kind != contract.FailureAuth || !strings.Contains(failure.Message, "invalid x-api-key") {
		t.Fatalf("failure = %+v", failure)
	}
	if transcript.Record.Usage == nil || transcript.Record.Usage.Input != 50 {
		t.Errorf("tokens spent before the failure were lost: %+v", transcript.Record.Usage)
	}
}

func TestRunReportsAnUnfinishedLastStep(t *testing.T) {
	model := &scriptedModel{steps: []scriptedStep{
		{parts: says("cut off", fantasy.FinishReasonLength, fantasy.Usage{})},
	}}
	transcript := run(&provider.Model{LanguageModel: model}, io.Discard)
	if transcript.Record.Finish != "length" {
		t.Errorf("finish = %q, want the reason the supervisor judges by", transcript.Record.Finish)
	}
}

func TestCacheMarkersCoverTheSystemPromptAndNewestMessagesOnly(t *testing.T) {
	model := &scriptedModel{steps: []scriptedStep{
		{parts: callsEcho("call_1", `{"text":"a"}`, fantasy.Usage{})},
		{parts: callsEcho("call_2", `{"text":"b"}`, fantasy.Usage{})},
		{parts: says("done", fantasy.FinishReasonStop, fantasy.Usage{})},
	}}
	marker := anthropic.NewProviderCacheControlOptions(&anthropic.ProviderCacheControlOptions{
		CacheControl: anthropic.CacheControl{Type: "ephemeral"},
	})
	run(&provider.Model{LanguageModel: model, CacheMarker: marker}, io.Discard)

	for i, call := range model.calls {
		marked := 0
		for _, message := range call.Prompt {
			if anthropic.GetCacheControl(message.ProviderOptions) != nil {
				marked++
			}
		}
		if marked == 0 || marked > 3 {
			t.Errorf("call %d carried %d cache markers across %d messages -- want the system prompt and the last two", i, marked, len(call.Prompt))
		}
		if anthropic.GetCacheControl(call.Prompt[0].ProviderOptions) == nil {
			t.Errorf("call %d did not mark the system prompt", i)
		}
	}
}

func sent(t *testing.T, call fantasy.Call) string {
	t.Helper()
	raw, err := json.Marshal(call.Prompt)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func toolSteps(n int, last fantasy.Usage) []scriptedStep {
	steps := make([]scriptedStep, n)
	for i := range steps {
		usage := fantasy.Usage{InputTokens: 1000}
		if i == n-1 {
			usage = last
		}
		steps[i] = scriptedStep{parts: callsEcho(fmt.Sprintf("call_%d", i+1), fmt.Sprintf(`{"text":"s%d"}`, i+1), usage)}
	}
	return steps
}

var overflow = &fantasy.ProviderError{Message: "prompt is too long", StatusCode: 400, ContextTooLargeErr: true}

func TestOldToolOutputIsClearedOnceThePromptGrowsLarge(t *testing.T) {
	// Providers count cached prompt tokens separately; the prompt's size is the sum.
	large := fantasy.Usage{InputTokens: 10_000, CacheReadTokens: pruneAbovePromptTokens}
	model := &scriptedModel{steps: append(toolSteps(5, large),
		scriptedStep{parts: says("done", fantasy.FinishReasonStop, fantasy.Usage{})})}
	transcript := run(&provider.Model{LanguageModel: model}, io.Discard)
	if transcript.Record.Failure != nil {
		t.Fatalf("record = %+v", transcript.Record)
	}

	before, after := sent(t, model.calls[4]), sent(t, model.calls[5])
	if strings.Contains(before, clearedOutput) {
		t.Errorf("output was cleared before the prompt grew large")
	}
	if strings.Contains(after, "echo: s1") || strings.Contains(after, "echo: s2") {
		t.Errorf("old tool output was still sent: %s", after)
	}
	if !strings.Contains(after, "echo: s5") || !strings.Contains(after, "echo: s3") {
		t.Errorf("recent tool output was cleared too: %s", after)
	}
	if got := strings.Count(after, `"call_1"`); got != 2 {
		t.Errorf("call_1 appears %d times, want its call and its result both kept", got)
	}
	if got := transcript.Steps[0].ToolCalls[0].Output; got != "echo: s1" {
		t.Errorf("the transcript lost the real output: %q", got)
	}
}

func TestOverflowIsFirstMetByClearingOldToolOutput(t *testing.T) {
	model := &scriptedModel{steps: append(toolSteps(5, fantasy.Usage{InputTokens: 1000}),
		scriptedStep{err: overflow},
		scriptedStep{parts: says("done", fantasy.FinishReasonStop, fantasy.Usage{})})}
	transcript := run(&provider.Model{LanguageModel: model}, io.Discard)

	if transcript.Record.Failure != nil || transcript.Record.Finish != contract.FinishStop {
		t.Fatalf("record = %+v", transcript.Record)
	}
	for _, step := range transcript.Steps {
		if step.Summary {
			t.Errorf("the run was summarized when clearing old output was enough")
		}
	}
	retried := sent(t, model.calls[6])
	if strings.Contains(retried, "echo: s1") || !strings.Contains(retried, "echo: s5") {
		t.Errorf("the retried request was not pruned: %s", retried)
	}
}

func TestOverflowWithNothingLeftToClearContinuesFromASummary(t *testing.T) {
	model := &scriptedModel{steps: []scriptedStep{
		{parts: callsEcho("call_1", `{"text":"hi"}`, fantasy.Usage{InputTokens: 100})},
		{err: overflow},
		{parts: says("SUMMARY: echoed hi, report remains", fantasy.FinishReasonStop, fantasy.Usage{InputTokens: 60, OutputTokens: 9})},
		{parts: says("report sent", fantasy.FinishReasonStop, fantasy.Usage{InputTokens: 30})},
	}}
	var out bytes.Buffer
	transcript := run(&provider.Model{LanguageModel: model}, &out)

	if transcript.Record.Failure != nil || transcript.Record.Finish != contract.FinishStop {
		t.Fatalf("record = %+v", transcript.Record)
	}
	if len(transcript.Steps) != 3 || !transcript.Steps[1].Summary || transcript.Steps[2].Summary {
		t.Fatalf("steps = %+v", transcript.Steps)
	}
	if transcript.Record.Usage.Input != 190 || transcript.Record.Usage.Output != 9 {
		t.Errorf("usage = %+v, want the summary's tokens counted", transcript.Record.Usage)
	}
	if out.String() != "report sent\n" {
		t.Errorf("output = %q, want the summary kept out of the run's output", out.String())
	}

	summaryCall := model.calls[2]
	if summaryCall.ToolChoice == nil || *summaryCall.ToolChoice != fantasy.ToolChoiceNone || len(summaryCall.Tools) == 0 {
		t.Errorf("the summary request must define the tools and forbid calling them: choice %v, %d tools", summaryCall.ToolChoice, len(summaryCall.Tools))
	}
	if request := sent(t, summaryCall); !strings.Contains(request, "about to be dropped") || strings.Contains(request, "echo: hi") {
		t.Errorf("summary request: %s", request)
	}

	resumed := sent(t, model.calls[3])
	for _, want := range []string{"do the routine", "SUMMARY: echoed hi, report remains", "be brief"} {
		if !strings.Contains(resumed, want) {
			t.Errorf("the resumed request lacks %q: %s", want, resumed)
		}
	}
	if strings.Contains(resumed, "call_1") {
		t.Errorf("the resumed request still carries the old conversation: %s", resumed)
	}
}

func TestOverflowOnTheRoutinePromptItselfFails(t *testing.T) {
	model := &scriptedModel{steps: []scriptedStep{{err: overflow}}}
	transcript := run(&provider.Model{LanguageModel: model}, io.Discard)
	failure := transcript.Record.Failure
	if failure == nil || !strings.Contains(failure.Message, "does not fit") {
		t.Fatalf("failure = %+v", failure)
	}
	if len(model.calls) != 1 {
		t.Errorf("model was called %d times -- nothing could be compacted, so nothing should be retried", len(model.calls))
	}
}

func TestAFailedSummaryFailsTheRunAndKeepsItsUsage(t *testing.T) {
	model := &scriptedModel{steps: []scriptedStep{
		{parts: callsEcho("call_1", `{"text":"hi"}`, fantasy.Usage{InputTokens: 100})},
		{err: overflow},
		{err: overflow},
	}}
	transcript := run(&provider.Model{LanguageModel: model}, io.Discard)
	failure := transcript.Record.Failure
	if failure == nil || !strings.Contains(failure.Message, "summarizing the run") {
		t.Fatalf("failure = %+v", failure)
	}
	if transcript.Record.Usage == nil || transcript.Record.Usage.Input != 100 {
		t.Errorf("usage = %+v", transcript.Record.Usage)
	}
}

func TestRepeatedOverflowGivesUp(t *testing.T) {
	steps := []scriptedStep{{parts: callsEcho("call_1", `{"text":"hi"}`, fantasy.Usage{})}}
	for range maxCompactions + 2 {
		steps = append(steps,
			scriptedStep{err: overflow},
			scriptedStep{parts: says("summary", fantasy.FinishReasonStop, fantasy.Usage{})},
			scriptedStep{parts: callsEcho("call_n", `{"text":"again"}`, fantasy.Usage{})})
	}
	model := &scriptedModel{steps: steps}
	transcript := run(&provider.Model{LanguageModel: model}, io.Discard)
	if transcript.Record.Failure == nil {
		t.Fatalf("a run that overflows after every compaction should fail: %+v", transcript.Record)
	}
}
