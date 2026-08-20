package main

import (
	"bufio"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestParseArgsForwardsUnknownFlagsToRg(t *testing.T) {
	opts, err := parseArgs([]string{"--verbose", "-t", "go", "-A2", "TODO"})
	if err != nil {
		t.Fatalf("parseArgs: %v", err)
	}
	if !opts.verbose {
		t.Error("--verbose should be consumed by rgb")
	}
	want := []string{"-t", "go", "-A2", "TODO"}
	if !slices.Equal(opts.rgArgs, want) {
		t.Errorf("rgArgs = %q, want %q", opts.rgArgs, want)
	}
}

func TestParseArgsDefaultsToLocalBranches(t *testing.T) {
	opts, err := parseArgs([]string{"TODO"})
	if err != nil {
		t.Fatalf("parseArgs: %v", err)
	}
	if !slices.Equal(opts.refPatterns, []string{"refs/heads"}) {
		t.Errorf("refPatterns = %q, want [refs/heads]", opts.refPatterns)
	}
}

func TestParseArgsRefSelection(t *testing.T) {
	cases := []struct {
		argv []string
		want []string
	}{
		{[]string{"--all", "x"}, []string{"refs/heads", "refs/remotes", "refs/tags"}},
		{[]string{"--remotes", "x"}, []string{"refs/heads", "refs/remotes"}},
		{[]string{"--tags", "x"}, []string{"refs/heads", "refs/tags"}},
		{[]string{"--refs", "refs/heads/feature/*", "x"}, []string{"refs/heads/feature/*"}},
		{[]string{"--refs=refs/heads/main", "x"}, []string{"refs/heads/main"}},
		{[]string{"--refs", "refs/heads/a", "--refs", "refs/heads/b", "x"}, []string{"refs/heads/a", "refs/heads/b"}},
	}
	for _, current := range cases {
		opts, err := parseArgs(current.argv)
		if err != nil {
			t.Fatalf("parseArgs(%q): %v", current.argv, err)
		}
		if !slices.Equal(opts.refPatterns, current.want) {
			t.Errorf("parseArgs(%q) refPatterns = %q, want %q", current.argv, opts.refPatterns, current.want)
		}
	}
}

// A pattern that looks like an rgb flag must survive when it follows --.
func TestParseArgsStopsInterpretingAfterDoubleDash(t *testing.T) {
	opts, err := parseArgs([]string{"--", "--tags"})
	if err != nil {
		t.Fatalf("parseArgs: %v", err)
	}
	if slices.Contains(opts.refPatterns, "refs/tags") {
		t.Error("--tags after -- must not select refs/tags")
	}
	if !slices.Equal(opts.rgArgs, []string{"--", "--tags"}) {
		t.Errorf("rgArgs = %q, want [-- --tags]", opts.rgArgs)
	}
}

func TestParseArgsRejectsBadValues(t *testing.T) {
	for _, argv := range [][]string{
		{"--jobs", "0", "x"},
		{"--jobs", "abc", "x"},
		{"--refs"},
		{"--rg"},
	} {
		if _, err := parseArgs(argv); err == nil {
			t.Errorf("parseArgs(%q) should have failed", argv)
		}
	}
}

func TestSafeRelPathRejectsEscapes(t *testing.T) {
	for _, path := range []string{"../etc/passwd", "/etc/passwd", "a/../../b", ""} {
		if safeRelPath(path) {
			t.Errorf("safeRelPath(%q) = true, want false", path)
		}
	}
	for _, path := range []string{"src/app.go", "a file with spaces.txt", "späth/ünicode.txt"} {
		if !safeRelPath(path) {
			t.Errorf("safeRelPath(%q) = false, want true", path)
		}
	}
}

func TestHitFormat(t *testing.T) {
	cases := []struct {
		name string
		from hit
		want string
	}{
		{
			name: "match",
			from: hit{path: "src/app.py", line: 41, hasLine: true, text: "  # TODO"},
			want: "git:main:src/app.py:41:  # TODO",
		},
		{
			// rg separates context lines with dashes, but the branch prefix stays stable.
			name: "context",
			from: hit{path: "src/app.py", line: 42, hasLine: true, text: "  x = 1", isContext: true},
			want: "git:main:src/app.py-42-  x = 1",
		},
		{
			name: "path only, as -l reports",
			from: hit{path: "src/app.py"},
			want: "git:main:src/app.py",
		},
	}
	for _, current := range cases {
		if got := current.from.format("main", palette{}); got != current.want {
			t.Errorf("%s: format = %q, want %q", current.name, got, current.want)
		}
	}
}

func TestHitFormatPaintsLikeRg(t *testing.T) {
	cases := []struct {
		name string
		from hit
		want string
	}{
		{
			name: "match highlights the matched bytes",
			from: hit{path: "src/app.py", line: 41, hasLine: true, text: "  # TODO drop", spans: []span{{start: 4, end: 8}}},
			want: "\x1b[0m\x1b[36mgit:main\x1b[0m:\x1b[0m\x1b[35msrc/app.py\x1b[0m:\x1b[0m\x1b[32m41\x1b[0m:  # \x1b[0m\x1b[1m\x1b[31mTODO\x1b[0m drop",
		},
		{
			name: "context lines carry no highlight",
			from: hit{path: "src/app.py", line: 42, hasLine: true, text: "  x = 1", isContext: true},
			want: "\x1b[0m\x1b[36mgit:main\x1b[0m:\x1b[0m\x1b[35msrc/app.py\x1b[0m-\x1b[0m\x1b[32m42\x1b[0m-  x = 1",
		},
		{
			name: "-l reports a bare path",
			from: hit{path: "src/app.py", verbatim: true},
			want: "\x1b[0m\x1b[36mgit:main\x1b[0m:\x1b[0m\x1b[35msrc/app.py\x1b[0m",
		},
		{
			// rg leaves a -c count uncoloured, and so must rgb.
			name: "-c reports a count rg leaves plain",
			from: hit{path: "src/app.py:3", verbatim: true},
			want: "\x1b[0m\x1b[36mgit:main\x1b[0m:\x1b[0m\x1b[35msrc/app.py\x1b[0m:3",
		},
	}
	for _, current := range cases {
		if got := current.from.format("main", palette{enabled: true}); got != current.want {
			t.Errorf("%s:\n got %q\nwant %q", current.name, got, current.want)
		}
	}
}

// An unlabelled hit is working-copy content, and rg's own shape has no branch in it.
func TestUnlabelledHitHasNoBranchColor(t *testing.T) {
	from := hit{path: "scratch.txt", line: 1, hasLine: true, text: "TODO", spans: []span{{start: 0, end: 4}}}
	want := "\x1b[0m\x1b[35mscratch.txt\x1b[0m:\x1b[0m\x1b[32m1\x1b[0m:\x1b[0m\x1b[1m\x1b[31mTODO\x1b[0m"
	if got := from.format("", palette{enabled: true}); got != want {
		t.Errorf("format =\n %q\nwant %q", got, want)
	}
}

// A span reaching past the trimmed line, as -U produces, must not slice out of range.
func TestHighlightIgnoresOutOfRangeSpans(t *testing.T) {
	colors := palette{enabled: true}
	if got := colors.highlight("ab", []span{{start: 0, end: 99}}); got != "\x1b[0m\x1b[1m\x1b[31mab\x1b[0m" {
		t.Errorf("overlong span: got %q", got)
	}
	if got := colors.highlight("ab", []span{{start: 5, end: 6}}); got != "ab" {
		t.Errorf("span past the line: got %q", got)
	}
}

func TestParseArgsTakesColorFlags(t *testing.T) {
	cases := []struct {
		argv     []string
		wantMode string
		wantRg   []string
	}{
		{argv: []string{"TODO"}, wantMode: "", wantRg: []string{"TODO"}},
		{argv: []string{"--color=always", "TODO"}, wantMode: "always", wantRg: []string{"TODO"}},
		{argv: []string{"--color", "never", "TODO"}, wantMode: "never", wantRg: []string{"TODO"}},
		{argv: []string{"-p", "TODO"}, wantMode: "always", wantRg: []string{"TODO"}},
		{argv: []string{"--color=always", "--color=never", "TODO"}, wantMode: "never", wantRg: []string{"TODO"}},
		// Nothing after -- is rgb's to read.
		{argv: []string{"--", "--color=always"}, wantMode: "", wantRg: []string{"--", "--color=always"}},
	}
	for _, current := range cases {
		opts, err := parseArgs(current.argv)
		if err != nil {
			t.Fatalf("parseArgs(%q): %v", current.argv, err)
		}
		if opts.colorMode != current.wantMode {
			t.Errorf("parseArgs(%q).colorMode = %q, want %q", current.argv, opts.colorMode, current.wantMode)
		}
		if !slices.Equal(opts.rgArgs, current.wantRg) {
			t.Errorf("parseArgs(%q).rgArgs = %q, want %q", current.argv, opts.rgArgs, current.wantRg)
		}
	}
}

func TestWantsColorFollowsModeAndEnvironment(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "xterm")
	pipe := func() *os.File {
		read, write, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			read.Close()
			write.Close()
		})
		return write
	}

	if wantsColor("auto", pipe()) {
		t.Error("auto on a pipe wants no color")
	}
	if !wantsColor("always", pipe()) {
		t.Error("always on a pipe still wants color")
	}
	if wantsColor("never", pipe()) {
		t.Error("never wants no color")
	}

	t.Setenv("NO_COLOR", "1")
	if wantsColor("", pipe()) {
		t.Error("NO_COLOR wants no color")
	}
	if !wantsColor("always", pipe()) {
		t.Error("always overrides NO_COLOR, as rg documents")
	}
}

func TestReadLinesDropsRgEscapes(t *testing.T) {
	source := bufio.NewReader(strings.NewReader("\x1b[0m\x1b[35msrc/app.py\x1b[0m:3\n"))
	hits, err := readLines(source)
	if err != nil {
		t.Fatalf("readLines: %v", err)
	}
	if len(hits) != 1 || hits[0].path != "src/app.py:3" {
		t.Errorf("readLines = %+v, want one hit at src/app.py:3", hits)
	}
}

func TestPackOwnerOfHandlesLineOrientedSuffixes(t *testing.T) {
	subject := pack{owner: map[string]fileKey{
		"src/app.py": {packPath: "src/app.py", oid: "aaa"},
		"a:b.txt":    {packPath: "a:b.txt", oid: "bbb"},
	}}

	if owner, ok := subject.ownerOf("src/app.py"); !ok || owner.oid != "aaa" {
		t.Errorf("exact path lookup failed: %+v %v", owner, ok)
	}
	// -c appends :count, and a path may itself contain a colon.
	if owner, ok := subject.ownerOf("src/app.py:3"); !ok || owner.packPath != "src/app.py" {
		t.Errorf("count suffix lookup failed: %+v %v", owner, ok)
	}
	if owner, ok := subject.ownerOf("a:b.txt:7"); !ok || owner.packPath != "a:b.txt" {
		t.Errorf("colon in path lookup failed: %+v %v", owner, ok)
	}
	if _, ok := subject.ownerOf("unknown.txt"); ok {
		t.Error("unknown path should not resolve")
	}
}

func TestValueFlagsComeFromRg(t *testing.T) {
	if _, err := exec.LookPath("rg"); err != nil {
		t.Skip("rg not installed")
	}
	flags := valueFlags("rg")
	for _, expected := range []string{"-e", "-g", "-A", "--type", "--ignore-file"} {
		if _, found := flags[expected]; !found {
			t.Errorf("%s should be reported as taking a value", expected)
		}
	}
	for _, unexpected := range []string{"-i", "--hidden", "-l"} {
		if _, found := flags[unexpected]; found {
			t.Errorf("%s does not take a value", unexpected)
		}
	}
}

func TestClassifySeparatesPatternFromPaths(t *testing.T) {
	takesValue := map[string]struct{}{
		"-e": {}, "-f": {}, "-g": {}, "-A": {}, "-t": {}, "--ignore-file": {},
	}

	cases := []struct {
		name         string
		argv         []string
		wantPattern  int
		wantPathArgs []string
	}{
		{
			name:         "first positional is the pattern",
			argv:         []string{"TODO", "src", "docs"},
			wantPattern:  0,
			wantPathArgs: []string{"src", "docs"},
		},
		{
			name:         "with -e every positional is a path",
			argv:         []string{"-e", "TODO", "src"},
			wantPattern:  -1,
			wantPathArgs: []string{"src"},
		},
		{
			name:         "flag values are not positionals",
			argv:         []string{"-A", "2", "-g", "*.go", "TODO", "src"},
			wantPattern:  4,
			wantPathArgs: []string{"src"},
		},
		{
			name:         "inline flag values are not positionals",
			argv:         []string{"--ignore-file=/host/ignore", "TODO"},
			wantPattern:  1,
			wantPathArgs: nil,
		},
		{
			name:         "after -- the first positional is still the pattern",
			argv:         []string{"--", "-weird", "src"},
			wantPattern:  1,
			wantPathArgs: []string{"src"},
		},
		{
			name:         "a clustered flag ending in one that takes a value swallows it",
			argv:         []string{"-it", "txt", "TODO", "src"},
			wantPattern:  2,
			wantPathArgs: []string{"src"},
		},
		{
			name:         "a clustered value sits inside the cluster",
			argv:         []string{"-ttxt", "TODO", "src"},
			wantPattern:  1,
			wantPathArgs: []string{"src"},
		},
		{
			name:         "a clustered -e supplies the pattern",
			argv:         []string{"-ie", "TODO", "src"},
			wantPattern:  -1,
			wantPathArgs: []string{"src"},
		},
		{
			name:         "a lone dash is stdin, not a flag",
			argv:         []string{"TODO", "-"},
			wantPattern:  0,
			wantPathArgs: []string{"-"},
		},
	}

	for _, current := range cases {
		got := classify(current.argv, takesValue)
		if got.patternIndex != current.wantPattern {
			t.Errorf("%s: patternIndex = %d, want %d", current.name, got.patternIndex, current.wantPattern)
		}
		var paths []string
		for _, index := range got.pathIndexes {
			paths = append(paths, current.argv[index])
		}
		if !slices.Equal(paths, current.wantPathArgs) {
			t.Errorf("%s: paths = %q, want %q", current.name, paths, current.wantPathArgs)
		}
	}
}

// With no path given rg searches the working directory, and so must rgb.
func TestClassifyDefaultsToWorkingDirectory(t *testing.T) {
	shape := classify([]string{"TODO"}, nil)
	if paths := shape.searchPaths([]string{"TODO"}); !slices.Equal(paths, []string{"."}) {
		t.Errorf("searchPaths = %q, want [.]", paths)
	}
}

// The pattern must not reach an rg invocation that only lists files.
func TestFileListArgsDropThePattern(t *testing.T) {
	argv := []string{"-i", "TODO", "src"}
	shape := classify(argv, nil)
	got := shape.fileListArgs(argv)
	want := []string{"--files", "-i", "src"}
	if !slices.Equal(got, want) {
		t.Errorf("fileListArgs = %q, want %q", got, want)
	}
}

func TestRebaseMirrorsPathsUnderTheBase(t *testing.T) {
	argv := []string{"TODO", "/work/repo/src", "other"}
	shape := classify(argv, nil)
	got, err := shape.rebase(argv, "/work", "/work")
	if err != nil {
		t.Fatalf("rebase: %v", err)
	}
	want := []string{"TODO", "repo/src", "other"}
	if !slices.Equal(got, want) {
		t.Errorf("rebase = %q, want %q", got, want)
	}
}

func TestCommonBase(t *testing.T) {
	root := t.TempDir()
	deep := filepath.Join(root, "a", "b")
	other := filepath.Join(root, "a", "c")
	for _, dir := range []string{deep, other} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(deep, "f.txt")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		paths []string
		want  string
	}{
		{[]string{deep}, deep},
		{[]string{deep, other}, filepath.Join(root, "a")},
		{[]string{deep, filepath.Join(deep, "nested")}, deep},
		// A file argument contributes its directory.
		{[]string{file}, deep},
	}
	for _, current := range cases {
		if got := commonBase(current.paths); got != current.want {
			t.Errorf("commonBase(%q) = %q, want %q", current.paths, got, current.want)
		}
	}
}

func TestFilteredEverythingOut(t *testing.T) {
	if !filteredEverythingOut("rg: No files were searched, which means ripgrep probably applied a filter") {
		t.Error("empty filter result should be treated as benign")
	}
	if filteredEverythingOut("rg: unrecognized flag --nope") {
		t.Error("a real rg error must stay fatal")
	}
}

// A directory whose name merely begins with two dots is still inside the base, which only a
// leading ".." component leaves.
func TestWithinReadsPathComponentsNotPrefixes(t *testing.T) {
	cases := []struct {
		base, path string
		want       bool
	}{
		{"/a/b", "/a/b", true},
		{"/a/b", "/a/b/src/main.go", true},
		{"/a/b", "/a/b/..cache/main.go", true},
		{"/a/b", "/a/b/..", false},
		{"/a/b", "/a", false},
		{"/a/b", "/a/bc", false},
	}
	for _, current := range cases {
		if got := within(current.base, current.path); got != current.want {
			t.Errorf("within(%q, %q) = %v, want %v", current.base, current.path, got, current.want)
		}
	}
}
