package loop

import (
	"charm.land/fantasy"
)

const (
	// Without per-model window sizes this is a cost ceiling, not a fit check:
	// large-window models stop paying to resend old tool output past this
	// point, and a model whose window is smaller is caught by the provider's
	// own rejection instead.
	pruneAbovePromptTokens = 250_000
	// About three steps of full tool output: what the model is working from
	// right now.
	keepRecentMessages = 6
	// A run that overflows again and again is not being rescued by compaction.
	maxCompactions = 8

	clearedOutput = "[output cleared to keep the conversation within the context window -- run the tool again if you need it]"

	summaryRequest = `The conversation has outgrown the context window, so everything above is about to be dropped. Write the summary you will continue from. Do not call tools.

Cover: what the routine asked for; what you have done, including every external action already taken (so nothing is done twice) and every change already written under knowledge/; what you found that the remaining work depends on, with exact names, ids, links and paths; and what remains, in order.`

	summaryPreamble = "\n\n---\n\nYou have already been working on this routine. The earlier conversation outgrew the context window and was replaced by your own summary of it, below. Do not repeat completed work: continue from where the summary leaves off, re-reading files where you need detail.\n\n"
)

// history is the conversation after the system prompt: the routine's prompt,
// then each step's assistant and tool messages. The loop owns it, rather than
// the model library, so that it can be shrunk while a run is in progress.
type history struct {
	messages []fantasy.Message
}

func newHistory(prompt string) *history {
	return &history{messages: []fantasy.Message{fantasy.NewUserMessage(prompt)}}
}

func (h *history) append(messages ...fantasy.Message) {
	h.messages = append(h.messages, messages...)
}

// clearToolOutput replaces the output of tool calls in all but the newest
// keep messages, and reports whether that changed anything. The calls
// themselves stay, so the model still sees what it did, and each cleared
// result keeps its place: providers require every call to have its result.
func (h *history) clearToolOutput(keep int) bool {
	changed := false
	for i := 0; i < len(h.messages)-keep; i++ {
		message := &h.messages[i]
		if message.Role != fantasy.MessageRoleTool {
			continue
		}
		var parts []fantasy.MessagePart
		for j, part := range message.Content {
			result, ok := fantasy.AsMessagePart[fantasy.ToolResultPart](part)
			if !ok || isCleared(result) {
				continue
			}
			if parts == nil {
				// Step results handed to the transcript share this backing array.
				parts = append([]fantasy.MessagePart(nil), message.Content...)
			}
			result.Output = fantasy.ToolResultOutputContentText{Text: clearedOutput}
			parts[j] = result
			changed = true
		}
		if parts != nil {
			message.Content = parts
		}
	}
	return changed
}

func isCleared(result fantasy.ToolResultPart) bool {
	text, ok := result.Output.(fantasy.ToolResultOutputContentText)
	return ok && text.Text == clearedOutput
}

// restartFrom drops the conversation and begins again from the routine's
// prompt and the model's summary of its own work.
func (h *history) restartFrom(prompt, summary string) {
	h.messages = []fantasy.Message{fantasy.NewUserMessage(prompt + summaryPreamble + summary)}
}
