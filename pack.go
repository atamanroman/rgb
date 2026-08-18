package main

import "sort"

// pair is a file as git stores it. Two branches holding the same path at the same blob
// are indistinguishable to rg, so the pair is the unit of work rgb deduplicates on.
type pair struct {
	path string
	oid  string
}

// pack is a set of pairs with no repeated path, so it can be materialized as one
// directory of real repo-relative paths.
type pack struct {
	files []blobEntry
	owner map[string]string
}

type plan struct {
	packs       []pack
	branchesFor map[pair][]string
	files       int
}

// buildPlan groups every distinct file across all branches into as few packs as
// possible. A path needs a second pack only when branches disagree on its content, so
// the pack count is the largest number of versions any single path has, not the number
// of branches.
func buildPlan(branches []branch) (*plan, error) {
	entriesByTree := make(map[string][]blobEntry)
	for _, current := range branches {
		if _, done := entriesByTree[current.tree]; done {
			continue
		}
		entries, err := listTree(current.tree)
		if err != nil {
			return nil, err
		}
		entriesByTree[current.tree] = entries
	}

	result := &plan{branchesFor: make(map[pair][]string)}
	for _, current := range branches {
		for _, entry := range entriesByTree[current.tree] {
			key := pair{path: entry.path, oid: entry.oid}
			result.branchesFor[key] = append(result.branchesFor[key], current.name)
		}
	}

	for _, key := range sortedPairs(result.branchesFor) {
		result.assign(key)
	}
	return result, nil
}

func (p *plan) assign(key pair) {
	for index := range p.packs {
		if _, taken := p.packs[index].owner[key.path]; taken {
			continue
		}
		p.packs[index].add(key)
		p.files++
		return
	}

	fresh := pack{owner: make(map[string]string)}
	fresh.add(key)
	p.packs = append(p.packs, fresh)
	p.files++
}

func (p *pack) add(key pair) {
	p.owner[key.path] = key.oid
	p.files = append(p.files, blobEntry{oid: key.oid, path: key.path})
}

// ownerOf maps a line of rg output back to the file it came from. Line-oriented modes
// such as -c append their own suffix, so the longest matching path prefix wins.
func (p *pack) ownerOf(reported string) (pair, bool) {
	if oid, found := p.owner[reported]; found {
		return pair{path: reported, oid: oid}, true
	}
	for cut := len(reported) - 1; cut > 0; cut-- {
		if reported[cut] != ':' {
			continue
		}
		if oid, found := p.owner[reported[:cut]]; found {
			return pair{path: reported[:cut], oid: oid}, true
		}
	}
	return pair{}, false
}

func sortedPairs(from map[pair][]string) []pair {
	keys := make([]pair, 0, len(from))
	for key := range from {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].path != keys[j].path {
			return keys[i].path < keys[j].path
		}
		return keys[i].oid < keys[j].oid
	})
	return keys
}
