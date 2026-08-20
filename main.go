package main

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const version = "0.1.0"

const usage = `rgb ` + version + ` — ripgrep everything, plus every git branch.

Usage:
  rgb [rgb flags] <rg flags and pattern> [paths]

Searches like rg does, and wherever a git repository turns up it also searches every
branch of it. Any directory works, including one holding many repositories and one
holding none.

A line labelled git:<branch>: is committed on that branch. An unlabelled line exists
only in your working copy, so untracked files and uncommitted edits stand out. A
modified file shows both: its version on disk unlabelled, its committed version
labelled.

  git:main:src/app.py:2:    # TODO drop this
  scratch.txt:1:TODO not committed yet

rgb flags:
  --remotes         also search refs/remotes
  --tags            also search refs/tags
  --all             search refs/heads, refs/remotes and refs/tags
  --refs <pattern>  search this ref pattern instead of the default (repeatable)
  --jobs <n>        repositories and directories to handle concurrently
  --rg <path>       rg binary to use (default: rg from PATH)
  --keep-temp       keep the temporary directories and print their location
  --verbose         report per-phase timings and counts on stderr
  -h, --help        show this help
  --version         show the rgb version

Everything rgb does not recognize is forwarded to rg verbatim. Arguments after -- are
never interpreted by rgb.

--color and -p are read by rgb rather than forwarded, since rgb assembles the output and
so has to paint it. They mean what they mean to rg: colors when stdout is a terminal,
off under NO_COLOR or TERM=dumb, forced by --color=always and --color=never.

Examples:
  rgb 'TODO'
  rgb -i SKIP_DEPLOY ~/work
  rgb --all -t go -A2 'func main'
  rgb --refs 'refs/heads/feature/*' -i 'api_key'

Notes:
  Branch content covers tracked, non-symlink files only, and is searched whatever
  .gitignore says, since a tracked file is by definition committed. Your working copy is
  searched exactly as rg would, so hidden files still need --hidden.

  Content that is committed and unmodified is searched once and labelled per branch, so
  scanning many clean repositories costs little more than plain rg.

Exit codes: 0 a match was found, 1 no match, 2 an error occurred.
`

type options struct {
	refPatterns []string
	jobs        int
	keepTemp    bool
	verbose     bool
	rgBin       string
	rgArgs      []string
	colorMode   string
	showHelp    bool
	showVersion bool
}

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(argv []string) int {
	opts, err := parseArgs(argv)
	if err != nil {
		fmt.Fprintf(os.Stderr, "rgb: %s\n", err)
		return 2
	}
	switch {
	case opts.showHelp:
		fmt.Print(usage)
		return 0
	case opts.showVersion:
		fmt.Println("rgb " + version)
		return 0
	case len(opts.rgArgs) == 0:
		fmt.Fprint(os.Stderr, usage)
		return 2
	}

	rgBin, err := exec.LookPath(opts.rgBin)
	if err != nil {
		fmt.Fprintf(os.Stderr, "rgb: cannot find %s on PATH\n", opts.rgBin)
		return 2
	}
	cwd, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(os.Stderr, "rgb: %s\n", err)
		return 2
	}
	cwd = resolve(cwd)

	colors := palette{enabled: wantsColor(opts.colorMode, os.Stdout)}
	matched, err := search(opts, rgBin, cwd, colors)
	if err != nil {
		fmt.Fprintf(os.Stderr, "rgb: %s\n", err)
		return 2
	}
	if !matched {
		return 1
	}
	return 0
}

// labelled is one output line: a hit plus the branch it belongs to, empty when the bytes
// exist only in the working copy.
type labelled struct {
	hit    hit
	branch string
}

// wantsColor follows rg's own rule, since rgb's stdout is the one rg would have inspected.
func wantsColor(mode string, stdout *os.File) bool {
	switch mode {
	case "always", "ansi":
		return true
	case "never":
		return false
	}
	if os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb" {
		return false
	}
	info, err := stdout.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

func search(opts options, rgBin string, cwd string, colors palette) (bool, error) {
	report := func(message string) {
		fmt.Fprintf(os.Stderr, "rgb: %s\n", message)
	}
	warn := func(message string) {
		if opts.verbose {
			report(message)
		}
	}
	phase := timer(opts.verbose)

	shape := classify(opts.rgArgs, valueFlags(rgBin))
	requested := shape.searchPaths(opts.rgArgs)
	absolute := make([]string, 0, len(requested))
	for _, path := range requested {
		if filepath.IsAbs(path) {
			absolute = append(absolute, resolve(filepath.Clean(path)))
			continue
		}
		absolute = append(absolute, resolve(filepath.Join(cwd, path)))
	}

	// The worktree pass is what makes rgb behave like rg: untracked files, files git
	// ignores and directories that are not repositories at all are all covered by it.
	worktree, err := searchTree(rgBin, cwd, opts.rgArgs)
	if err != nil {
		return false, err
	}
	phase("worktree search")
	// Losing the file list only costs speed, since anything unaccounted for is then
	// materialized from git instead of trusted on disk.
	canonical := newPathCanon()
	searched, err := listSearchedFiles(rgBin, cwd, shape.fileListArgs(opts.rgArgs), canonical)
	if err != nil {
		warn(fmt.Sprintf("cannot list searched files, materializing everything: %s", err))
		searched = nil
	}
	phase("file list")

	roots, err := discoverRepositories(absolute)
	if err != nil {
		return false, err
	}
	phase(fmt.Sprintf("discover %d repositories", len(roots)))
	repos := describeAll(roots, opts.refPatterns, opts.jobs, report)
	phase("describe repositories")

	// The base has to contain the repositories as well as the requested paths, since
	// searching a subdirectory still materializes content addressed from the repository root.
	base := commonBase(slices.Concat(absolute, roots))
	// One Rel per repository rather than per file; with a hundred thousand files the
	// difference is seconds.
	prefixes := make(map[string]string, len(repos))
	for _, repo := range repos {
		relative, err := filepath.Rel(base, repo.root)
		if err != nil {
			relative = repo.root
		}
		prefixes[repo.root] = relative
	}
	packPathOf := func(repo *repository, repoRelative string) string {
		prefix := prefixes[repo.root]
		if prefix == "." {
			return repoRelative
		}
		return prefix + "/" + repoRelative
	}
	onDisk := func(repo *repository, repoRelative, oid string) bool {
		if repo.oidOnDisk[repoRelative] != oid {
			return false
		}
		// searched is keyed on symlink-free paths, and so is repo.root, or the two disagree
		// wherever the search path crossed a symlink such as /tmp on macOS.
		_, covered := searched[repo.root+string(filepath.Separator)+repoRelative]
		return covered
	}

	searchPlan := buildPlan(repos, packPathOf, onDisk)
	phase("plan")
	for _, repo := range repos {
		if repo.treeErr != nil {
			report(fmt.Sprintf("%s: %s", repo.root, repo.treeErr))
		}
	}

	lines, err := branchLines(opts, rgBin, warn, searchPlan, base, cwd, shape)
	if err != nil {
		return false, err
	}
	phase("branch search")
	lines = append(lines, worktreeLines(worktree, repos, cwd, canonical)...)

	sort.SliceStable(lines, func(i, j int) bool {
		if lines[i].hit.path != lines[j].hit.path {
			return lines[i].hit.path < lines[j].hit.path
		}
		if lines[i].hit.line != lines[j].hit.line {
			return lines[i].hit.line < lines[j].hit.line
		}
		return lines[i].branch < lines[j].branch
	})

	out := bufio.NewWriter(os.Stdout)
	defer out.Flush()
	for _, line := range lines {
		fmt.Fprintln(out, line.hit.format(line.branch, colors))
	}
	return len(lines) > 0, nil
}

// worktreeLines labels the hits rg found on disk.
// Content that is committed and unmodified is reported under each branch holding it, so
// only genuinely uncommitted bytes stay unlabelled.
func worktreeLines(worktree treeResult, repos []*repository, cwd string, canonical *pathCanon) []labelled {
	var lines []labelled
	for _, found := range worktree.hits {
		absolute := fileOf(found)
		if !filepath.IsAbs(absolute) {
			absolute = filepath.Join(cwd, absolute)
		}
		absolute = canonical.of(absolute)

		branches := []string{""}
		if repo := enclosing(repos, absolute); repo != nil {
			if relative, err := filepath.Rel(repo.root, absolute); err == nil {
				onBranches := repo.branchesOnDisk(relative)
				switch {
				case len(onBranches) > 0:
					branches = onBranches
				case repo.reportedFromGit(relative):
					continue
				}
			}
		}
		for _, name := range branches {
			lines = append(lines, labelled{hit: found, branch: name})
		}
	}
	return lines
}

// fileOf is the path a hit belongs to.
// The line-oriented modes rg formats itself, -c above all, append a count that is not part
// of the path and would defeat every lookup keyed on one.
func fileOf(found hit) string {
	if !found.verbatim {
		return found.path
	}
	if cut := strings.LastIndexByte(found.path, ':'); cut > 0 && isNumber(found.path[cut+1:]) {
		return found.path[:cut]
	}
	return found.path
}

// branchLines searches the content no working copy holds and labels it per branch.
func branchLines(opts options, rgBin string, warn func(string), searchPlan *plan, base, cwd string, shape layout) ([]labelled, error) {
	if len(searchPlan.packs) == 0 {
		return nil, nil
	}

	blobStore, err := newStore(warn)
	if err != nil {
		return nil, err
	}
	defer stopCleanly(blobStore, opts.keepTemp)()

	if err := blobStore.extractAll(searchPlan); err != nil {
		return nil, err
	}
	if opts.verbose {
		fmt.Fprintf(os.Stderr, "rgb: extracted %d blobs\n", len(blobStore.extracted))
	}
	packArgs, err := shape.rebase(opts.rgArgs, cwd, base)
	if err != nil {
		return nil, err
	}
	if opts.verbose {
		fmt.Fprintf(os.Stderr, "rgb: %d files not on disk, in %d packs, %d unique blobs\n",
			searchPlan.files, len(searchPlan.packs), len(blobStore.extracted))
	}

	results, err := searchPacks(rgBin, opts, blobStore, searchPlan.packs, packArgs)
	if err != nil {
		return nil, err
	}
	for _, result := range results {
		if result.note != "" {
			warn(result.note)
		}
	}

	var lines []labelled
	for index, result := range results {
		for _, found := range result.hits {
			owner, known := searchPlan.packs[index].ownerOf(found.path)
			if !known {
				// Output modes that reshape rg's own lines, --null and --no-filename among
				// them, leave nothing to map back to a file.
				// Dropping the line beats abandoning the results that did map.
				warn(fmt.Sprintf("cannot place %q in the searched content", found.path))
				continue
			}
			shown := found
			shown.path = display(filepath.Join(base, found.path), cwd)
			for _, name := range searchPlan.branchesFor[owner] {
				lines = append(lines, labelled{hit: shown, branch: name})
			}
		}
	}
	return lines, nil
}

// display renders a path the way rg would have, relative when it sits under the working
// directory and absolute otherwise.
func display(absolute, cwd string) string {
	if !within(cwd, absolute) {
		return absolute
	}
	relative, err := filepath.Rel(cwd, absolute)
	if err != nil {
		return absolute
	}
	return relative
}

func enclosing(repos []*repository, path string) *repository {
	var deepest *repository
	for _, repo := range repos {
		if !within(repo.root, path) {
			continue
		}
		if deepest == nil || len(repo.root) > len(deepest.root) {
			deepest = repo
		}
	}
	return deepest
}

// listSearchedFiles asks rg which files it walks, since only rg knows how its ignore
// rules, globs and type filters combine.
// Anything it did not walk must be materialized from git even when the working copy holds
// identical bytes.
func listSearchedFiles(rgBin, cwd string, args []string, canonical *pathCanon) (map[string]struct{}, error) {
	result, err := searchTree(rgBin, cwd, args)
	if err != nil {
		return nil, err
	}
	files := make(map[string]struct{}, len(result.hits))
	for _, found := range result.hits {
		path := found.path
		if !filepath.IsAbs(path) {
			path = filepath.Join(cwd, path)
		}
		files[canonical.of(path)] = struct{}{}
	}
	return files, nil
}

// sharedNote reports an rg complaint only when every pack hit it, which separates a
// mistyped glob from a filter that simply does not apply to some branches.
func sharedNote(results []treeResult) string {
	noted := ""
	for _, result := range results {
		if result.note == "" {
			return ""
		}
		noted = result.note
	}
	return noted
}

// searchPacks materializes and searches each pack in one worker, so linking a pack
// overlaps with searching the packs already built.
func searchPacks(rgBin string, opts options, blobStore *store, packs []pack, packArgs []string) ([]treeResult, error) {
	errs := make([]error, len(packs))
	collected := make([]treeResult, len(packs))

	jobs := make(chan int)
	var wg sync.WaitGroup
	for range min(opts.jobs, len(packs)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for index := range jobs {
				dir, err := blobStore.checkout(strconv.Itoa(index), packs[index].files)
				if err != nil {
					errs[index] = err
					continue
				}
				collected[index], errs[index] = searchTree(rgBin, dir, packArgs)
			}
		}()
	}
	for index := range packs {
		jobs <- index
	}
	close(jobs)
	wg.Wait()

	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	return collected, nil
}

// stopCleanly removes the temporary trees on both normal exit and interruption.
func stopCleanly(blobStore *store, keepTemp bool) func() {
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	done := make(chan struct{})

	go func() {
		select {
		case <-signals:
			blobStore.close(false)
			os.Exit(130)
		case <-done:
		}
	}()

	return func() {
		close(done)
		signal.Stop(signals)
		if kept := blobStore.close(keepTemp); kept != "" {
			fmt.Fprintf(os.Stderr, "rgb: kept temporary trees in %s\n", kept)
		}
	}
}

func parseArgs(argv []string) (options, error) {
	opts := options{jobs: runtime.NumCPU(), rgBin: "rg"}
	var explicitRefs []string
	searchHeads, searchRemotes, searchTags := false, false, false
	forwardOnly := false

	takeValue := func(arg string, index *int) (string, error) {
		if _, value, inline := strings.Cut(arg, "="); inline {
			return value, nil
		}
		*index++
		if *index >= len(argv) {
			return "", fmt.Errorf("%s needs a value", arg)
		}
		return argv[*index], nil
	}

	for index := 0; index < len(argv); index++ {
		arg := argv[index]
		if forwardOnly {
			opts.rgArgs = append(opts.rgArgs, arg)
			continue
		}

		name, _, _ := strings.Cut(arg, "=")
		switch name {
		case "--":
			forwardOnly = true
			opts.rgArgs = append(opts.rgArgs, arg)
		case "-h", "--help":
			opts.showHelp = true
			return opts, nil
		case "--version":
			opts.showVersion = true
			return opts, nil
		case "--remotes":
			searchRemotes = true
		case "--tags":
			searchTags = true
		case "--all":
			searchHeads, searchRemotes, searchTags = true, true, true
		case "--color":
			// rgb formats the output, so it owns the decision rg would otherwise make.
			value, err := takeValue(arg, &index)
			if err != nil {
				return opts, err
			}
			switch value {
			case "never", "auto", "always", "ansi":
			default:
				return opts, fmt.Errorf("error parsing flag --color: choice '%s' is unrecognized", value)
			}
			opts.colorMode = value
		case "-p", "--pretty":
			opts.colorMode = "always"
		case "--keep-temp":
			opts.keepTemp = true
		case "--verbose":
			opts.verbose = true
		case "--refs":
			value, err := takeValue(arg, &index)
			if err != nil {
				return opts, err
			}
			explicitRefs = append(explicitRefs, value)
		case "--rg":
			value, err := takeValue(arg, &index)
			if err != nil {
				return opts, err
			}
			opts.rgBin = value
		case "--jobs":
			value, err := takeValue(arg, &index)
			if err != nil {
				return opts, err
			}
			jobs, err := strconv.Atoi(value)
			if err != nil || jobs < 1 {
				return opts, fmt.Errorf("--jobs needs a positive number, got %q", value)
			}
			opts.jobs = jobs
		default:
			opts.rgArgs = append(opts.rgArgs, arg)
		}
	}

	opts.refPatterns = explicitRefs
	if len(opts.refPatterns) == 0 {
		searchHeads = true
	}
	if searchHeads {
		opts.refPatterns = append(opts.refPatterns, "refs/heads")
	}
	if searchRemotes {
		opts.refPatterns = append(opts.refPatterns, "refs/remotes")
	}
	if searchTags {
		opts.refPatterns = append(opts.refPatterns, "refs/tags")
	}

	return opts, nil
}

// timer reports how long each phase took, which is the only way to tell whether a slow
// run is spent in rg, in git or in materializing files.
func timer(enabled bool) func(string) {
	if !enabled {
		return func(string) {}
	}
	last := time.Now()
	return func(name string) {
		now := time.Now()
		fmt.Fprintf(os.Stderr, "rgb: %-28s %6dms\n", name, now.Sub(last).Milliseconds())
		last = now
	}
}

// describeAll inspects repositories concurrently, since each one costs several git
// invocations and a tree of hundreds of repositories is otherwise dominated by that wait.
// A repository git refuses to read is reported and skipped the way rg reports an unreadable
// directory, because one broken .git among hundreds must not cost the whole search.
func describeAll(roots []string, refPatterns []string, jobs int, report func(string)) []*repository {
	described := make([]*repository, len(roots))
	errs := make([]error, len(roots))

	queue := make(chan int)
	var wg sync.WaitGroup
	for range min(jobs, max(len(roots), 1)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for index := range queue {
				described[index], errs[index] = describe(roots[index], refPatterns)
			}
		}()
	}
	for index := range roots {
		queue <- index
	}
	close(queue)
	wg.Wait()

	var repos []*repository
	for index, err := range errs {
		if err != nil {
			report(fmt.Sprintf("%s: %s", roots[index], err))
			continue
		}
		if described[index] != nil {
			repos = append(repos, described[index])
		}
	}
	return repos
}
