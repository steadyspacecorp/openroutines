package builtin

import (
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
)

// Workspace is the directory a run works in. Its checks exist to give the
// model a clear error for a path that cannot work; confinement is the
// sandbox's job, not this type's.
type Workspace struct {
	Root string
}

func (w Workspace) Resolve(path string) (string, error) {
	if path == "" {
		return "", fmt.Errorf("path is required")
	}
	abs := path
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(w.Root, abs)
	}
	abs = filepath.Clean(abs)
	if abs != w.Root && !strings.HasPrefix(abs, w.Root+string(filepath.Separator)) {
		return "", fmt.Errorf("%s is outside the workspace -- use a path relative to the working directory", path)
	}
	return abs, nil
}

func (w Workspace) Rel(abs string) string {
	rel, err := filepath.Rel(w.Root, abs)
	if err != nil {
		return abs
	}
	return filepath.ToSlash(rel)
}

// walk visits every regular file under dir, skipping dot-entries below it:
// the workspace's hidden directories are the harness's and the attempt's own
// housekeeping, not the routine's material.
func (w Workspace) walk(dir string, visit func(abs string, entry fs.DirEntry) error) error {
	return filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			if entry != nil && entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if path != dir && strings.HasPrefix(entry.Name(), ".") {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		return visit(path, entry)
	})
}

// A tool result is paid for on every later step of the run, so each is capped.
const maxOutputBytes = 30_000

// truncateMiddle keeps the start and end of long output: a command's error is
// usually at the bottom, its context at the top.
func truncateMiddle(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	head := limit / 2
	tail := limit - head
	return fmt.Sprintf("%s\n\n[... %d bytes omitted ...]\n\n%s", s[:head], len(s)-limit, s[len(s)-tail:])
}

func truncateEnd(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	return fmt.Sprintf("%s\n\n[... truncated, %d more bytes ...]", s[:limit], len(s)-limit)
}
