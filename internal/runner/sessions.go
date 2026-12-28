package runner

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/steadyspacecorp/openroutines/internal/run"
	"github.com/steadyspacecorp/openroutines/internal/scrub"
)

func FormatUsage(u *Usage) string {
	if u == nil {
		return "usage unavailable"
	}
	parts := []string{fmt.Sprintf("%s input", formatUsageTokens(u.Input)), fmt.Sprintf("%s output", formatUsageTokens(u.Output))}
	if u.Reasoning > 0 {
		parts = append(parts, fmt.Sprintf("%s reasoning", formatUsageTokens(u.Reasoning)))
	}
	if u.CostReported > 0 {
		parts = append(parts, fmt.Sprintf("~$%.2f reported", u.CostReported))
	}
	return strings.Join(parts, " · ")
}

func formatUsageTokens(n int64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 1_000:
		return fmt.Sprintf("%.1fk", float64(n)/1_000)
	default:
		return fmt.Sprintf("%d", n)
	}
}

type Usage = run.Tokens

type Capture struct {
	Usage   *Usage
	Failure string
}

type sessionExport struct {
	id  string
	raw []byte
}

// Pi repeats the transcript in agent_end. Only message_end contributes
// usage, and only a final assistant stop followed by non-aborted settlement completes an attempt.
const maxEvent = 32 << 20

type piStream struct {
	echo     io.Writer
	line     []byte
	bad      bool
	ended    bool
	settled  bool
	last     string
	usage    *Usage
	failure  string
	export   bool
	messages []json.RawMessage
	size     int
}

func (s *piStream) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 && !s.bad {
		part, rest, complete := bytes.Cut(p, []byte{'\n'})
		if len(s.line)+len(part) > maxEvent {
			s.bad = true
			break
		}
		s.line = append(s.line, part...)
		if complete {
			s.consume(s.line)
			s.line = s.line[:0]
		}
		p = rest
	}
	return n, nil
}

type piMessage struct {
	Role    string `json:"role"`
	Stop    string `json:"stopReason"`
	Error   string `json:"errorMessage"`
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
	Usage *struct {
		Input      int64
		Output     int64
		CacheRead  int64
		CacheWrite int64
		Cost       struct{ Total float64 }
	} `json:"usage"`
}

func (s *piStream) consume(line []byte) {
	if len(bytes.TrimSpace(line)) == 0 {
		return
	}
	var event struct {
		Type    string          `json:"type"`
		Aborted *bool           `json:"aborted"`
		Message json.RawMessage `json:"message"`
	}
	if json.Unmarshal(line, &event) != nil || event.Type == "" || s.settled {
		s.bad = true
		return
	}
	switch event.Type {
	case "agent_start":
		s.ended = false
		s.last = ""
		s.failure = ""
	case "agent_settled":
		if !s.ended || event.Aborted == nil {
			s.bad = true
			return
		}
		s.settled = true
		if *event.Aborted {
			s.failure = "Pi aborted the attempt"
		}
	case "agent_end":
		s.ended = true
	case "message_end":
		if s.ended {
			s.bad = true
			return
		}
		var header struct {
			Role string `json:"role"`
		}
		if json.Unmarshal(event.Message, &header) != nil || header.Role == "" {
			s.bad = true
			return
		}
		s.saveMessage(event.Message)
		if header.Role != "assistant" {
			s.last = ""
			return
		}
		var msg piMessage
		if json.Unmarshal(event.Message, &msg) != nil {
			s.bad = true
			return
		}
		s.last = msg.Stop
		if msg.Stop == "error" || msg.Error != "" {
			s.failure = "Pi provider error"
			if msg.Error != "" {
				s.failure += ": " + scrub.Redacted(msg.Error)
			}
		}
		if u := msg.Usage; u != nil {
			if s.usage == nil {
				s.usage = &Usage{}
			}
			s.usage.Input += u.Input
			s.usage.Output += u.Output
			s.usage.CacheRead += u.CacheRead
			s.usage.CacheWrite += u.CacheWrite
			s.usage.CostReported += u.Cost.Total
		}
		if s.echo != nil {
			for _, part := range msg.Content {
				if part.Type == "text" {
					_, _ = fmt.Fprintln(s.echo, part.Text)
				}
			}
		}
	case "error", "agent_error":
		s.failure = "Pi reported an error"
	}
}

func (s *piStream) saveMessage(raw json.RawMessage) {
	if !s.export {
		return
	}
	s.size += len(raw)
	if s.size > maxEvent {
		s.messages = nil
		s.export = false
		return
	}
	s.messages = append(s.messages, raw)
}

func (s *piStream) finish() Capture {
	if len(s.line) > 0 && !s.bad {
		s.consume(s.line)
	}
	failure := s.failure
	if failure == "" {
		switch {
		case s.bad:
			failure = "invalid or oversized Pi event stream"
		case !s.settled:
			failure = "Pi exited before agent_settled"
		case s.last != "stop":
			failure = fmt.Sprintf("Pi did not finish its last assistant turn (stopReason %q)", scrub.Redacted(s.last))
		}
	}
	return Capture{Usage: s.usage, Failure: failure}
}

func (s *piStream) persist(routineName, runID, attemptID string, log *slog.Logger) {
	if os.Getenv(EnvSessionDir) == "" {
		return
	}
	if !s.export {
		log.Warn("Pi session exceeded export limit")
		return
	}
	if len(s.messages) == 0 {
		return
	}
	raw, err := json.Marshal(map[string]any{"messages": s.messages})
	if err != nil {
		log.Warn("could not encode Pi session", "error", err)
		return
	}
	exportSessions([]sessionExport{{id: "pi_" + attemptID, raw: raw}}, routineName, runID, log)
}

// Operator storage is wired where the container is defined, not in the repo;
// exports land there whatever the attempt's outcome.
const EnvSessionDir = "OPENROUTINES_SESSION_DIR"

const sessionTimestampLayout = "20060102T150405Z"

func exportSessions(exports []sessionExport, routineName, runID string, log *slog.Logger) {
	root := os.Getenv(EnvSessionDir)
	if root == "" || len(exports) == 0 {
		return
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		log.Warn("session dir not writable -- sessions not preserved", "dir", root, "error", err)
		return
	}
	timestamp := time.Now().UTC().Format(sessionTimestampLayout)
	var firstErr error
	for _, s := range exports {
		name := strings.Join([]string{timestamp, routineName, runID, filepath.Base(s.id)}, "_") + ".json"
		if err := os.WriteFile(filepath.Join(root, name), s.raw, 0o600); err != nil {
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	if firstErr != nil {
		log.Warn("sessions exported incompletely", "dir", root, "error", firstErr)
	}
}
