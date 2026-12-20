package runner

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/steadyspacecorp/openroutines/internal/harness/contract"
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

// attemptOutput is the pair of files the harness reports through. The
// supervisor creates them and keeps the descriptors: the workspace belongs to
// the model for the length of the run, and a name re-resolved afterwards could
// have been swapped for a symlink that walks the host filesystem with the
// supervisor's eyes. Reading through these descriptors reads the inodes minted
// here, whatever the names point at later.
type attemptOutput struct {
	record     *os.File
	transcript *os.File
}

func mintOutput(workspace string) (*attemptOutput, error) {
	dir := filepath.Join(workspace, contract.Dir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	record, err := os.OpenFile(filepath.Join(dir, contract.RecordFile), os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return nil, err
	}
	transcript, err := os.OpenFile(filepath.Join(dir, contract.TranscriptFile), os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		_ = record.Close()
		return nil, err
	}
	return &attemptOutput{record: record, transcript: transcript}, nil
}

func (o *attemptOutput) close() {
	_ = o.record.Close()
	_ = o.transcript.Close()
}

func (o *attemptOutput) readRecord() (contract.Record, error) {
	if _, err := o.record.Seek(0, io.SeekStart); err != nil {
		return contract.Record{}, err
	}
	return contract.ReadRecord(o.record)
}

// Capture is what the supervisor takes from a run record.
type Capture struct {
	Usage   *Usage
	Failure string
	Kind    contract.FailureKind
}

func capture(record contract.Record) Capture {
	var c Capture
	if u := record.Usage; u != nil {
		c.Usage = &Usage{
			Input:        u.Input,
			Output:       u.Output,
			Reasoning:    u.Reasoning,
			CacheRead:    u.CacheRead,
			CacheWrite:   u.CacheWrite,
			CostReported: u.Cost,
		}
	}
	// The claim quotes a model-writable record and outlives the mint
	// registration, so it is lifted redacted while the registration is live.
	c.Failure = scrub.Redacted(judge(record))
	if record.Failure != nil {
		c.Kind = record.Failure.Kind
	}
	return c
}

// judge decides whether the model actually finished: a process can exit
// cleanly on a turn the model never came back from.
func judge(record contract.Record) string {
	if record.Failure != nil {
		return "the model session ended on an error: " + record.Failure.Message
	}
	if record.Finish != "" && record.Finish != contract.FinishStop {
		return fmt.Sprintf("the model session never finished a turn (last step finished on %q) -- the agent loop stopped on a step it did not come back from", record.Finish)
	}
	return ""
}

// Operator storage is wired where the container is defined, not in the repo;
// transcripts land there whatever the attempt's outcome.
const EnvSessionDir = "OPENROUTINES_SESSION_DIR"

const sessionTimestampLayout = "20060102T150405Z"

// A transcript is model-written; this bounds what one attempt can put in
// operator storage.
const maxTranscriptBytes = 64 << 20

func (o *attemptOutput) exportTranscript(routineName, runID string, log *slog.Logger) {
	root := os.Getenv(EnvSessionDir)
	if root == "" {
		return
	}
	info, err := o.transcript.Stat()
	if err != nil || info.Size() == 0 {
		return
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		log.Warn("session dir not writable -- transcript not preserved", "dir", root, "error", err)
		return
	}
	name := strings.Join([]string{time.Now().UTC().Format(sessionTimestampLayout), routineName, runID}, "_") + ".json"
	if err := copyTranscript(o.transcript, filepath.Join(root, name)); err != nil {
		log.Warn("transcript not preserved", "dir", root, "error", err)
	}
}

func copyTranscript(src *os.File, path string) error {
	if _, err := src.Seek(0, io.SeekStart); err != nil {
		return err
	}
	dst, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(dst, io.LimitReader(src, maxTranscriptBytes)); err != nil {
		_ = dst.Close()
		return err
	}
	return dst.Close()
}
