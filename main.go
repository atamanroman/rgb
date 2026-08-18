package main

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

const version = "0.1.0"

const usage = `rgb ` + version + ` — run ripgrep across every git branch.

Usage:
  rgb [rgb flags] <rg flags and pattern>

Materializes the tracked files of every branch into temporary directories and runs the
real rg inside them, so every rg flag behaves as it would in a working copy. Results
are printed as git:<branch>:<path>:<line>:<text>.

Branches overlap heavily, so a path is searched once per distinct content and the hits
are reported under each branch holding it. Searching 30 branches usually costs about as
much as searching one.

rgb flags:
  --remotes         also search refs/remotes
  --tags            also search refs/tags
  --all             search refs/heads, refs/remotes and refs/tags
  --refs <pattern>  search this ref pattern instead of the default (repeatable)
  --jobs <n>        directories to search concurrently (default: CPU count)
  --rg <path>       rg binary to use (default: rg from PATH)
  --keep-temp       keep the temporary directories and print their location
  --verbose         report branch, file and blob counts on stderr
  -h, --help        show this help
  --version         show the rgb version

Everything rgb does not recognize is forwarded to rg verbatim. Arguments after -- are
never interpreted by rgb.

Examples:
  rgb 'TODO'
  rgb --all -t go -A2 'func main'
  rgb --refs 'refs/heads/feature/*' -i 'api_key'

Notes:
  Only tracked, non-symlink files are searched. As in a real checkout, rg skips hidden
  files unless you pass --hidden. Since every materialized file is tracked by git,
  .gitignore rules never exclude anything.

  Paths are relative to the directory you run rgb in, exactly as with rg and git grep,
  and must live inside it. An absolute path elsewhere is refused rather than quietly
  searched on disk, because only branch content is searched.

Exit codes: 0 a match was found, 1 no match, 2 an error occurred.
`

type options struct {
	refPatterns []string
	jobs        int
	keepTemp    bool
	verbose     bool
	rgBin       string
	rgArgs      []string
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

	if err := requireGitRepo(); err != nil {
		fmt.Fprintf(os.Stderr, "rgb: %s\n", err)
		return 2
	}
	rgBin, err := exec.LookPath(opts.rgBin)
	if err != nil {
		fmt.Fprintf(os.Stderr, "rgb: cannot find %s on PATH\n", opts.rgBin)
		return 2
	}

	// git ls-tree reports paths relative to the working directory, so that is the root
	// the materialized trees mirror and the root path arguments resolve against.
	searchRoot, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(os.Stderr, "rgb: %s\n", err)
		return 2
	}
	opts.rgArgs, err = rebase(opts.rgArgs, searchRoot, valueFlags(rgBin))
	if err != nil {
		fmt.Fprintf(os.Stderr, "rgb: %s\n", err)
		return 2
	}

	branches, err := listBranches(opts.refPatterns)
	if err != nil {
		fmt.Fprintf(os.Stderr, "rgb: %s\n", err)
		return 2
	}
	if len(branches) == 0 {
		fmt.Fprintf(os.Stderr, "rgb: no refs matched %s\n", strings.Join(opts.refPatterns, " "))
		return 2
	}

	matched, err := search(opts, rgBin, branches)
	if err != nil {
		fmt.Fprintf(os.Stderr, "rgb: %s\n", err)
		return 2
	}
	if !matched {
		return 1
	}
	return 0
}

func search(opts options, rgBin string, branches []branch) (bool, error) {
	warn := func(message string) {
		if opts.verbose {
			fmt.Fprintf(os.Stderr, "rgb: %s\n", message)
		}
	}

	blobStore, err := newStore(warn)
	if err != nil {
		return false, err
	}
	defer stopCleanly(blobStore, opts.keepTemp)()

	// A path held at the same blob by several branches gives rg identical results, so
	// every distinct file is searched exactly once and its hits are relabelled per
	// branch afterwards.
	searchPlan, err := buildPlan(branches)
	if err != nil {
		return false, err
	}
	if err := blobStore.extractAll(searchPlan); err != nil {
		return false, err
	}
	if opts.verbose {
		fmt.Fprintf(os.Stderr, "rgb: %d branches, %d distinct files in %d packs, %d unique blobs\n",
			len(branches), searchPlan.files, len(searchPlan.packs), len(blobStore.extracted))
	}

	results, err := searchPacks(rgBin, opts, blobStore, searchPlan.packs)
	if err != nil {
		return false, err
	}
	if note := sharedNote(results); note != "" {
		return false, fmt.Errorf("rg failed on every branch: %s", note)
	}
	for _, result := range results {
		if result.note != "" {
			warn(result.note)
		}
	}

	byBranch, err := attribute(searchPlan, results)
	if err != nil {
		return false, err
	}

	out := bufio.NewWriter(os.Stdout)
	defer out.Flush()

	matched := false
	for _, current := range branches {
		for _, found := range byBranch[current.name] {
			fmt.Fprintln(out, found.format(current.name))
			matched = true
		}
	}
	return matched, nil
}

// attribute turns pack-relative hits back into per-branch hits, since a single searched
// file can belong to many branches.
//
// A hit that maps to no branch means rg escaped the materialized tree and searched the
// real filesystem, so reporting it would be a lie and dropping it would hide the
// mistake. Both are worse than failing.
func attribute(searchPlan *plan, results []treeResult) (map[string][]hit, error) {
	byBranch := make(map[string][]hit)
	for index, result := range results {
		for _, found := range result.hits {
			owner, known := searchPlan.packs[index].ownerOf(found.path)
			if !known {
				return nil, fmt.Errorf("rg reported %q, which is not part of the searched branch content; paths must live inside the directory rgb runs in", found.path)
			}
			for _, name := range searchPlan.branchesFor[owner] {
				byBranch[name] = append(byBranch[name], found)
			}
		}
	}

	for name := range byBranch {
		hits := byBranch[name]
		sort.SliceStable(hits, func(i, j int) bool {
			if hits[i].path != hits[j].path {
				return hits[i].path < hits[j].path
			}
			return hits[i].line < hits[j].line
		})
	}
	return byBranch, nil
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
func searchPacks(rgBin string, opts options, blobStore *store, packs []pack) ([]treeResult, error) {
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
				collected[index], errs[index] = searchTree(rgBin, dir, opts.rgArgs)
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
