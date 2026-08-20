package main

import (
	"sort"
	"strings"
)

// fileKey identifies one version of one file: where it came from, which blob it is, and
// where it sits in the mirrored layout rg walks.
// Two branches sharing a key give rg identical results, so a key is searched at most once.
type fileKey struct {
	packPath string
	repoRoot string
	oid      string
}

// pack is a set of keys with no repeated path, so it can be materialized as one
// directory whose layout mirrors the real one.
type pack struct {
	files []fileKey
	owner map[string]fileKey
}

type plan struct {
	packs       []pack
	branchesFor map[fileKey][]string
	files       int
}

// buildPlan collects every file version that is not already readable on disk.
// Content the working copy holds unmodified is found by the worktree pass instead, which is
// what keeps scanning hundreds of clean repositories close to the cost of plain rg.
func buildPlan(repos []*repository, packPathOf func(*repository, string) string, onDisk func(*repository, string, string) bool) *plan {
	built := &plan{branchesFor: make(map[fileKey][]string)}

	for _, repo := range repos {
		for _, current := range repo.branches {
			for _, entry := range repo.entriesFor(current.tree) {
				key := fileKey{
					packPath: packPathOf(repo, entry.path),
					repoRoot: repo.root,
					oid:      entry.oid,
				}
				if onDisk(repo, entry.path, entry.oid) {
					// Already searched in the worktree pass; only the label is missing.
					repo.labelOnDisk(entry.path, current.name)
					continue
				}
				if repo.oidOnDisk[entry.path] == entry.oid {
					// The working copy holds these bytes but rg did not walk them, so this
					// pass reports them and the worktree pass must stay quiet about it.
					repo.markRepeated(entry.path)
				}
				built.branchesFor[key] = append(built.branchesFor[key], current.name)
			}
		}
	}

	for _, key := range sortedKeys(built.branchesFor) {
		built.assign(key)
	}
	return built
}

func (p *plan) assign(key fileKey) {
	for index := range p.packs {
		if _, taken := p.packs[index].owner[key.packPath]; taken {
			continue
		}
		p.packs[index].add(key)
		p.files++
		return
	}

	fresh := pack{owner: make(map[string]fileKey)}
	fresh.add(key)
	p.packs = append(p.packs, fresh)
	p.files++
}

func (p *pack) add(key fileKey) {
	p.owner[key.packPath] = key
	p.files = append(p.files, key)
}

// ownerOf maps a line of rg output back to the file it came from.
// Line-oriented modes such as -c append their own suffix, so the longest matching path
// prefix wins.
func (p *pack) ownerOf(reported string) (fileKey, bool) {
	// rg prefixes results with ./ when it is given . as the path to search.
	reported = strings.TrimPrefix(reported, "./")
	if key, found := p.owner[reported]; found {
		return key, true
	}
	for cut := len(reported) - 1; cut > 0; cut-- {
		if reported[cut] != ':' {
			continue
		}
		if key, found := p.owner[reported[:cut]]; found {
			return key, true
		}
	}
	return fileKey{}, false
}

func sortedKeys(from map[fileKey][]string) []fileKey {
	keys := make([]fileKey, 0, len(from))
	for key := range from {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].packPath != keys[j].packPath {
			return keys[i].packPath < keys[j].packPath
		}
		if keys[i].repoRoot != keys[j].repoRoot {
			return keys[i].repoRoot < keys[j].repoRoot
		}
		return keys[i].oid < keys[j].oid
	})
	return keys
}
