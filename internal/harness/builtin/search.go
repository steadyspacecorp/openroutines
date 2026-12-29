package builtin

import (
	"bufio"
	"context"
	"fmt"
	"io/fs"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/steadyspacecorp/openroutines/internal/harness/tool"
)

const (
	maxGlobResults = 200
	maxGrepMatches = 200
	maxGrepFile    = 5 << 20
)

type globInput struct {
	Pattern string `json:"pattern"`
	Path    string `json:"path"`
}

func globTool(ws Workspace) tool.Tool {
	return tool.New("glob",
		"Find files by name pattern, newest first. Patterns match the path relative to the search directory: "+
			"* matches within one path segment, ** matches any number of directories (\"**/*.md\", \"knowledge/ledgers/*\").",
		tool.Schema{
			Properties: map[string]any{
				"pattern": tool.String("The glob pattern."),
				"path":    tool.String("Directory to search, relative to the working directory. Defaults to the working directory."),
			},
			Required: []string{"pattern"},
		},
		func(_ context.Context, in globInput) (string, error) {
			dir, err := searchDir(ws, in.Path)
			if err != nil {
				return "", err
			}
			if _, err := path.Match(strings.ReplaceAll(in.Pattern, "**", "*"), ""); err != nil {
				return "", fmt.Errorf("invalid pattern %q", in.Pattern)
			}
			type found struct {
				rel      string
				modified time.Time
			}
			var files []found
			_ = ws.walk(dir, func(abs string, entry fs.DirEntry) error {
				if !matchGlob(in.Pattern, relTo(dir, abs)) {
					return nil
				}
				info, err := entry.Info()
				if err != nil {
					return nil
				}
				files = append(files, found{ws.Rel(abs), info.ModTime()})
				return nil
			})
			if len(files) == 0 {
				return "no files matched", nil
			}
			sort.SliceStable(files, func(i, j int) bool { return files[i].modified.After(files[j].modified) })
			var b strings.Builder
			for i, f := range files {
				if i == maxGlobResults {
					fmt.Fprintf(&b, "\n[%d more files not shown -- narrow the pattern]", len(files)-maxGlobResults)
					break
				}
				b.WriteString(f.rel + "\n")
			}
			return b.String(), nil
		})
}

// matchGlob reports whether a slash-separated relative path matches pattern,
// where a ** segment stands for any number of directories.
func matchGlob(pattern, rel string) bool {
	return matchSegments(strings.Split(pattern, "/"), strings.Split(rel, "/"))
}

func matchSegments(pattern, segments []string) bool {
	if len(pattern) == 0 {
		return len(segments) == 0
	}
	if pattern[0] == "**" {
		for skip := 0; skip <= len(segments); skip++ {
			if matchSegments(pattern[1:], segments[skip:]) {
				return true
			}
		}
		return false
	}
	if len(segments) == 0 {
		return false
	}
	if ok, _ := path.Match(pattern[0], segments[0]); !ok {
		return false
	}
	return matchSegments(pattern[1:], segments[1:])
}

type grepInput struct {
	Pattern string `json:"pattern"`
	Path    string `json:"path"`
	Include string `json:"include"`
}

func grepTool(ws Workspace) tool.Tool {
	return tool.New("grep",
		"Search file contents with a regular expression (RE2 syntax). Returns matching lines as path:line: text.",
		tool.Schema{
			Properties: map[string]any{
				"pattern": tool.String("The regular expression to search for."),
				"path":    tool.String("File or directory to search, relative to the working directory. Defaults to the working directory."),
				"include": tool.String("Only search files whose name matches this glob, for example \"*.md\"."),
			},
			Required: []string{"pattern"},
		},
		func(ctx context.Context, in grepInput) (string, error) {
			expr, err := regexp.Compile(in.Pattern)
			if err != nil {
				return "", fmt.Errorf("invalid regular expression: %w", err)
			}
			dir, err := searchDir(ws, in.Path)
			if err != nil {
				return "", err
			}
			var b strings.Builder
			matches := 0
			_ = ws.walk(dir, func(abs string, entry fs.DirEntry) error {
				if ctx.Err() != nil || matches >= maxGrepMatches {
					return fs.SkipAll
				}
				if in.Include != "" {
					if ok, _ := path.Match(in.Include, entry.Name()); !ok {
						return nil
					}
				}
				matches += grepFile(&b, expr, abs, ws.Rel(abs), maxGrepMatches-matches)
				return nil
			})
			if matches == 0 {
				return "no matches", nil
			}
			if matches >= maxGrepMatches {
				fmt.Fprintf(&b, "\n[stopped at %d matches -- narrow the pattern or path]", maxGrepMatches)
			}
			return b.String(), nil
		})
}

func grepFile(out *strings.Builder, expr *regexp.Regexp, abs, rel string, budget int) int {
	f, err := os.Open(abs)
	if err != nil {
		return 0
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || info.Size() > maxGrepFile {
		return 0
	}
	reader := bufio.NewReader(f)
	if head, _ := reader.Peek(binarySniffBytes); isBinary(head) {
		return 0
	}
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 64<<10), maxGrepFile)
	matches := 0
	for line := 1; scanner.Scan() && matches < budget; line++ {
		text := scanner.Text()
		if !expr.MatchString(text) {
			continue
		}
		if len(text) > maxLineBytes {
			text = text[:maxLineBytes] + " [line truncated]"
		}
		fmt.Fprintf(out, "%s:%d: %s\n", rel, line, text)
		matches++
	}
	return matches
}

func searchDir(ws Workspace, p string) (string, error) {
	if p == "" {
		return ws.Root, nil
	}
	abs, err := ws.Resolve(p)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(abs); err != nil {
		return "", describe(err)
	}
	return abs, nil
}

func relTo(dir, abs string) string {
	if abs == dir {
		return path.Base(abs)
	}
	return strings.ReplaceAll(strings.TrimPrefix(abs, dir+string(os.PathSeparator)), string(os.PathSeparator), "/")
}
