package main

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sort"
	"strings"
)

type hit struct {
	path      string
	line      int64
	hasLine   bool
	text      string
	isContext bool
}

type treeResult struct {
	hits    []hit
	matched bool
	// note carries an rg complaint that is only meaningful if every tree reports it,
	// such as a glob or path that exists on some branches but not others.
	note string
}

// A filter matching nothing is an error to rg but expected across branches, where
// files come and go.
func filteredEverythingOut(stderr string) bool {
	return strings.Contains(stderr, "No files were searched") ||
		strings.Contains(stderr, "No such file or directory")
}

type rgText struct {
	Text  string `json:"text"`
	Bytes string `json:"bytes"`
}

func (t rgText) String() string {
	if t.Text != "" {
		return t.Text
	}
	if t.Bytes != "" {
		if raw, err := base64.StdEncoding.DecodeString(t.Bytes); err == nil {
			return string(raw)
		}
	}
	return ""
}

type rgEvent struct {
	Type string `json:"type"`
	Data struct {
		Path       rgText `json:"path"`
		Lines      rgText `json:"lines"`
		LineNumber *int64 `json:"line_number"`
	} `json:"data"`
}

// searchTree runs the real rg inside a materialized tree and collects its JSON events.
// Hits are sorted by path and line so output stays stable across runs despite rg's
// parallel directory walk.
func searchTree(rgBin, dir string, args []string) (treeResult, error) {
	cmd := exec.Command(rgBin, append([]string{"--json"}, args...)...)
	cmd.Dir = dir

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return treeResult{}, err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return treeResult{}, err
	}

	// Flags such as -l, -c and --files make rg ignore --json and emit plain lines.
	// Peeking the real output shape beats guessing from the forwarded flags.
	reader := bufio.NewReaderSize(stdout, 1<<16)
	var result treeResult
	var parseErr error
	if head, err := reader.Peek(1); err == nil && head[0] == '{' {
		result.hits, parseErr = decodeEvents(reader)
	} else {
		result.hits, parseErr = readLines(reader)
	}
	io.Copy(io.Discard, reader)

	waitErr := cmd.Wait()
	code := exitCode(waitErr)
	if code > 1 {
		if filteredEverythingOut(stderr.String()) {
			return treeResult{note: firstLine(stderr.String())}, nil
		}
		return treeResult{}, fmt.Errorf("rg failed: %s", firstLine(stderr.String()))
	}
	if parseErr != nil {
		return treeResult{}, fmt.Errorf("cannot read rg output: %w", parseErr)
	}
	result.matched = code == 0

	sort.SliceStable(result.hits, func(i, j int) bool {
		if result.hits[i].path != result.hits[j].path {
			return result.hits[i].path < result.hits[j].path
		}
		return result.hits[i].line < result.hits[j].line
	})
	return result, nil
}

func decodeEvents(reader io.Reader) ([]hit, error) {
	var hits []hit
	decoder := json.NewDecoder(reader)
	for {
		var event rgEvent
		if err := decoder.Decode(&event); err != nil {
			if errors.Is(err, io.EOF) {
				return hits, nil
			}
			return hits, err
		}
		if event.Type != "match" && event.Type != "context" {
			continue
		}
		current := hit{
			path:      event.Data.Path.String(),
			text:      strings.TrimRight(event.Data.Lines.String(), "\r\n"),
			isContext: event.Type == "context",
		}
		if event.Data.LineNumber != nil {
			current.line = *event.Data.LineNumber
			current.hasLine = true
		}
		hits = append(hits, current)
	}
}

// readLines carries rg's own line-oriented output through untouched, so modes like
// -l and -c only gain the git:<branch>: prefix.
func readLines(reader *bufio.Reader) ([]hit, error) {
	var hits []hit
	for {
		line, err := reader.ReadString('\n')
		if trimmed := strings.TrimRight(line, "\r\n"); trimmed != "" {
			hits = append(hits, hit{path: trimmed})
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return hits, nil
			}
			return hits, err
		}
	}
}

// format renders one hit as git:<branch>:<path>:<line>:<text>, using rg's own
// dash separator for context lines.
func (h hit) format(branchName string) string {
	separator := ":"
	if h.isContext {
		separator = "-"
	}

	var out strings.Builder
	// No label means the bytes exist only in the working copy, and rg's own shape is
	// exactly right for that.
	if branchName != "" {
		out.WriteString("git:")
		out.WriteString(branchName)
		out.WriteString(":")
	}
	out.WriteString(h.path)
	if h.hasLine {
		out.WriteString(separator)
		fmt.Fprintf(&out, "%d", h.line)
	}
	if h.text != "" || h.hasLine {
		out.WriteString(separator)
		out.WriteString(h.text)
	}
	return out.String()
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode()
	}
	return -1
}

func firstLine(text string) string {
	text = strings.TrimSpace(text)
	if index := strings.IndexByte(text, '\n'); index >= 0 {
		return text[:index]
	}
	if text == "" {
		return "unknown error"
	}
	return text
}
