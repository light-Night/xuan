package tools

import (
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"strconv"
	"strings"
)

const (
	// grepFiles bounds how many regular files are opened per search.
	grepFiles = 2000
	// grepMatches bounds how many matching lines are returned.
	grepMatches = 100
	// grepLine bounds the rune length of one snippet.
	grepLine = 240
)

// grepProject walks the pinned project folder and returns matching lines from
// text files as "path:line: snippet" (case-insensitive substring). It never
// leaves the project, skips hidden and linked entries, ignores non-text files,
// and bounds both the files scanned and the output size.
func (e *Engine) grepProject(ctx context.Context, s Scope, query string) (Result, error) {
	needle := strings.ToLower(strings.TrimSpace(query))
	dir, err := e.OpenFolder(*s.Workdir)
	if err != nil {
		return Result{}, err
	}
	defer dir.Close()
	budget := int(e.cfg.MaxBytes)
	matches := []string{}
	used := 0
	truncated := false
	files := 0
	walkErr := fs.WalkDir(dir.FS(), ".", func(p string, entry fs.DirEntry, err error) error {
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		if err != nil {
			if entry != nil && entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if p == "." {
			return nil
		}
		if strings.HasPrefix(entry.Name(), ".") {
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if entry.IsDir() {
			return nil
		}
		if !entry.Type().IsRegular() || !folderPath(p) {
			return nil
		}
		files++
		if files > grepFiles {
			truncated = true
			return fs.SkipAll
		}
		text, ok := readProjectText(dir, p, e.cfg.MaxBytes)
		if !ok {
			return nil
		}
		line := 0
		for content := range strings.Lines(text) {
			line++
			if !strings.Contains(strings.ToLower(content), needle) {
				continue
			}
			content = strings.TrimRight(content, "\r\n")
			if runes := []rune(content); len(runes) > grepLine {
				content = string(runes[:grepLine]) + "…"
			}
			hit := p + ":" + strconv.Itoa(line) + ": " + content
			if used+len(hit)+4 > budget {
				truncated = true
				return fs.SkipAll
			}
			used += len(hit) + 4
			matches = append(matches, hit)
			if len(matches) >= grepMatches {
				truncated = true
				return fs.SkipAll
			}
		}
		return nil
	})
	if cerr := ctx.Err(); cerr != nil {
		return Result{}, cerr
	}
	if walkErr != nil {
		return Result{}, ErrDenied
	}
	if err := s.check(ctx); err != nil {
		return Result{}, err
	}
	data, err := json.Marshal(map[string]any{"matches": matches, "truncated": truncated})
	if err != nil || int64(len(data)) > e.cfg.MaxBytes {
		return Result{}, ErrLimit
	}
	return Result{Text: string(data), Untrusted: true}, nil
}

// readProjectText reads one regular file under the pinned folder. Non-text
// (invalid UTF-8 or NUL) and oversized files are skipped, not reported.
func readProjectText(dir *os.Root, name string, limit int64) (string, bool) {
	f, err := dir.Open(name)
	if err != nil {
		return "", false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(b)) > limit {
		return "", false
	}
	text := string(b)
	if !validText(text) {
		return "", false
	}
	return text, true
}
