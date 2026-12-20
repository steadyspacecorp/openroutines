package runner

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steadyspacecorp/openroutines/internal/harness/contract"
	"github.com/steadyspacecorp/openroutines/internal/scrub"
)

func TestCaptureMapsUsage(t *testing.T) {
	got := capture(contract.Record{
		Finish: contract.FinishStop,
		Usage:  &contract.Usage{Input: 100, Output: 20, Reasoning: 5, CacheRead: 7, CacheWrite: 3, Cost: 0.25},
	})
	if got.Failure != "" || got.Usage == nil {
		t.Fatalf("capture = %+v", got)
	}
	if want := (Usage{Input: 100, Output: 20, Reasoning: 5, CacheRead: 7, CacheWrite: 3, CostReported: 0.25}); *got.Usage != want {
		t.Errorf("usage = %+v, want %+v", *got.Usage, want)
	}
	if capture(contract.Record{Finish: contract.FinishStop}).Usage != nil {
		t.Errorf("a record without usage must not report zero usage")
	}
}

func TestJudge(t *testing.T) {
	for _, tc := range []struct {
		name   string
		record contract.Record
		want   string
	}{
		{"finished", contract.Record{Finish: contract.FinishStop}, ""},
		{"failed", contract.Record{Failure: &contract.Failure{Kind: contract.FailureProvider, Message: "overloaded"}}, "ended on an error: overloaded"},
		{"cut off", contract.Record{Finish: "length"}, `never finished a turn (last step finished on "length")`},
		{"stopped mid tool use", contract.Record{Finish: "tool-calls"}, "never finished a turn"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := judge(tc.record)
			if (tc.want == "") != (got == "") || !strings.Contains(got, tc.want) {
				t.Errorf("judge = %q, want it to contain %q", got, tc.want)
			}
		})
	}
}

func TestCaptureRedactsTheFailure(t *testing.T) {
	const secret = "sk-live-secret-value-123456"
	defer scrub.RegisterEphemeral("test_key", secret)()
	got := capture(contract.Record{Failure: &contract.Failure{Kind: contract.FailureAuth, Message: "rejected key " + secret}})
	if strings.Contains(got.Failure, secret) || got.Kind != contract.FailureAuth {
		t.Errorf("capture = %+v", got)
	}
}

func TestOutputIsReadThroughTheMintedFileNotTheName(t *testing.T) {
	workspace := t.TempDir()
	output, err := mintOutput(workspace)
	if err != nil {
		t.Fatal(err)
	}
	defer output.close()

	outside := filepath.Join(t.TempDir(), "host-secret")
	if err := os.WriteFile(outside, []byte(`{"finish":"stop","usage":{"input":999}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	recordPath := filepath.Join(workspace, contract.Dir, contract.RecordFile)
	if err := os.Remove(recordPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, recordPath); err != nil {
		t.Fatal(err)
	}
	if record, err := output.readRecord(); err == nil {
		t.Fatalf("a record swapped for a symlink was followed: %+v", record)
	}
}

func TestMintOutputRefusesPlantedFiles(t *testing.T) {
	workspace := t.TempDir()
	if err := os.MkdirAll(filepath.Join(workspace, contract.Dir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/passwd", filepath.Join(workspace, contract.Dir, contract.RecordFile)); err != nil {
		t.Fatal(err)
	}
	if _, err := mintOutput(workspace); err == nil {
		t.Fatal("a pre-existing record path must fail staging")
	}
}

func TestExportTranscript(t *testing.T) {
	log := slog.New(slog.DiscardHandler)
	workspace := t.TempDir()
	output, err := mintOutput(workspace)
	if err != nil {
		t.Fatal(err)
	}
	defer output.close()

	t.Setenv(EnvSessionDir, "")
	output.exportTranscript("daily", "run_1", log)

	dir := filepath.Join(t.TempDir(), "sessions")
	t.Setenv(EnvSessionDir, dir)
	output.exportTranscript("daily", "run_1", log)
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("an empty transcript was exported: %v", entries)
	}

	if _, err := output.transcript.WriteString(`{"model":"test/model","steps":[]}`); err != nil {
		t.Fatal(err)
	}
	output.exportTranscript("daily", "run_1", log)
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("entries = %v, err = %v", entries, err)
	}
	if name := entries[0].Name(); !strings.HasSuffix(name, "_daily_run_1.json") {
		t.Errorf("export name = %q", name)
	}
	info, _ := entries[0].Info()
	if info.Mode().Perm() != 0o600 {
		t.Errorf("export mode = %o, want owner-only", info.Mode().Perm())
	}
	raw, _ := os.ReadFile(filepath.Join(dir, entries[0].Name()))
	if string(raw) != `{"model":"test/model","steps":[]}` {
		t.Errorf("export = %q", raw)
	}
}

func runFake(t *testing.T, script string) *AttemptResult {
	t.Helper()
	prepared := stageFakeRun(t, "1m", script)
	result, workspace, err := prepared.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = workspace.Cleanup() })
	return result
}

func TestRunTakesUsageFromTheRecord(t *testing.T) {
	result := runFake(t, `printf '{"finish":"stop","usage":{"input":1200,"output":30,"cost":0.02}}' > .harness/record.json`)
	if result.Outcome != Completed || result.Usage == nil || result.Usage.Input != 1200 || result.Usage.CostReported != 0.02 {
		t.Fatalf("result = %+v usage = %+v", result, result.Usage)
	}
}

func TestRunThatExitsCleanlyOnAnUnfinishedTurnIsACrash(t *testing.T) {
	result := runFake(t, `printf '{"finish":"length"}' > .harness/record.json`)
	if result.Outcome != Crashed || !strings.Contains(result.Hint, "never finished a turn") {
		t.Fatalf("result = %+v", result)
	}
}

func TestRunTurnsARecordedAuthFailureIntoACredentialHint(t *testing.T) {
	result := runFake(t, `printf '{"failure":{"kind":"auth","message":"invalid x-api-key"}}' > .harness/record.json; exit 1`)
	if result.Outcome != Crashed || result.ExitCode != 1 {
		t.Fatalf("result = %+v", result)
	}
	if !strings.Contains(result.Hint, "provider authentication failed") || !strings.Contains(result.Hint, "test_api_key") {
		t.Errorf("hint = %q", result.Hint)
	}
}

func TestRunTurnsARecordedModelFailureIntoAModelHint(t *testing.T) {
	result := runFake(t, `printf '{"failure":{"kind":"model_not_found","message":"no such model"}}' > .harness/record.json; exit 1`)
	if result.Outcome != Crashed || !strings.Contains(result.Hint, "model test/model could not be resolved") {
		t.Fatalf("result = %+v", result)
	}
}

func TestRunSurvivesAMissingOrForgedRecord(t *testing.T) {
	for name, script := range map[string]string{
		"emptied":  `: > .harness/record.json`,
		"garbage":  `printf 'not json' > .harness/record.json`,
		"replaced": `rm .harness/record.json; printf '{"finish":"stop","usage":{"input":5}}' > .harness/record.json`,
	} {
		t.Run(name, func(t *testing.T) {
			result := runFake(t, script)
			if result.Outcome != Completed || result.Usage != nil {
				t.Fatalf("result = %+v usage = %+v", result, result.Usage)
			}
		})
	}
}
