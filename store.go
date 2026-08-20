package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// store materializes git trees on disk so the real rg binary can walk them.
// Every blob is written once and hardlinked into each tree that references it.
type store struct {
	root  string
	blobs string
	trees string
	// readersMu guards readers alone, which extraction adds to while the signal handler may
	// be closing them all on the way out.
	readersMu sync.Mutex
	readers   map[string]*blobReader
	extracted map[string]struct{}
	warnMu    sync.Mutex
	warn      func(string)
}

func newStore(warn func(string)) (*store, error) {
	root, err := os.MkdirTemp("", "rgb-")
	if err != nil {
		return nil, err
	}
	s := &store{
		root:      root,
		blobs:     filepath.Join(root, "blobs"),
		trees:     filepath.Join(root, "trees"),
		readers:   make(map[string]*blobReader),
		extracted: make(map[string]struct{}),
		warn:      warn,
	}
	for _, dir := range []string{s.blobs, s.trees} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			os.RemoveAll(root)
			return nil, err
		}
	}
	return s, nil
}

// readerFor keeps one cat-file process per repository, which beats a fork per blob when
// hundreds of repositories are in play.
func (s *store) readerFor(repoRoot string) (*blobReader, error) {
	s.readersMu.Lock()
	defer s.readersMu.Unlock()
	if reader, done := s.readers[repoRoot]; done {
		return reader, nil
	}
	reader, err := newBlobReader(repoRoot)
	if err != nil {
		return nil, err
	}
	s.readers[repoRoot] = reader
	return reader, nil
}

func (s *store) blobPath(oid string) string {
	return filepath.Join(s.blobs, oid[:2], oid)
}

// extractAll writes every distinct blob exactly once.
// Sharing one cat-file process for the whole run costs far less than a fork per blob, and
// every tree that references a blob later hardlinks to this single copy.
func (s *store) extractAll(searchPlan *plan) error {
	for _, current := range searchPlan.packs {
		for _, entry := range current.files {
			if _, done := s.extracted[entry.oid]; done {
				continue
			}
			reader, err := s.readerFor(entry.repoRoot)
			if err != nil {
				return err
			}
			path := s.blobPath(entry.oid)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				return err
			}
			if err := reader.writeTo(entry.oid, path); err != nil {
				return err
			}
			s.extracted[entry.oid] = struct{}{}
		}
	}
	return nil
}

// checkout builds one directory holding every blob of a tree, keeping real repo-relative
// paths so rg's own -g, -t and path arguments anchor exactly as in a working copy.
// Safe to call concurrently: each tree owns its directory and the blobs are already
// extracted, so only the warning channel is shared.
func (s *store) checkout(id string, entries []fileKey) (string, error) {
	dir := filepath.Join(s.trees, id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}

	// Re-walking every path component per file dominates the cost on wide trees.
	made := map[string]struct{}{dir: {}}
	for _, entry := range entries {
		if !safeRelPath(entry.packPath) {
			s.reportOnce(fmt.Sprintf("skipping unsafe path %q", entry.packPath))
			continue
		}

		dest := filepath.Join(dir, entry.packPath)
		parent := filepath.Dir(dest)
		if _, done := made[parent]; !done {
			if err := os.MkdirAll(parent, 0o700); err != nil {
				return "", err
			}
			made[parent] = struct{}{}
		}

		source := s.blobPath(entry.oid)
		if err := os.Link(source, dest); err == nil {
			continue
		} else if os.IsExist(err) {
			// A case-insensitive filesystem cannot hold paths git considers distinct.
			s.reportOnce(fmt.Sprintf("skipping %q, path collides on this filesystem", entry.packPath))
			continue
		}
		if err := copyFile(source, dest); err != nil {
			return "", err
		}
	}
	return dir, nil
}

func (s *store) reportOnce(message string) {
	s.warnMu.Lock()
	defer s.warnMu.Unlock()
	s.warn(message)
}

func (s *store) close(keep bool) string {
	s.readersMu.Lock()
	readers := s.readers
	s.readers = make(map[string]*blobReader)
	s.readersMu.Unlock()

	for _, reader := range readers {
		reader.close()
	}
	if keep {
		return s.root
	}
	os.RemoveAll(s.root)
	return ""
}

func safeRelPath(path string) bool {
	if path == "" || filepath.IsAbs(path) || strings.HasPrefix(path, "/") {
		return false
	}
	for _, part := range strings.Split(path, "/") {
		if part == ".." {
			return false
		}
	}
	return true
}

func copyFile(source, dest string) error {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.Create(dest)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
