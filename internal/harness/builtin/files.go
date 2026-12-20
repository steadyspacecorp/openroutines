package builtin

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/steadyspacecorp/openroutines/internal/harness/tool"
)

const (
	defaultReadLines = 2000
	maxLineBytes     = 2000
	binarySniffBytes = 8000
)

type readInput struct {
	Path   string `json:"path"`
	Offset int    `json:"offset"`
	Limit  int    `json:"limit"`
}

func readTool(ws Workspace) tool.Tool {
	return tool.New("read",
		"Read a text file. Returns up to 2000 lines, each prefixed with its line number. "+
			"Use offset and limit to read a long file in parts.",
		tool.Schema{
			Properties: map[string]any{
				"path":   tool.String("Path of the file, relative to the working directory."),
				"offset": tool.Integer("Line number to start from, counting from 1."),
				"limit":  tool.Integer("Maximum number of lines to return."),
			},
			Required: []string{"path"},
		},
		func(_ context.Context, in readInput) (string, error) {
			abs, err := ws.Resolve(in.Path)
			if err != nil {
				return "", err
			}
			return readLines(abs, in.Offset, in.Limit)
		})
}

func readLines(path string, offset, limit int) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", describe(err)
	}
	defer f.Close()
	if info, err := f.Stat(); err == nil && info.IsDir() {
		return "", fmt.Errorf("%s is a directory -- use glob to list its files", filepath.Base(path))
	}
	reader := bufio.NewReader(f)
	if head, _ := reader.Peek(binarySniffBytes); isBinary(head) {
		return "", fmt.Errorf("%s is a binary file", filepath.Base(path))
	}
	offset = max(offset, 1)
	if limit <= 0 {
		limit = defaultReadLines
	}

	var b strings.Builder
	line, returned := 0, 0
	for {
		text, err := reader.ReadString('\n')
		if text != "" {
			line++
			if line >= offset && returned < limit {
				text = strings.TrimRight(text, "\r\n")
				if len(text) > maxLineBytes {
					text = text[:maxLineBytes] + " [line truncated]"
				}
				fmt.Fprintf(&b, "%6d\t%s\n", line, text)
				returned++
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
	}
	switch {
	case line == 0:
		return "(empty file)", nil
	case returned == 0:
		return "", fmt.Errorf("offset %d is past the end of the file (%d lines)", offset, line)
	case offset+returned-1 < line:
		fmt.Fprintf(&b, "\n[showing lines %d-%d of %d -- read again with offset %d for more]", offset, offset+returned-1, line, offset+returned)
	}
	return b.String(), nil
}

func isBinary(head []byte) bool { return bytes.IndexByte(head, 0) >= 0 }

type writeInput struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

func writeTool(ws Workspace) tool.Tool {
	return tool.New("write",
		"Create a file or replace its whole content. Parent directories are created as needed. "+
			"To change part of an existing file, use edit instead.",
		tool.Schema{
			Properties: map[string]any{
				"path":    tool.String("Path of the file, relative to the working directory."),
				"content": tool.String("The full content to write."),
			},
			Required: []string{"path", "content"},
		},
		func(_ context.Context, in writeInput) (string, error) {
			abs, err := ws.Resolve(in.Path)
			if err != nil {
				return "", err
			}
			if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
				return "", describe(err)
			}
			if err := os.WriteFile(abs, []byte(in.Content), 0o644); err != nil {
				return "", describe(err)
			}
			return fmt.Sprintf("wrote %d bytes to %s", len(in.Content), ws.Rel(abs)), nil
		})
}

type editInput struct {
	Path       string `json:"path"`
	OldString  string `json:"old_string"`
	NewString  string `json:"new_string"`
	ReplaceAll bool   `json:"replace_all"`
}

func editTool(ws Workspace) tool.Tool {
	return tool.New("edit",
		"Replace exact text in a file. old_string must match the file exactly, including whitespace, "+
			"and must occur once unless replace_all is set -- include surrounding lines to make it unique.",
		tool.Schema{
			Properties: map[string]any{
				"path":        tool.String("Path of the file, relative to the working directory."),
				"old_string":  tool.String("The exact text to replace."),
				"new_string":  tool.String("The text to put in its place."),
				"replace_all": tool.Boolean("Replace every occurrence instead of requiring exactly one."),
			},
			Required: []string{"path", "old_string", "new_string"},
		},
		func(_ context.Context, in editInput) (string, error) {
			abs, err := ws.Resolve(in.Path)
			if err != nil {
				return "", err
			}
			count, err := replaceInFile(abs, in.OldString, in.NewString, in.ReplaceAll)
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("replaced %d occurrence(s) in %s", count, ws.Rel(abs)), nil
		})
}

func replaceInFile(path, old, replacement string, all bool) (int, error) {
	if old == "" {
		return 0, fmt.Errorf("old_string is required -- use write to create a file")
	}
	if old == replacement {
		return 0, fmt.Errorf("old_string and new_string are identical")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, describe(err)
	}
	content := string(raw)
	count := strings.Count(content, old)
	switch {
	case count == 0:
		return 0, fmt.Errorf("old_string was not found in the file -- read it again and match the text exactly")
	case count > 1 && !all:
		return 0, fmt.Errorf("old_string occurs %d times -- add surrounding lines to make it unique, or set replace_all", count)
	}
	info, err := os.Stat(path)
	if err != nil {
		return 0, describe(err)
	}
	if err := os.WriteFile(path, []byte(strings.ReplaceAll(content, old, replacement)), info.Mode().Perm()); err != nil {
		return 0, describe(err)
	}
	return count, nil
}

// describe drops the absolute path an os error carries: the model works in
// relative paths, and the sandbox's own layout is noise to it.
func describe(err error) error {
	if pathErr, ok := errors.AsType[*os.PathError](err); ok {
		return fmt.Errorf("%s: %w", filepath.Base(pathErr.Path), pathErr.Err)
	}
	return err
}
