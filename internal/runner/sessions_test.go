package runner

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steadyspacecorp/openroutines/internal/scrub"
)

const stopped = `{"type":"message_end","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"complete"}],"usage":{"input":4,"output":2,"cacheRead":3,"cacheWrite":1,"cost":{"total":0.125}}}}`
const usedTool = `{"type":"message_end","message":{"role":"assistant","stopReason":"toolUse","usage":{"input":5,"output":7}}}`
const endEvent = `{"type":"agent_end"}
{"type":"agent_settled","aborted":false}`

func TestPiStream(t *testing.T) {
	var echo bytes.Buffer
	s := piStream{echo: &echo}
	raw := strings.Join([]string{usedTool, `{"type":"message_end","message":{"role":"toolResult","content":"not echoed"}}`, stopped, `{"type":"turn_end"}`, endEvent}, "\n")
	for _, b := range []byte(raw) {
		_, _ = s.Write([]byte{b})
	}
	c := s.finish()
	if c.Failure != "" || c.Usage == nil || *c.Usage != (Usage{Input: 9, Output: 9, CacheRead: 3, CacheWrite: 1, CostReported: 0.125}) || echo.String() != "complete\n" {
		t.Fatalf("capture=%+v, usage=%+v, echo=%s", c, c.Usage, echo.String())
	}
}

func TestPiStreamFailsClosed(t *testing.T) {
	release := scrub.RegisterEphemeral("provider", "sensitive-value")
	defer release()
	for _, raw := range []string{"", endEvent, stopped, stopped + "\n" + `{"type":"agent_end"}`, stopped + "\n" + strings.Replace(endEvent, "false", "true", 1), stopped + "\n{", usedTool + "\n" + endEvent, stopped + "\n" + usedTool + "\n" + endEvent, stopped + "\n" + endEvent + "\n" + stopped,
		`{"type":"message_end","message":{"role":"assistant","stopReason":"error","errorMessage":"sensitive-value"}}` + "\n" + endEvent,
		`{"type":"message_end","message":{"role":"assistant","stopReason":"length"}}` + "\n" + endEvent,
		`{"type":"message_end","message":{"role":"assistant","stopReason":"aborted"}}` + "\n" + endEvent} {
		var s piStream
		_, _ = s.Write([]byte(raw))
		if c := s.finish(); c.Failure == "" || strings.Contains(c.Failure, "sensitive-value") {
			t.Errorf("unexpected result for %s: %q", raw, c.Failure)
		}
	}
}

func TestPiSessionExports(t *testing.T) {
	root := t.TempDir()
	t.Setenv(EnvSessionDir, root)
	s := piStream{export: true}
	_, _ = s.Write([]byte(stopped + "\n" + endEvent + "\n"))
	_ = s.finish()
	for _, id := range []string{"attempt_01", "attempt_02"} {
		s.persist("daily", "run_1", id, discardLog)
	}
	matches, _ := filepath.Glob(filepath.Join(root, "*_daily_run_1_pi_attempt_*.json"))
	if len(matches) != 2 {
		t.Fatalf("exported sessions: %v", matches)
	}
	info, err := os.Stat(matches[0])
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatal("unexpected export permissions")
	}
	if raw, err := os.ReadFile(matches[0]); err != nil || !bytes.Contains(raw, []byte(`"stopReason":"stop"`)) {
		t.Fatal("missing session data")
	}
	t.Setenv(EnvSessionDir, "")
	s.persist("daily", "run_1", "attempt_03", discardLog)
	s.size = maxEvent
	s.saveMessage([]byte("{}"))
	if s.export || len(s.messages) > 0 {
		t.Fatal("oversized session retained")
	}
}
