package harness

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steadyspacecorp/openroutines/internal/harness/contract"
)

// chatServer stands in for an OpenAI-compatible provider: it answers each
// request with the next scripted streaming response.
type chatServer struct {
	*httptest.Server
	responses []string
	requests  []string
	keys      []string
}

func newChatServer(t *testing.T, responses ...string) *chatServer {
	t.Helper()
	s := &chatServer{responses: responses}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if len(s.requests) >= len(s.responses) {
			http.Error(w, "unexpected request", http.StatusInternalServerError)
			return
		}
		response := s.responses[len(s.requests)]
		s.requests = append(s.requests, string(body))
		s.keys = append(s.keys, r.Header.Get("Authorization"))
		if strings.HasPrefix(response, "HTTP ") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, strings.TrimPrefix(response, "HTTP "))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, response)
	}))
	t.Cleanup(s.Close)
	return s
}

func chunk(delta, finish string, usage string) string {
	finishJSON := "null"
	if finish != "" {
		finishJSON = `"` + finish + `"`
	}
	event := fmt.Sprintf(`{"id":"c","object":"chat.completion.chunk","model":"test","choices":[{"index":0,"delta":%s,"finish_reason":%s}]%s}`, delta, finishJSON, usage)
	return "data: " + event + "\n\n"
}

func toolCallResponse(name, arguments string) string {
	call, _ := json.Marshal([]map[string]any{{
		"index": 0, "id": "call_1", "type": "function",
		"function": map[string]string{"name": name, "arguments": arguments},
	}})
	return chunk(`{"role":"assistant","tool_calls":`+string(call)+`}`, "", "") +
		chunk(`{}`, "tool_calls", `,"usage":{"prompt_tokens":100,"completion_tokens":20,"total_tokens":120}`) +
		"data: [DONE]\n\n"
}

func textResponse(text string) string {
	return chunk(fmt.Sprintf(`{"role":"assistant","content":%q}`, text), "", "") +
		chunk(`{}`, "stop", `,"usage":{"prompt_tokens":150,"completion_tokens":5,"total_tokens":155}`) +
		"data: [DONE]\n\n"
}

// stage lays out a workspace the way the supervisor does before an attempt.
func stage(t *testing.T, spec contract.Spec) string {
	t.Helper()
	workspace := t.TempDir()
	if err := spec.Write(workspace); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{contract.RecordFile, contract.TranscriptFile} {
		if err := os.WriteFile(filepath.Join(workspace, contract.Dir, name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(workspace)
	return workspace
}

func readRecord(t *testing.T, workspace string) contract.Record {
	t.Helper()
	f, err := os.Open(filepath.Join(workspace, contract.Dir, contract.RecordFile))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	record, err := contract.ReadRecord(f)
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func TestMainRunsAStagedAttemptEndToEnd(t *testing.T) {
	command := `mkdir -p knowledge && echo "provider=[$LOCAL_API_KEY] routine=[$ROUTINE_TOKEN]" > knowledge/out.txt`
	arguments, _ := json.Marshal(map[string]string{"command": command})
	server := newChatServer(t, toolCallResponse("bash", string(arguments)), textResponse("checked in"))

	t.Setenv("LOCAL_API_KEY", "provider-key")
	t.Setenv("ROUTINE_TOKEN", "routine-credential")
	workspace := stage(t, contract.Spec{
		Model:   "local/test",
		BaseURL: server.URL,
		System:  "You are a test agent.",
		Prompt:  "Record the environment.",
	})

	var stdout, stderr bytes.Buffer
	if code := Main(&stdout, &stderr); code != exitOK {
		t.Fatalf("exit code %d\n%s", code, stderr.String())
	}

	if stdout.String() != "checked in\n" {
		t.Errorf("stdout = %q", stdout.String())
	}
	record := readRecord(t, workspace)
	if record.Failure != nil || record.Finish != contract.FinishStop {
		t.Errorf("record = %+v", record)
	}
	if record.Usage == nil || record.Usage.Input != 250 || record.Usage.Output != 25 {
		t.Errorf("usage = %+v", record.Usage)
	}

	written, err := os.ReadFile(filepath.Join(workspace, "knowledge", "out.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(written)); got != "provider=[] routine=[routine-credential]" {
		t.Errorf("shell environment: %q -- the provider key must be withheld and routine credentials kept", got)
	}
	if server.keys[0] != "Bearer provider-key" {
		t.Errorf("provider saw Authorization %q", server.keys[0])
	}
	if !strings.Contains(server.requests[0], "You are a test agent.") || !strings.Contains(server.requests[0], "Record the environment.") {
		t.Errorf("first request lacks the system prompt or the routine body: %s", server.requests[0])
	}

	var transcript contract.Transcript
	raw, _ := os.ReadFile(filepath.Join(workspace, contract.Dir, contract.TranscriptFile))
	if err := json.Unmarshal(raw, &transcript); err != nil {
		t.Fatal(err)
	}
	if len(transcript.Steps) != 2 || transcript.Steps[0].ToolCalls[0].Name != "bash" {
		t.Errorf("transcript steps = %+v", transcript.Steps)
	}
}

func TestMainRecordsAnAuthenticationFailure(t *testing.T) {
	server := newChatServer(t, `HTTP {"error":{"message":"Incorrect API key provided","type":"invalid_request_error"}}`)
	workspace := stage(t, contract.Spec{Model: "local/test", BaseURL: server.URL, Prompt: "hello"})

	var stderr bytes.Buffer
	if code := Main(io.Discard, &stderr); code != exitRunFailed {
		t.Fatalf("exit code %d\n%s", code, stderr.String())
	}
	record := readRecord(t, workspace)
	if record.Failure == nil || record.Failure.Kind != contract.FailureAuth {
		t.Errorf("record = %+v", record)
	}
}

func TestMainRecordsAnUnknownProvider(t *testing.T) {
	workspace := stage(t, contract.Spec{Model: "nowhere/model", Prompt: "hello"})
	if code := Main(io.Discard, io.Discard); code != exitRunFailed {
		t.Fatalf("exit code %d", code)
	}
	record := readRecord(t, workspace)
	if record.Failure == nil || record.Failure.Kind != contract.FailureModelNotFound {
		t.Errorf("record = %+v", record)
	}
}

func TestMainRefusesToCreateTheRecordItself(t *testing.T) {
	server := newChatServer(t, textResponse("hi"))
	workspace := stage(t, contract.Spec{Model: "local/test", BaseURL: server.URL, Prompt: "hello"})
	recordPath := filepath.Join(workspace, contract.Dir, contract.RecordFile)
	if err := os.Remove(recordPath); err != nil {
		t.Fatal(err)
	}
	if code := Main(io.Discard, io.Discard); code != exitNoRecord {
		t.Errorf("exit code %d, want %d", code, exitNoRecord)
	}
	if _, err := os.Stat(recordPath); !os.IsNotExist(err) {
		t.Errorf("the harness created the record file; only the supervisor may")
	}
}

func TestMainWithoutAStagedAttempt(t *testing.T) {
	t.Chdir(t.TempDir())
	var stderr bytes.Buffer
	if code := Main(io.Discard, &stderr); code != exitNoRecord || !strings.Contains(stderr.String(), "no attempt is staged") {
		t.Errorf("exit code %d, stderr %q", code, stderr.String())
	}
}
