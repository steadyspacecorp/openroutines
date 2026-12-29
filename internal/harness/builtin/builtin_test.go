package builtin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steadyspacecorp/openroutines/internal/harness/contract"
	"github.com/steadyspacecorp/openroutines/internal/harness/tool"
)

func workspace(t *testing.T, files map[string]string) Workspace {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return Workspace{Root: root}
}

func call(t *testing.T, tl tool.Tool, input map[string]any) tool.Result {
	t.Helper()
	raw, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	return tl.Run(context.Background(), raw)
}

func names(tools []tool.Tool) []string {
	out := make([]string, len(tools))
	for i, tl := range tools {
		out[i] = tl.Name
	}
	return out
}

func noSearch(context.Context, string, int) (string, error) { return "", nil }

func TestToolsAreGrantedByAbsence(t *testing.T) {
	everything := contract.Grants{
		Webfetch: true, Websearch: true,
		Skills: []contract.Skill{{Name: "triage", Description: "sort issues"}},
	}
	readOnly := everything
	readOnly.ReadOnly = true
	for _, tc := range []struct {
		name   string
		grants contract.Grants
		want   []string
	}{
		{"nothing granted", contract.Grants{}, []string{"bash", "read", "glob", "grep", "write", "edit"}},
		{"everything granted", everything, []string{"bash", "read", "glob", "grep", "write", "edit", "webfetch", "websearch", "skill"}},
		{"read-only overrides every grant", readOnly, []string{"read", "glob", "grep"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := names(Tools(Config{Grants: tc.grants, Search: noSearch}))
			if !slices.Equal(got, tc.want) {
				t.Errorf("tools = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestResolveRejectsPathsOutsideTheWorkspace(t *testing.T) {
	ws := workspace(t, nil)
	for _, path := range []string{"../elsewhere", "/etc/passwd", "knowledge/../../x"} {
		if _, err := ws.Resolve(path); err == nil {
			t.Errorf("Resolve(%q) succeeded, want an error", path)
		}
	}
	for _, path := range []string{"knowledge/tasks.md", ".", filepath.Join(ws.Root, "a")} {
		if _, err := ws.Resolve(path); err != nil {
			t.Errorf("Resolve(%q) = %v, want success", path, err)
		}
	}
}

func TestShellReportsOutputAndExitCode(t *testing.T) {
	ws := workspace(t, map[string]string{"note.txt": "hello"})
	bash := shellTool(ws, []string{"PATH=" + os.Getenv("PATH"), "GREETING=hi"})

	got := call(t, bash, map[string]any{"command": "cat note.txt; echo $GREETING >&2"})
	if got.IsError || !strings.Contains(got.Text, "hello") || !strings.Contains(got.Text, "hi") {
		t.Errorf("unexpected result: %+v", got)
	}

	got = call(t, bash, map[string]any{"command": "echo broken; exit 3"})
	if got.IsError || !strings.Contains(got.Text, "broken") || !strings.Contains(got.Text, "exit code 3") {
		t.Errorf("a failing command should be reported, not fail the call: %+v", got)
	}
}

func TestShellKillsACommandAndItsChildrenAtTheTimeout(t *testing.T) {
	ws := workspace(t, nil)
	started := time.Now()
	_, err := runShell(context.Background(), ws.Root, []string{"PATH=" + os.Getenv("PATH")}, "sleep 30 & sleep 30", 200*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "killed after") {
		t.Fatalf("err = %v, want a timeout", err)
	}
	if elapsed := time.Since(started); elapsed > 10*time.Second {
		t.Errorf("returned after %s -- the command's children held the call open", elapsed)
	}
}

func TestReadNumbersLinesAndPages(t *testing.T) {
	ws := workspace(t, map[string]string{"f.txt": "one\ntwo\nthree\n", "bin": "a\x00b", "empty": ""})
	read := readTool(ws)

	got := call(t, read, map[string]any{"path": "f.txt", "offset": 2, "limit": 1})
	if !strings.Contains(got.Text, "     2\ttwo\n") || strings.Contains(got.Text, "one") || !strings.Contains(got.Text, "offset 3") {
		t.Errorf("unexpected page: %q", got.Text)
	}
	if got := call(t, read, map[string]any{"path": "bin"}); !got.IsError {
		t.Errorf("binary file was read: %+v", got)
	}
	if got := call(t, read, map[string]any{"path": "missing"}); !got.IsError || strings.Contains(got.Text, ws.Root) {
		t.Errorf("missing file error should not leak the workspace path: %+v", got)
	}
	if got := call(t, read, map[string]any{"path": "empty"}); got.IsError {
		t.Errorf("empty file: %+v", got)
	}
}

func TestWriteThenEdit(t *testing.T) {
	ws := workspace(t, nil)
	if got := call(t, writeTool(ws), map[string]any{"path": "knowledge/ledgers/x.md", "content": "a b a"}); got.IsError {
		t.Fatalf("write: %+v", got)
	}
	edit := editTool(ws)
	if got := call(t, edit, map[string]any{"path": "knowledge/ledgers/x.md", "old_string": "a", "new_string": "c"}); !got.IsError {
		t.Errorf("an ambiguous edit succeeded: %+v", got)
	}
	if got := call(t, edit, map[string]any{"path": "knowledge/ledgers/x.md", "old_string": "zzz", "new_string": "c"}); !got.IsError {
		t.Errorf("an edit of absent text succeeded: %+v", got)
	}
	if got := call(t, edit, map[string]any{"path": "knowledge/ledgers/x.md", "old_string": "a", "new_string": "c", "replace_all": true}); got.IsError {
		t.Fatalf("replace_all: %+v", got)
	}
	raw, _ := os.ReadFile(filepath.Join(ws.Root, "knowledge/ledgers/x.md"))
	if string(raw) != "c b c" {
		t.Errorf("file = %q", raw)
	}
}

func TestGlobMatchesAcrossDirectoriesAndSkipsHiddenOnes(t *testing.T) {
	ws := workspace(t, map[string]string{
		"knowledge/tasks.md":         "",
		"knowledge/ledgers/daily.md": "",
		"routines/daily.md":          "",
		"schedule.md":                "",
		".harness/spec.json":         "",
		"knowledge/notes.txt":        "",
	})
	glob := globTool(ws)
	for pattern, want := range map[string][]string{
		"**/*.md":            {"knowledge/ledgers/daily.md", "knowledge/tasks.md", "routines/daily.md", "schedule.md"},
		"*.md":               {"schedule.md"},
		"knowledge/**":       {"knowledge/ledgers/daily.md", "knowledge/notes.txt", "knowledge/tasks.md"},
		"knowledge/*/*.md":   {"knowledge/ledgers/daily.md"},
		"**/spec.json":       nil,
		"knowledge/**/*.txt": {"knowledge/notes.txt"},
	} {
		got := strings.Fields(call(t, glob, map[string]any{"pattern": pattern}).Text)
		if want == nil {
			got = nil
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("glob %q = %v, want %v", pattern, got, want)
		}
	}
	if got := call(t, glob, map[string]any{"pattern": "*.md", "path": "knowledge/ledgers"}); !strings.Contains(got.Text, "knowledge/ledgers/daily.md") {
		t.Errorf("glob under a path: %+v", got)
	}
}

func TestGrepFindsLinesAndHonoursInclude(t *testing.T) {
	ws := workspace(t, map[string]string{
		"knowledge/tasks.md": "- [ ] task-20260101-1 ship it\n- [x] done\n",
		"knowledge/data.txt": "task-20260101-1 elsewhere\n",
		"bin":                "task\x00",
	})
	grep := grepTool(ws)
	got := call(t, grep, map[string]any{"pattern": `task-\d+-1`, "include": "*.md"})
	if got.Text != "knowledge/tasks.md:1: - [ ] task-20260101-1 ship it\n" {
		t.Errorf("grep = %q", got.Text)
	}
	if got := call(t, grep, map[string]any{"pattern": "nothing-here"}); got.Text != "no matches" {
		t.Errorf("grep = %q", got.Text)
	}
	if got := call(t, grep, map[string]any{"pattern": "("}); !got.IsError {
		t.Errorf("an invalid expression was accepted: %+v", got)
	}
}

func TestWebfetchReducesHTMLToText(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/page":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<html><head><title>t</title><script>evil()</script></head>
				<body><h1>Release  notes</h1><p>See <a href="https://example.com/x">the changelog</a>.</p></body></html>`))
		case "/missing":
			http.Error(w, "nope", http.StatusNotFound)
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
		}
	}))
	defer server.Close()
	fetch := webfetchTool()

	got := call(t, fetch, map[string]any{"url": server.URL + "/page"})
	if got.Text != "Release notes\nSee the changelog (https://example.com/x)." {
		t.Errorf("page text = %q", got.Text)
	}
	if got := call(t, fetch, map[string]any{"url": server.URL + "/api"}); got.Text != `{"ok":true}` {
		t.Errorf("json = %q", got.Text)
	}
	if got := call(t, fetch, map[string]any{"url": server.URL + "/missing"}); !got.IsError || !strings.Contains(got.Text, "404") {
		t.Errorf("missing page: %+v", got)
	}
	if got := call(t, fetch, map[string]any{"url": "file:///etc/passwd"}); !got.IsError {
		t.Errorf("a file URL was fetched: %+v", got)
	}
}

func TestSkillLoadsOnlyGrantedSkills(t *testing.T) {
	ws := workspace(t, map[string]string{
		"skills/triage/SKILL.md": "---\nname: triage\n---\nSort the issues.",
		"skills/secret/SKILL.md": "not granted",
	})
	skill := skillTool(ws, []contract.Skill{{Name: "triage", Description: "sort issues"}})
	if !strings.Contains(skill.Description, "- triage: sort issues") {
		t.Errorf("description does not list the skill: %q", skill.Description)
	}
	got := call(t, skill, map[string]any{"name": "triage"})
	if got.IsError || !strings.Contains(got.Text, "Sort the issues.") || !strings.Contains(got.Text, "skills/triage") {
		t.Errorf("skill load: %+v", got)
	}
	if got := call(t, skill, map[string]any{"name": "secret"}); !got.IsError {
		t.Errorf("an ungranted skill was loaded: %+v", got)
	}
}
