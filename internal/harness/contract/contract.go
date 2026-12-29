// Package contract is everything the supervisor and the harness say to each
// other: the spec the supervisor writes before an attempt, and the record and
// transcript the harness leaves behind.
//
// It imports only the standard library, and it is the one harness package the
// supervisor may import -- the model libraries the harness links must never
// load into the process that holds the master key.
//
// All three files live in the attempt workspace, which the model's own tools
// can read and write. So the spec carries no secret values (credentials reach
// the harness through its environment, and header templates name them), and
// the supervisor treats the record and transcript as untrusted input.
package contract

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

const (
	Dir            = ".harness"
	SpecFile       = "spec.json"
	RecordFile     = "record.json"
	TranscriptFile = "transcript.json"

	SkillsDir = "skills"
)

type Spec struct {
	// Model is provider/model, as written in frontmatter.
	Model   string `json:"model"`
	Effort  string `json:"effort,omitempty"`
	BaseURL string `json:"base_url,omitempty"`

	System string `json:"system"`
	Prompt string `json:"prompt"`

	Grants   Grants `json:"grants"`
	LogLevel string `json:"log_level,omitempty"`
}

// Grants is the whole of a run's tool authority. A tool that is not granted
// here is never registered with the model.
type Grants struct {
	// ReadOnly leaves only the tools that read the workspace, whatever else
	// is set.
	ReadOnly  bool        `json:"read_only,omitempty"`
	Webfetch  bool        `json:"webfetch,omitempty"`
	Websearch bool        `json:"websearch,omitempty"`
	Skills    []Skill     `json:"skills,omitempty"`
	MCP       []MCPServer `json:"mcp,omitempty"`
}

// Skill names a skill staged at SkillsDir/<Name> in the workspace.
type Skill struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

type MCPServer struct {
	Name string `json:"name"`
	URL  string `json:"url"`
	// Header values may hold {env:NAME} references, expanded by the harness
	// from its own environment so no secret is written to the spec.
	Headers map[string]string `json:"headers,omitempty"`
}

func (s Spec) Write(workspace string) error {
	raw, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Join(workspace, Dir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, SpecFile), append(raw, '\n'), 0o644)
}

func ReadSpec(workspace string) (Spec, error) {
	var s Spec
	raw, err := os.ReadFile(filepath.Join(workspace, Dir, SpecFile))
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		return s, fmt.Errorf("%s: %w", SpecFile, err)
	}
	return s, nil
}

const FinishStop = "stop"

// Record is the harness's account of one attempt.
type Record struct {
	// Finish is the reason the model's last step ended; a run that completed
	// its work ends on FinishStop.
	Finish  string   `json:"finish,omitempty"`
	Failure *Failure `json:"failure,omitempty"`
	Usage   *Usage   `json:"usage,omitempty"`
}

type FailureKind string

const (
	FailureAuth          FailureKind = "auth"
	FailureModelNotFound FailureKind = "model_not_found"
	FailureProvider      FailureKind = "provider"
	FailureMCP           FailureKind = "mcp"
	FailureSetup         FailureKind = "setup"
)

type Failure struct {
	Kind    FailureKind `json:"kind"`
	Message string      `json:"message"`
}

type Usage struct {
	Input      int64 `json:"input"`
	Output     int64 `json:"output"`
	Reasoning  int64 `json:"reasoning"`
	CacheRead  int64 `json:"cache_read"`
	CacheWrite int64 `json:"cache_write"`
	// Cost is in US dollars and only what the provider itself reported; zero
	// means unreported, not free.
	Cost float64 `json:"cost,omitempty"`
}

func (u *Usage) Add(o Usage) {
	u.Input += o.Input
	u.Output += o.Output
	u.Reasoning += o.Reasoning
	u.CacheRead += o.CacheRead
	u.CacheWrite += o.CacheWrite
	u.Cost += o.Cost
}

// Transcript is the session export: what was asked, and each model step with
// the tool calls it made.
type Transcript struct {
	Model  string `json:"model"`
	Effort string `json:"effort,omitempty"`
	System string `json:"system"`
	Prompt string `json:"prompt"`
	Steps  []Step `json:"steps"`
	Record Record `json:"record"`
}

type Step struct {
	// Summary marks a step in which the model summarized its work so far
	// because the run outgrew the context window; Text is that summary, and
	// the steps after it continued from it rather than from the full history.
	Summary   bool       `json:"summary,omitempty"`
	Text      string     `json:"text,omitempty"`
	Reasoning string     `json:"reasoning,omitempty"`
	ToolCalls []ToolCall `json:"tool_calls,omitempty"`
	Finish    string     `json:"finish"`
	Usage     Usage      `json:"usage"`
}

type ToolCall struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Input   string `json:"input"`
	Output  string `json:"output"`
	IsError bool   `json:"is_error,omitempty"`
}

// The record is a few hundred bytes; anything near this is not one.
const maxRecordBytes = 1 << 20

// ReadRecord decodes a record from untrusted bytes, bounded so a model that
// overwrote the file cannot exhaust the supervisor's memory.
func ReadRecord(r io.Reader) (Record, error) {
	var rec Record
	raw, err := io.ReadAll(io.LimitReader(r, maxRecordBytes+1))
	if err != nil {
		return rec, err
	}
	if len(raw) == 0 {
		return rec, fmt.Errorf("the harness left no run record")
	}
	if len(raw) > maxRecordBytes {
		return rec, fmt.Errorf("run record exceeds %d bytes", maxRecordBytes)
	}
	if err := json.Unmarshal(raw, &rec); err != nil {
		return rec, fmt.Errorf("run record: %w", err)
	}
	return rec, nil
}

// WriteJSON writes into a file the supervisor has already created: the
// harness never creates these itself, so a name the model replaced with a
// symlink fails here instead of being followed by the supervisor later.
func WriteJSON(workspace, name string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(workspace, Dir, name), os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		return err
	}
	if _, err := f.Write(append(raw, '\n')); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}
