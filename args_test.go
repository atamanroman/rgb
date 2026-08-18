package main

import (
	"os/exec"
	"slices"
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
		if got := current.from.format("main"); got != current.want {
			t.Errorf("%s: format = %q, want %q", current.name, got, current.want)
		}
	}
}

func TestPackOwnerOfHandlesLineOrientedSuffixes(t *testing.T) {
	subject := pack{owner: map[string]string{"src/app.py": "aaa", "a:b.txt": "bbb"}}

	if owner, ok := subject.ownerOf("src/app.py"); !ok || owner.oid != "aaa" {
		t.Errorf("exact path lookup failed: %+v %v", owner, ok)
	}
	// -c appends :count, and a path may itself contain a colon.
	if owner, ok := subject.ownerOf("src/app.py:3"); !ok || owner.path != "src/app.py" {
		t.Errorf("count suffix lookup failed: %+v %v", owner, ok)
	}
	if owner, ok := subject.ownerOf("a:b.txt:7"); !ok || owner.path != "a:b.txt" {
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

func TestRebase(t *testing.T) {
	root := "/repo"
	takesValue := map[string]struct{}{
		"-e": {}, "-f": {}, "-g": {}, "-A": {}, "--ignore-file": {},
	}

	cases := []struct {
		name string
		argv []string
		want []string
	}{
		{
			name: "path positional inside the root becomes relative",
			argv: []string{"TODO", "/repo/src"},
			want: []string{"TODO", "src"},
		},
		{
			// Otherwise searching for a literal path string would be rewritten.
			name: "the pattern is never rebased",
			argv: []string{"/repo/src"},
			want: []string{"/repo/src"},
		},
		{
			name: "with -e every positional is a path",
			argv: []string{"-e", "TODO", "/repo/src"},
			want: []string{"-e", "TODO", "src"},
		},
		{
			name: "flag values are left alone",
			argv: []string{"-f", "/host/patterns.txt", "--ignore-file", "/host/ignore", "/repo/src"},
			want: []string{"-f", "/host/patterns.txt", "--ignore-file", "/host/ignore", "src"},
		},
		{
			name: "inline flag values are left alone",
			argv: []string{"--ignore-file=/host/ignore", "TODO", "/repo/a"},
			want: []string{"--ignore-file=/host/ignore", "TODO", "a"},
		},
		{
			name: "a value that follows a numeric flag is still a value",
			argv: []string{"-A", "2", "TODO", "/repo/a"},
			want: []string{"-A", "2", "TODO", "a"},
		},
		{
			name: "relative paths are untouched",
			argv: []string{"TODO", "src/", "../sibling"},
			want: []string{"TODO", "src/", "../sibling"},
		},
		{
			name: "after -- the first positional is still the pattern",
			argv: []string{"--", "/repo/src"},
			want: []string{"--", "/repo/src"},
		},
		{
			name: "nested path deeper than the root",
			argv: []string{"TODO", "/repo/a/b/c.go"},
			want: []string{"TODO", "a/b/c.go"},
		},
	}

	for _, current := range cases {
		got, err := rebase(current.argv, root, takesValue)
		if err != nil {
			t.Errorf("%s: rebase returned %v", current.name, err)
			continue
		}
		if !slices.Equal(got, current.want) {
			t.Errorf("%s:\n got %q\nwant %q", current.name, got, current.want)
		}
	}
}

// Silently searching the working copy is worse than refusing, so a path that cannot be
// inside the branch content must fail loudly.
func TestRebaseRejectsPathsOutsideTheRoot(t *testing.T) {
	takesValue := map[string]struct{}{"-e": {}}
	for _, argv := range [][]string{
		{"TODO", "/elsewhere/build"},
		{"TODO", "/"},
		{"-e", "TODO", "/etc"},
	} {
		if _, err := rebase(argv, "/repo", takesValue); err == nil {
			t.Errorf("rebase(%q) should have failed", argv)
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
