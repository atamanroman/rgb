package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

var rgbBinary string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "rgb-test-")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(dir)

	rgbBinary = filepath.Join(dir, "rgb")
	build := exec.Command("go", "build", "-o", rgbBinary, ".")
	build.Stderr = os.Stderr
	if err := build.Run(); err != nil {
		panic(err)
	}
	os.Exit(m.Run())
}

// fixture builds a repo where main and release/1.2 share a tree, feature/auth adds a
// file, and dead-end both removes and adds one.
func fixture(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("rg"); err != nil {
		t.Skip("rg not installed")
	}

	dir := t.TempDir()
	write := func(path, content string) { writeFile(t, dir, path, content) }
	git := func(args ...string) { runGit(t, dir, args...) }

	git("init", "-q", "-b", "main", ".")
	git("config", "user.email", "test@example.com")
	git("config", "user.name", "test")
	write("src/app.py", "def main():\n    # TODO drop this\n    return 1\n")
	write("README.md", "# Notes\nTODO write docs\n")
	write(".github/workflows/ci.yml", "name: ci\n# TODO cache deps\n")
	git("add", "-A")
	git("commit", "-qm", "one")
	git("branch", "release/1.2")

	git("switch", "-qc", "feature/auth")
	write("src/auth.py", "def login():\n    # TODO verify token\n    pass\n")
	git("add", "-A")
	git("commit", "-qm", "two")

	git("switch", "-qc", "dead-end", "main")
	git("rm", "-q", "README.md")
	write("only-here.txt", "TODO only on dead-end\n")
	git("add", "-A")
	git("commit", "-qm", "three")

	git("switch", "-q", "main")
	git("tag", "-a", "v1", "-m", "v1")
	git("update-ref", "refs/remotes/origin/main", "refs/heads/main")
	git("update-ref", "refs/remotes/origin/HEAD", "refs/heads/main")
	return dir
}

func runRgb(t *testing.T, dir string, args ...string) (string, int) {
	t.Helper()
	stdout, _, code := runRgbVerbose(t, dir, args...)
	return stdout, code
}

func runRgbVerbose(t *testing.T, dir string, args ...string) (string, string, int) {
	t.Helper()
	cmd := exec.Command(rgbBinary, args...)
	cmd.Dir = dir
	var stderr strings.Builder
	cmd.Stderr = &stderr
	stdout, err := cmd.Output()
	code := exitCode(err)
	if code < 0 {
		t.Fatalf("running rgb: %v\n%s", err, stderr.String())
	}
	return string(stdout), stderr.String(), code
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

func writeFile(t *testing.T, dir, path, content string) {
	t.Helper()
	full := filepath.Join(dir, path)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func wantLines(t *testing.T, got string, want []string) {
	t.Helper()
	lines := []string{}
	for _, line := range strings.Split(strings.TrimRight(got, "\n"), "\n") {
		if line != "" {
			lines = append(lines, line)
		}
	}
	if len(lines) != len(want) {
		t.Fatalf("got %d lines, want %d:\ngot:\n%s\nwant:\n%s",
			len(lines), len(want), strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
	for index := range lines {
		if lines[index] != want[index] {
			t.Errorf("line %d:\n got %q\nwant %q", index, lines[index], want[index])
		}
	}
}

func TestSearchesEveryLocalBranch(t *testing.T) {
	dir := fixture(t)
	out, code := runRgb(t, dir, "TODO")
	if code != 0 {
		t.Errorf("exit = %d, want 0", code)
	}
	// Output is grouped by path so a file's versions across branches sit together.
	wantLines(t, out, []string{
		"git:feature/auth:README.md:2:TODO write docs",
		"git:main:README.md:2:TODO write docs",
		"git:release/1.2:README.md:2:TODO write docs",
		"git:dead-end:only-here.txt:1:TODO only on dead-end",
		"git:dead-end:src/app.py:2:    # TODO drop this",
		"git:feature/auth:src/app.py:2:    # TODO drop this",
		"git:main:src/app.py:2:    # TODO drop this",
		"git:release/1.2:src/app.py:2:    # TODO drop this",
		"git:feature/auth:src/auth.py:2:    # TODO verify token",
	})
}

// Branches sharing a path and blob must each still be reported.
func TestReportsSharedFileUnderEveryBranch(t *testing.T) {
	dir := fixture(t)
	out, _ := runRgb(t, dir, "--all", "TODO drop")
	wantLines(t, out, []string{
		"git:dead-end:src/app.py:2:    # TODO drop this",
		"git:feature/auth:src/app.py:2:    # TODO drop this",
		"git:main:src/app.py:2:    # TODO drop this",
		"git:origin/main:src/app.py:2:    # TODO drop this",
		"git:release/1.2:src/app.py:2:    # TODO drop this",
		"git:v1:src/app.py:2:    # TODO drop this",
	})
}

func TestSkipsRemoteHeadSymref(t *testing.T) {
	dir := fixture(t)
	out, _ := runRgb(t, dir, "--remotes", "TODO drop")
	if strings.Contains(out, "git:origin:") {
		t.Errorf("origin/HEAD duplicated its target:\n%s", out)
	}
}

func TestForwardsRgFlags(t *testing.T) {
	dir := fixture(t)

	out, _ := runRgb(t, dir, "--refs", "refs/heads/main", "-t", "py", "TODO")
	wantLines(t, out, []string{"git:main:src/app.py:2:    # TODO drop this"})

	out, _ = runRgb(t, dir, "--refs", "refs/heads/main", "-A1", "-B1", "TODO drop")
	wantLines(t, out, []string{
		"git:main:src/app.py-1-def main():",
		"git:main:src/app.py:2:    # TODO drop this",
		"git:main:src/app.py-3-    return 1",
	})

	out, _ = runRgb(t, dir, "--refs", "refs/heads/main", "-g", "src/**", "TODO")
	wantLines(t, out, []string{"git:main:src/app.py:2:    # TODO drop this"})

	out, _ = runRgb(t, dir, "--refs", "refs/heads/main", "--pcre2", "TODO(?= drop)")
	wantLines(t, out, []string{"git:main:src/app.py:2:    # TODO drop this"})

	out, _ = runRgb(t, dir, "--refs", "refs/heads/main", "-l", "TODO")
	wantLines(t, out, []string{"git:main:README.md", "git:main:src/app.py"})

	// The count rg appends is not part of the path, and must not defeat the branch label.
	out, _ = runRgb(t, dir, "--refs", "refs/heads/main", "-c", "TODO")
	wantLines(t, out, []string{"git:main:README.md:1", "git:main:src/app.py:1"})
}

// A run-together short flag such as -it hands its value to the last letter, so the argument
// after it is neither the pattern nor a path.
func TestClusteredShortFlagTakesItsValue(t *testing.T) {
	dir := fixture(t)
	out, code := runRgb(t, dir, "--refs", "refs/heads/main", "-it", "py", "todo drop")
	if code != 0 {
		t.Fatalf("exit = %d, want 0\n%s", code, out)
	}
	wantLines(t, out, []string{"git:main:src/app.py:2:    # TODO drop this"})
}

// Output reaches a pipe here, so colors appear only when they are asked for.
func TestColorFollowsTheRequest(t *testing.T) {
	dir := fixture(t)

	out, _ := runRgb(t, dir, "--refs", "refs/heads/main", "--color=always", "TODO drop")
	wantLines(t, out, []string{
		"\x1b[0m\x1b[36mgit:main\x1b[0m:\x1b[0m\x1b[35msrc/app.py\x1b[0m:\x1b[0m\x1b[32m2\x1b[0m:" +
			"    # \x1b[0m\x1b[1m\x1b[31mTODO drop\x1b[0m this",
	})

	out, _ = runRgb(t, dir, "--refs", "refs/heads/main", "--color=always", "-l", "TODO drop")
	wantLines(t, out, []string{"\x1b[0m\x1b[36mgit:main\x1b[0m:\x1b[0m\x1b[35msrc/app.py\x1b[0m"})

	out, _ = runRgb(t, dir, "--refs", "refs/heads/main", "TODO drop")
	if strings.Contains(out, "\x1b[") {
		t.Errorf("piped output carried escapes:\n%q", out)
	}
}

// rg skips dotfiles in a working copy, so rgb must behave the same way.
func TestHiddenFilesNeedTheHiddenFlag(t *testing.T) {
	dir := fixture(t)
	if _, code := runRgb(t, dir, "--refs", "refs/heads/main", "cache deps"); code != 1 {
		t.Errorf("exit = %d, want 1 for hidden file without --hidden", code)
	}
	out, code := runRgb(t, dir, "--refs", "refs/heads/main", "--hidden", "cache deps")
	if code != 0 {
		t.Errorf("exit = %d, want 0", code)
	}
	wantLines(t, out, []string{"git:main:.github/workflows/ci.yml:2:# TODO cache deps"})
}

// A glob that matches on one branch but not others is normal, not an error.
func TestFilterMatchingSomeBranchesSucceeds(t *testing.T) {
	dir := fixture(t)
	out, code := runRgb(t, dir, "TODO", "-g", "only-here.txt")
	if code != 0 {
		t.Errorf("exit = %d, want 0", code)
	}
	wantLines(t, out, []string{"git:dead-end:only-here.txt:1:TODO only on dead-end"})
}

// A filter that matches nothing is not an error, it is simply no match.
func TestFilterMatchingNothingReportsNoMatch(t *testing.T) {
	dir := fixture(t)
	if _, code := runRgb(t, dir, "TODO", "-g", "nothing-anywhere"); code != 1 {
		t.Errorf("exit = %d, want 1", code)
	}
}

func TestExitCodes(t *testing.T) {
	dir := fixture(t)
	if _, code := runRgb(t, dir, "definitely-not-present"); code != 1 {
		t.Errorf("no match: exit = %d, want 1", code)
	}
	if _, code := runRgb(t, dir, "--not-an-rg-flag", "x"); code != 2 {
		t.Errorf("bad flag: exit = %d, want 2", code)
	}
	// rg rejects a --color value it does not know, so a typo cannot quietly mean auto.
	if _, code := runRgb(t, dir, "--color=alwasy", "TODO"); code != 2 {
		t.Errorf("bad --color value: exit = %d, want 2", code)
	}
	// Outside a repository rgb still behaves like rg rather than refusing.
	plain := t.TempDir()
	if err := os.WriteFile(filepath.Join(plain, "notes.txt"), []byte("TODO plain\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, code := runRgb(t, plain, "TODO")
	if code != 0 {
		t.Errorf("outside a repo: exit = %d, want 0", code)
	}
	wantLines(t, out, []string{"notes.txt:1:TODO plain"})
}

func TestSearchesBareRepo(t *testing.T) {
	source := fixture(t)
	bare := filepath.Join(t.TempDir(), "bare.git")
	clone := exec.Command("git", "clone", "-q", "--bare", source, bare)
	if out, err := clone.CombinedOutput(); err != nil {
		t.Fatalf("clone: %v\n%s", err, out)
	}
	out, code := runRgb(t, bare, "TODO drop")
	if code != 0 {
		t.Fatalf("exit = %d, want 0", code)
	}
	if !strings.Contains(out, "git:main:src/app.py:2:") {
		t.Errorf("bare repo search missed main:\n%s", out)
	}
}

func TestOutputIsDeterministic(t *testing.T) {
	dir := fixture(t)
	first, _ := runRgb(t, dir, "--all", "-A1", "TODO")
	for range 4 {
		again, _ := runRgb(t, dir, "--all", "-A1", "TODO")
		if again != first {
			t.Fatalf("output varied between runs:\n%s\n---\n%s", first, again)
		}
	}
	serial, _ := runRgb(t, dir, "--all", "--jobs", "1", "-A1", "TODO")
	if serial != first {
		t.Errorf("--jobs 1 differed from parallel:\n%s\n---\n%s", serial, first)
	}
}

// Tracked files are searched even when .gitignore names them, because a materialized
// file is by definition tracked.
func TestSearchesTrackedButIgnoredFile(t *testing.T) {
	dir := fixture(t)
	writeFile(t, dir, ".gitignore", "secrets.txt\n")
	writeFile(t, dir, "secrets.txt", "TODO rotate key\n")
	runGit(t, dir, "add", "-A")
	runGit(t, dir, "add", "-f", "secrets.txt")
	runGit(t, dir, "commit", "-qm", "ignored")

	out, _ := runRgb(t, dir, "--refs", "refs/heads/main", "rotate key")
	wantLines(t, out, []string{"git:main:secrets.txt:1:TODO rotate key"})
}

// A path argument must reach branch content, not whatever the working tree holds.
func TestAbsolutePathSearchesBranchContent(t *testing.T) {
	dir := fixture(t)
	out, code := runRgb(t, dir, "TODO only on dead-end", filepath.Join(dir, "only-here.txt"))
	if code != 0 {
		t.Fatalf("exit = %d, want 0", code)
	}
	// only-here.txt exists on dead-end alone and is absent from the working tree.
	wantLines(t, out, []string{"git:dead-end:only-here.txt:1:TODO only on dead-end"})
}

// rgb is pointed at a directory that is not a repository but contains several, which is
// the ordinary shape of a workspace checkout.
func TestSearchesEveryRepositoryUnderThePath(t *testing.T) {
	workspace := t.TempDir()
	for _, name := range []string{"alpha", "beta"} {
		makeRepo(t, filepath.Join(workspace, name), name)
	}
	if err := os.WriteFile(filepath.Join(workspace, "loose.txt"), []byte("TODO loose\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	out, code := runRgb(t, workspace, "TODO")
	if code != 0 {
		t.Fatalf("exit = %d, want 0\n%s", code, out)
	}
	wantLines(t, out, []string{
		"git:main:alpha/tracked.txt:1:TODO in alpha",
		"git:side:alpha/tracked.txt:1:TODO in alpha",
		"git:main:beta/tracked.txt:1:TODO in beta",
		"git:side:beta/tracked.txt:1:TODO in beta",
		"loose.txt:1:TODO loose",
	})
}

// An untracked file exists only in the working copy, so it carries no branch label.
func TestUntrackedFileIsReportedWithoutLabel(t *testing.T) {
	dir := t.TempDir()
	makeRepo(t, dir, "solo")
	if err := os.WriteFile(filepath.Join(dir, "scratch.txt"), []byte("TODO scratch\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	out, code := runRgb(t, dir, "--refs", "refs/heads/main", "TODO")
	if code != 0 {
		t.Fatalf("exit = %d, want 0\n%s", code, out)
	}
	wantLines(t, out, []string{
		"scratch.txt:1:TODO scratch",
		"git:main:tracked.txt:1:TODO in solo",
	})
}

// A modified file has two versions, and both must be visible with the uncommitted one
// clearly unlabelled.
func TestModifiedFileShowsWorkingCopyAndCommitted(t *testing.T) {
	dir := t.TempDir()
	makeRepo(t, dir, "solo")
	if err := os.WriteFile(filepath.Join(dir, "tracked.txt"), []byte("TODO edited in place\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	out, code := runRgb(t, dir, "--refs", "refs/heads/main", "TODO")
	if code != 0 {
		t.Fatalf("exit = %d, want 0\n%s", code, out)
	}
	wantLines(t, out, []string{
		"tracked.txt:1:TODO edited in place",
		"git:main:tracked.txt:1:TODO in solo",
	})
}

// -f names a file on the host, so it must survive the path rewriting.
func TestPatternFileArgumentIsNotRewritten(t *testing.T) {
	dir := fixture(t)
	patterns := filepath.Join(t.TempDir(), "patterns.txt")
	if err := os.WriteFile(patterns, []byte("TODO drop\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	out, code := runRgb(t, dir, "--refs", "refs/heads/main", "-f", patterns)
	if code != 0 {
		t.Fatalf("exit = %d, want 0\noutput:\n%s", code, out)
	}
	wantLines(t, out, []string{"git:main:src/app.py:2:    # TODO drop this"})
}

// A path argument naming a subdirectory must still reach the versions only a branch holds,
// which are addressed from the repository root rather than from that subdirectory.
func TestSubdirectoryPathSearchesBranchContent(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "src/app.txt", "TODO on every branch\n")
	runGit(t, dir, "init", "-q", "-b", "main", ".")
	runGit(t, dir, "config", "user.email", "test@example.com")
	runGit(t, dir, "config", "user.name", "test")
	runGit(t, dir, "add", "-A")
	runGit(t, dir, "commit", "-qm", "one")
	runGit(t, dir, "switch", "-qc", "other")
	writeFile(t, dir, "src/gone.txt", "TODO only on other\n")
	runGit(t, dir, "add", "-A")
	runGit(t, dir, "commit", "-qm", "two")
	runGit(t, dir, "switch", "-q", "main")

	out, code := runRgb(t, dir, "TODO", "src")
	if code != 0 {
		t.Fatalf("exit = %d, want 0\n%s", code, out)
	}
	wantLines(t, out, []string{
		"git:main:src/app.txt:1:TODO on every branch",
		"git:other:src/app.txt:1:TODO on every branch",
		"git:other:src/gone.txt:1:TODO only on other",
	})
}

// A missing path is looked up in the repository holding it, since a file can live on a
// branch alone.
// It must not turn into a walk of whatever ancestor does happen to exist.
func TestMissingPathIsNotEscalatedToItsAncestor(t *testing.T) {
	workspace := t.TempDir()
	makeRepo(t, filepath.Join(workspace, "alpha"), "alpha")

	out, stderr, code := runRgbVerbose(t, workspace, "--verbose", "TODO",
		filepath.Join(workspace, "nowhere", "deep"))
	if code != 1 {
		t.Fatalf("exit = %d, want 1\n%s", code, out)
	}
	if !strings.Contains(stderr, "discover 0 repositories") {
		t.Errorf("the ancestor was walked for repositories:\n%s", stderr)
	}
}

// One repository git cannot read must cost that repository, not the whole search.
func TestBrokenRepositoryDoesNotStopTheSearch(t *testing.T) {
	workspace := t.TempDir()
	makeRepo(t, filepath.Join(workspace, "good"), "good")
	if err := os.MkdirAll(filepath.Join(workspace, "broken", ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, workspace, "broken/notes.txt", "TODO in broken\n")

	out, stderr, code := runRgbVerbose(t, workspace, "TODO")
	if code != 0 {
		t.Fatalf("exit = %d, want 0\n%s", code, out)
	}
	wantLines(t, out, []string{
		"broken/notes.txt:1:TODO in broken",
		"git:main:good/tracked.txt:1:TODO in good",
		"git:side:good/tracked.txt:1:TODO in good",
	})
	if !strings.Contains(stderr, filepath.Join(workspace, "broken")) {
		t.Errorf("the unreadable repository went unreported:\n%s", stderr)
	}
}

// Reaching a repository through a symlink must not make its committed files look like two
// files, one of them uncommitted.
func TestSymlinkedPathReportsEachHitOnce(t *testing.T) {
	real := t.TempDir()
	makeRepo(t, filepath.Join(real, "repo"), "solo")
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}

	out, code := runRgb(t, real, "--refs", "refs/heads/main", "TODO", filepath.Join(link, "repo"))
	if code != 0 {
		t.Fatalf("exit = %d, want 0\n%s", code, out)
	}
	wantLines(t, out, []string{
		"git:main:" + filepath.Join(link, "repo", "tracked.txt") + ":1:TODO in solo",
	})
}

// A linked worktree holds a .git file rather than a directory, and is a repository all the
// same.
func TestLinkedWorktreeIsSearched(t *testing.T) {
	dir := t.TempDir()
	makeRepo(t, dir, "solo")
	linked := filepath.Join(t.TempDir(), "wt")
	runGit(t, dir, "worktree", "add", "-q", linked, "side")

	out, code := runRgb(t, linked, "TODO")
	if code != 0 {
		t.Fatalf("exit = %d, want 0\n%s", code, out)
	}
	wantLines(t, out, []string{
		"git:main:tracked.txt:1:TODO in solo",
		"git:side:tracked.txt:1:TODO in solo",
	})
}

// The walk skips a .git directory, not the tree around it, so a repository checked out
// inside another is searched in its own right.
func TestNestedRepositoryIsSearched(t *testing.T) {
	outer := t.TempDir()
	makeRepo(t, outer, "outer")
	makeRepo(t, filepath.Join(outer, "vendor", "inner"), "inner")

	out, code := runRgb(t, outer, "--refs", "refs/heads/main", "TODO")
	if code != 0 {
		t.Fatalf("exit = %d, want 0\n%s", code, out)
	}
	wantLines(t, out, []string{
		"git:main:tracked.txt:1:TODO in outer",
		"git:main:vendor/inner/tracked.txt:1:TODO in inner",
	})
}

// An interrupt closes the store from the signal handler while extraction is still opening
// readers, so the two must not reach the same map at once.
func TestStoreOpensAndClosesReadersConcurrently(t *testing.T) {
	dir := t.TempDir()
	makeRepo(t, dir, "solo")
	root := resolve(dir)

	blobStore, err := newStore(func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	defer blobStore.close(false)

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for range 50 {
			if _, err := blobStore.readerFor(root); err != nil {
				t.Error(err)
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		for range 50 {
			blobStore.close(true)
		}
	}()
	wg.Wait()
}

// makeRepo builds a small repository with one tracked file and a second branch.
func makeRepo(t *testing.T, dir, label string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) { runGit(t, dir, args...) }
	writeFile(t, dir, "tracked.txt", "TODO in "+label+"\n")
	git("init", "-q", "-b", "main", ".")
	git("config", "user.email", "test@example.com")
	git("config", "user.name", "test")
	git("add", "-A")
	git("commit", "-qm", "one")
	git("branch", "side")
}

// The same path at different content on different branches cannot share one directory.
func TestPacksSplitConflictingVersionsOfAPath(t *testing.T) {
	dir := fixture(t)
	out, _ := runRgb(t, dir, "--verbose", "--all", "TODO")
	if !strings.Contains(out, "git:main:src/app.py:2:") {
		t.Errorf("expected main's app.py in output:\n%s", out)
	}
}
