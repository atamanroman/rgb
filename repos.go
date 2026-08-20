package main

import (
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type repository struct {
	root     string
	branches []branch
	// oidOnDisk maps a repo-relative path to the blob the working copy holds, but only
	// for tracked files that are unmodified.
	// Their bytes are already on disk, so rg finds them in the worktree pass and they
	// never need materializing.
	oidOnDisk map[string]string
	// labels records which branches hold the on-disk version of a path, so a worktree
	// hit can be reported per branch without searching the same bytes again.
	labels map[string][]string
	// repeated holds the paths whose on-disk bytes are materialized anyway, because rg did
	// not walk them where they live.
	// The branch pass reports that content with its labels, so the worktree pass must not
	// repeat it unlabelled and claim it is uncommitted.
	repeated map[string]struct{}
	trees    map[string][]blobEntry
	treeErr  error
}

// entriesFor lists a tree once per repository, since branches commonly share one.
func (r *repository) entriesFor(tree string) []blobEntry {
	if entries, done := r.trees[tree]; done {
		return entries
	}
	entries, err := listTreeIn(r.root, tree)
	if err != nil && r.treeErr == nil {
		r.treeErr = err
	}
	r.trees[tree] = entries
	return entries
}

func (r *repository) labelOnDisk(path, branchName string) {
	r.labels[path] = append(r.labels[path], branchName)
}

// branchesOnDisk reports the branches whose content matches what the working copy holds
// at that path, which is empty for untracked or modified files.
func (r *repository) branchesOnDisk(path string) []string {
	return r.labels[path]
}

func (r *repository) markRepeated(path string) {
	r.repeated[path] = struct{}{}
}

// reportedFromGit reports whether the branch pass already covers the bytes on disk at this
// path, which makes an unlabelled worktree line a duplicate rather than an uncommitted hit.
func (r *repository) reportedFromGit(path string) bool {
	_, found := r.repeated[path]
	return found
}

// discoverRepositories walks the search paths looking for repositories, so rgb works
// anywhere rg works rather than only inside a single repository.
func discoverRepositories(searchPaths []string) ([]string, error) {
	seen := make(map[string]struct{})
	var roots []string

	for _, start := range searchPaths {
		// A path may name a file that only exists on another branch, so the repository
		// holding it is looked up from the nearest ancestor that is actually present.
		anchor, found := nearestDirectory(start)
		if !found {
			continue
		}

		// A bare repository has no .git directory to find, and no working copy either.
		if bare, err := gitOutputIn(anchor, "rev-parse", "--is-bare-repository"); err == nil &&
			strings.TrimSpace(string(bare)) == "true" {
			if root, err := gitOutputIn(anchor, "rev-parse", "--absolute-git-dir"); err == nil {
				bareRoot := resolve(strings.TrimSpace(string(root)))
				if _, done := seen[bareRoot]; !done {
					seen[bareRoot] = struct{}{}
					roots = append(roots, bareRoot)
				}
				continue
			}
		}

		// A path inside a repository should search that repository, the way git does.
		if root, found := enclosingRepository(anchor); found {
			root = resolve(root)
			if _, done := seen[root]; !done {
				seen[root] = struct{}{}
				roots = append(roots, root)
			}
		}

		// Only a directory that exists has a tree under it worth walking.
		// Escalating to an ancestor here would search whatever else that ancestor holds, and
		// for a mistyped absolute path the ancestor is the filesystem root.
		if info, err := os.Stat(start); err != nil || !info.IsDir() {
			continue
		}

		walkErr := filepath.WalkDir(start, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if entry.Name() != ".git" || !marksRepository(path) {
				return nil
			}
			root := resolve(filepath.Dir(path))
			if _, done := seen[root]; !done {
				seen[root] = struct{}{}
				roots = append(roots, root)
			}
			if entry.IsDir() {
				return fs.SkipDir
			}
			// Returning SkipDir for a file would abandon the rest of its directory.
			return nil
		})
		if walkErr != nil {
			return nil, walkErr
		}
	}

	sort.Strings(roots)
	return roots, nil
}

// nearestDirectory walks up until it finds something that exists and is a directory.
func nearestDirectory(path string) (string, bool) {
	for current := path; ; {
		if info, err := os.Stat(current); err == nil {
			if info.IsDir() {
				return current, true
			}
			return filepath.Dir(current), true
		}
		parent := filepath.Dir(current)
		if parent == current {
			return "", false
		}
		current = parent
	}
}

func enclosingRepository(dir string) (string, bool) {
	for current := dir; ; {
		if marksRepository(filepath.Join(current, ".git")) {
			return current, true
		}
		parent := filepath.Dir(current)
		if parent == current {
			return "", false
		}
		current = parent
	}
}

// marksRepository reports whether this .git path is a repository marker.
// A linked worktree and a submodule hold a file pointing at the real git directory rather
// than a directory of their own, and both are repositories rgb can search.
func marksRepository(gitPath string) bool {
	info, err := os.Lstat(gitPath)
	if err != nil {
		return false
	}
	if info.IsDir() {
		return true
	}
	if !info.Mode().IsRegular() {
		return false
	}

	file, err := os.Open(gitPath)
	if err != nil {
		return false
	}
	defer file.Close()
	prefix := make([]byte, len("gitdir: "))
	read, _ := io.ReadFull(file, prefix)
	return string(prefix[:read]) == "gitdir: "
}

// describe collects everything rgb needs to know about one repository: which refs to
// search and which of its files the working copy already holds unmodified.
func describe(root string, refPatterns []string) (*repository, error) {
	branches, err := listBranchesIn(root, refPatterns)
	if err != nil {
		return nil, err
	}
	if len(branches) == 0 {
		return nil, nil
	}

	// A bare repository holds nothing on disk, so every version has to come from git.
	onDisk := make(map[string]string)
	if !isBare(root) {
		head, err := headEntries(root)
		if err != nil {
			return nil, err
		}
		dirty, err := dirtyPaths(root)
		if err != nil {
			return nil, err
		}
		for _, entry := range head {
			if _, changed := dirty[entry.path]; changed {
				continue
			}
			onDisk[entry.path] = entry.oid
		}
	}

	return &repository{
		root:      root,
		branches:  branches,
		oidOnDisk: onDisk,
		labels:    make(map[string][]string),
		repeated:  make(map[string]struct{}),
		trees:     make(map[string][]blobEntry),
	}, nil
}

func isBare(root string) bool {
	out, err := gitOutputIn(root, "rev-parse", "--is-bare-repository")
	return err == nil && strings.TrimSpace(string(out)) == "true"
}

func headEntries(root string) ([]blobEntry, error) {
	if _, err := gitOutputIn(root, "rev-parse", "--verify", "HEAD"); err != nil {
		return nil, nil
	}
	return listTreeIn(root, "HEAD")
}

// dirtyPaths reports every path whose working copy differs from HEAD, so those files are
// materialized from git rather than trusted on disk.
func dirtyPaths(root string) (map[string]struct{}, error) {
	out, err := gitOutputIn(root, "status", "--porcelain", "-z", "--untracked-files=no")
	if err != nil {
		return nil, err
	}

	changed := make(map[string]struct{})
	records := strings.Split(string(out), "\x00")
	for index := 0; index < len(records); index++ {
		record := records[index]
		if len(record) < 4 {
			continue
		}
		status, path := record[:2], record[3:]
		changed[path] = struct{}{}
		// A rename reports the old path in the following record.
		if strings.ContainsAny(status, "RC") {
			index++
			if index < len(records) {
				changed[records[index]] = struct{}{}
			}
		}
	}
	return changed, nil
}
