package main

import (
	"os/exec"
	"slices"
	"sort"
	"strings"
	"testing"
)

// rgb hands most flags to the real rg and the README promises the working copy is searched
// exactly as rg searches it, with matching exit codes.
// These tests hold rgb to that by running rg itself as the oracle over a tree holding no
// repository, where nothing rgb adds is in play and any difference is a fidelity gap rather
// than a branch label.
//
// Both sides are sorted before comparison, since rgb groups by path, line and branch while
// rg emits in walk order, which the README documents as deliberate.

func plainTree(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("rg"); err != nil {
		t.Skip("rg not installed")
	}

	dir := t.TempDir()
	writeFile(t, dir, "docs/README.md", "# Notes\nTODO write docs\nlast\n")
	writeFile(t, dir, "src/app.py", "def main():\n    # TODO drop this\n    return 1\n")
	// A file without a match is what gives -l, -v and --files-without-match something to say.
	writeFile(t, dir, "src/util.py", "def helper():\n    return 2\n")
	writeFile(t, dir, "loose.txt", "TODO loose\n")
	writeFile(t, dir, ".hidden.txt", "TODO hidden\n")
	return dir
}

// runTool runs either binary over the same tree, stdout reaching a pipe rather than a
// terminal so both take the same branch of rg's own coloring and line-numbering rules.
func runTool(t *testing.T, bin, dir string, args []string) (string, int) {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Dir = dir
	stdout, err := cmd.Output()
	code := exitCode(err)
	if code < 0 {
		t.Fatalf("running %s %s: %v", bin, strings.Join(args, " "), err)
	}
	return string(stdout), code
}

func sortedLines(out string) []string {
	var lines []string
	for _, line := range strings.Split(out, "\n") {
		if line != "" {
			lines = append(lines, line)
		}
	}
	sort.Strings(lines)
	return lines
}

// Most rows carry -N, which is the honest shape of the result: rgb rebuilds its output from
// rg's --json events and prints a line number whenever one is there, while rg prints none
// unless stdout is a terminal.
// Taking the line number out of the picture is what leaves the rest comparable, and
// TestKnownDivergencesFromRg records the gap that leaves behind.
func TestConformsToRg(t *testing.T) {
	dir := plainTree(t)
	cases := [][]string{
		{"-N", "TODO"},
		{"-n", "TODO"},
		{"-N", "-w", "TODO"},
		{"-N", "-i", "todo"},
		{"-N", "-s", "TODO"},
		{"-N", "-F", "TODO"},
		{"-N", "-v", "TODO"},
		{"-N", "-U", "TODO.*docs"},
		{"-N", "--pcre2", "TODO(?= drop)"},
		{"-N", "-e", "TODO", "-e", "Notes"},
		{"-N", "-m", "1", "TODO"},
		{"-N", "-t", "py", "TODO"},
		{"-N", "--type-not", "py", "TODO"},
		{"-N", "-g", "*.py", "TODO"},
		{"-N", "--glob", "!src/**", "TODO"},
		{"-N", "--iglob", "*.PY", "TODO"},
		{"-N", "--hidden", "TODO"},
		{"-N", "--no-ignore", "TODO"},
		{"-N", "TODO", "src"},
		{"-N", "--sort", "path", "TODO"},
		{"-N", "--passthru", "TODO"},
		{"-l", "TODO"},
		{"-l", "--sort", "path", "TODO"},
		{"-c", "TODO"},
		{"-c", "--hidden", "TODO"},
		{"--count-matches", "TODO"},
		{"--files-without-match", "TODO"},
		{"--files"},
		{"--files", "-t", "py"},
	}

	for _, args := range cases {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			want, wantCode := runTool(t, "rg", dir, args)
			got, gotCode := runTool(t, rgbBinary, dir, args)
			if gotCode != wantCode {
				t.Errorf("exit = %d, rg exits %d", gotCode, wantCode)
			}
			wantLines(t, strings.Join(sortedLines(got), "\n"), sortedLines(want))
		})
	}
}

// Each row names a flag rgb does not honor and pins the output it produces instead, so the
// shape of the gap is on record rather than the bare fact of one.
// A row that starts matching rg fails as loudly as one that stops: the divergence is either
// fixed, and belongs in TestConformsToRg, or it is not, and has to stay described here.
func TestKnownDivergencesFromRg(t *testing.T) {
	dir := plainTree(t)

	// What rgb prints for every flag it drops, which is the search with no flag at all.
	plain := []string{
		"docs/README.md:TODO write docs",
		"loose.txt:TODO loose",
		"src/app.py:    # TODO drop this",
	}

	cases := []struct {
		args   []string
		reason string
		want   []string
	}{
		{
			args:   []string{"TODO"},
			reason: "line numbers are printed although rg omits them when stdout is a pipe",
			want: []string{
				"docs/README.md:2:TODO write docs",
				"loose.txt:1:TODO loose",
				"src/app.py:2:    # TODO drop this",
			},
		},
		{
			args:   []string{"-N", "-A1", "TODO"},
			reason: "context groups carry no -- separator",
			want: []string{
				"docs/README.md-last",
				"docs/README.md:TODO write docs",
				"loose.txt:TODO loose",
				"src/app.py-    return 1",
				"src/app.py:    # TODO drop this",
			},
		},
		{
			args:   []string{"-N", "--no-filename", "TODO"},
			reason: "the path is printed anyway",
			want:   plain,
		},
		{
			args:   []string{"-N", "--stats", "TODO"},
			reason: "the stats block is dropped, though the README promises deduplicated counts",
			want:   plain,
		},
		{
			args:   []string{"-N", "-o", "TODO"},
			reason: "the whole line is printed rather than the match alone",
			want:   plain,
		},
		{
			args:   []string{"-N", "-r", "X", "TODO"},
			reason: "the replacement never reaches the text",
			want:   plain,
		},
		{
			args:   []string{"-N", "--vimgrep", "TODO"},
			reason: "the column is dropped",
			want:   plain,
		},
		{
			args:   []string{"-N", "--column", "TODO"},
			reason: "the column is dropped",
			want:   plain,
		},
		{
			args:   []string{"-N", "--heading", "TODO"},
			reason: "paths stay on every line instead of heading a group",
			want:   plain,
		},
		{
			args:   []string{"-N", "--json", "TODO"},
			reason: "rgb consumes --json for itself and prints its own lines",
			want:   plain,
		},
	}

	for _, current := range cases {
		t.Run(strings.Join(current.args, " "), func(t *testing.T) {
			want, _ := runTool(t, "rg", dir, current.args)
			got, _ := runTool(t, rgbBinary, dir, current.args)
			if slices.Equal(sortedLines(got), sortedLines(want)) {
				t.Fatalf("rgb now matches rg here, so %s no longer holds and this case belongs in TestConformsToRg", current.reason)
			}
			wantLines(t, strings.Join(sortedLines(got), "\n"), current.want)
		})
	}
}

// rgb reassembles output line by line, so a mode ending its records with anything else
// survives only as one opaque blob: rg's file set, in rg's walk order, plus the newline rgb
// terminates every line with.
func TestNulSeparatedOutputSurvivesAsOneBlob(t *testing.T) {
	dir := plainTree(t)
	args := []string{"-N", "--null", "-l", "TODO"}

	want, _ := runTool(t, "rg", dir, args)
	got, _ := runTool(t, rgbBinary, dir, args)

	names := func(out string) []string {
		var found []string
		for _, name := range strings.Split(strings.TrimSuffix(out, "\n"), "\x00") {
			if name != "" {
				found = append(found, name)
			}
		}
		sort.Strings(found)
		return found
	}
	if !slices.Equal(names(got), names(want)) {
		t.Errorf("file set differs:\n got %q\nwant %q", names(got), names(want))
	}
	if strings.HasSuffix(want, "\n") {
		t.Errorf("rg now ends its NUL-separated output with a newline, so rgb may conform")
	}
	if !strings.HasSuffix(got, "\n") {
		t.Errorf("the added newline is gone, so this case may belong in TestConformsToRg")
	}
}

// The README promises exit codes match rg: 0 a match was found, 1 no match, 2 an error.
func TestExitCodesMatchRg(t *testing.T) {
	dir := plainTree(t)
	cases := [][]string{
		{"-N", "TODO"},
		{"-N", "definitely-not-present"},
		{"-N", "TODO", "src/util.py"},
		{"--not-an-rg-flag", "TODO"},
		{"-N", "-t", "nosuchtype", "TODO"},
		// A --color value rg does not know is an error to rgb too, so a typo cannot quietly
		// mean auto.
		{"-N", "--color=alwasy", "TODO"},
	}

	// Only the codes are comparable: rgb prefixes its own errors, so the stderr text differs
	// by design.
	for _, args := range cases {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			_, wantCode := runTool(t, "rg", dir, args)
			_, gotCode := runTool(t, rgbBinary, dir, args)
			if gotCode != wantCode {
				t.Errorf("exit = %d, rg exits %d", gotCode, wantCode)
			}
		})
	}
}

// The one deliberate exception to matching rg's codes.
// A path or glob that turns up nothing is an error to rg, and ordinary to rgb, where a file
// can live on a branch alone and a glob can match on one branch but not another.
func TestEmptyFilterIsNoMatchRatherThanAnError(t *testing.T) {
	dir := plainTree(t)
	cases := [][]string{
		{"-N", "TODO", "nowhere"},
		{"-N", "-g", "nothing-anywhere", "TODO"},
	}

	for _, args := range cases {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			if _, code := runTool(t, "rg", dir, args); code != 2 {
				t.Errorf("rg exits %d, want 2; rg stopped treating this as an error", code)
			}
			if _, code := runTool(t, rgbBinary, dir, args); code != 1 {
				t.Errorf("exit = %d, want 1", code)
			}
		})
	}
}
