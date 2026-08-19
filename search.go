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
	"regexp"
	"sort"
	"strings"
)

// span marks matched bytes inside a hit's text, so rgb can highlight what rg would have
// highlighted had it done the printing.
type span struct {
	start int
	end   int
}

type hit struct {
	path      string
	line      int64
	hasLine   bool
	text      string
	spans     []span
	isContext bool
	// verbatim marks a line rg formatted itself, as -l, -c and --files produce, where the
	// whole line is rg's and rgb only prefixes the branch.
	verbatim bool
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
		Submatches []struct {
			Start int `json:"start"`
			End   int `json:"end"`
		} `json:"submatches"`
	} `json:"data"`
}

// searchTree runs the real rg inside a materialized tree and collects its JSON events.
// Hits are sorted by path and line so output stays stable across runs despite rg's
// parallel directory walk.
// rgb prints the results itself, so rg must hand them over unpainted even when a config
// file asks otherwise; the paths would be unparseable with escapes in them.
func searchTree(rgBin, dir string, args []string) (treeResult, error) {
	cmd := exec.Command(rgBin, append([]string{"--json", "--color=never"}, args...)...)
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
		for _, submatch := range event.Data.Submatches {
			current.spans = append(current.spans, span{start: submatch.Start, end: submatch.End})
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
		if trimmed := stripEscapes(strings.TrimRight(line, "\r\n")); trimmed != "" {
			hits = append(hits, hit{path: trimmed, verbatim: true})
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
func (h hit) format(branchName string, colors palette) string {
	separator := ":"
	if h.isContext {
		separator = "-"
	}

	var out strings.Builder
	// No label means the bytes exist only in the working copy, and rg's own shape is
	// exactly right for that.
	if branchName != "" {
		out.WriteString(colors.paint(branchStyle, "git:"+branchName))
		out.WriteString(":")
	}
	if h.verbatim {
		out.WriteString(colors.paintRgLine(h.path))
	} else {
		out.WriteString(colors.paint(pathStyle, h.path))
	}
	if h.hasLine {
		out.WriteString(separator)
		out.WriteString(colors.paint(lineStyle, fmt.Sprintf("%d", h.line)))
	}
	if h.text != "" || h.hasLine {
		out.WriteString(separator)
		out.WriteString(colors.highlight(h.text, h.spans))
	}
	return out.String()
}

// rg's default palette, which rgb reproduces because rgb formats the output rg's --json
// mode deliberately leaves unpainted.
const (
	pathStyle   = "\x1b[35m"
	lineStyle   = "\x1b[32m"
	matchStyle  = "\x1b[1m\x1b[31m"
	branchStyle = "\x1b[36m"
	styleReset  = "\x1b[0m"
)

type palette struct {
	enabled bool
}

// paint wraps text the way rg does, resetting first so a half-written line from an earlier
// process cannot bleed into the color.
func (p palette) paint(style, text string) string {
	if !p.enabled || text == "" {
		return text
	}
	return styleReset + style + text + styleReset
}

func (p palette) highlight(text string, spans []span) string {
	if !p.enabled || len(spans) == 0 {
		return text
	}

	var out strings.Builder
	cursor := 0
	for _, at := range spans {
		// A multiline match reaches past the trailing newline that was trimmed off.
		end := min(at.end, len(text))
		if at.start < cursor || at.start >= end {
			continue
		}
		out.WriteString(text[cursor:at.start])
		out.WriteString(p.paint(matchStyle, text[at.start:end]))
		cursor = end
	}
	out.WriteString(text[cursor:])
	return out.String()
}

// paintRgLine colors a line rg formatted itself. Only the leading path is colored, since
// a -c count is plain in rg's own output.
func (p palette) paintRgLine(line string) string {
	if cut := strings.LastIndexByte(line, ':'); cut >= 0 && isNumber(line[cut+1:]) {
		return p.paint(pathStyle, line[:cut]) + line[cut:]
	}
	return p.paint(pathStyle, line)
}

func isNumber(text string) bool {
	if text == "" {
		return false
	}
	for index := 0; index < len(text); index++ {
		if text[index] < '0' || text[index] > '9' {
			return false
		}
	}
	return true
}

// A config file or a clustered flag can still make rg color its own output, and those
// escapes would hide the path rgb has to look up.
var escapeSequence = regexp.MustCompile("\x1b\\[[0-9;]*m")

func stripEscapes(line string) string {
	if !strings.ContainsRune(line, 0x1b) {
		return line
	}
	return escapeSequence.ReplaceAllString(line, "")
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
