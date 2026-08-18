package main

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
)

type branch struct {
	name string
	tree string
}

type blobEntry struct {
	oid  string
	path string
}

func gitOutput(args ...string) ([]byte, error) {
	return gitOutputIn("", args...)
}

func gitOutputIn(dir string, args ...string) ([]byte, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = err.Error()
		}
		return nil, fmt.Errorf("git %s: %s", strings.Join(args, " "), detail)
	}
	return stdout.Bytes(), nil
}

// listBranchesIn resolves every ref under the given patterns to the tree it points at,
// so bare repos and annotated tags work without a checkout.
func listBranchesIn(dir string, patterns []string) ([]branch, error) {
	args := append([]string{"for-each-ref", "--format=%(tree)%09%(*tree)%09%(refname)%09%(refname:short)"}, patterns...)
	out, err := gitOutputIn(dir, args...)
	if err != nil {
		return nil, err
	}

	var branches []branch
	for _, line := range strings.Split(strings.TrimRight(string(out), "\n"), "\n") {
		if line == "" {
			continue
		}
		fields := strings.SplitN(line, "\t", 4)
		if len(fields) != 4 {
			continue
		}
		tree, derefTree, fullName, name := fields[0], fields[1], fields[2], fields[3]
		if tree == "" {
			tree = derefTree
		}
		// A symref such as refs/remotes/origin/HEAD only duplicates its target.
		if tree == "" || strings.HasSuffix(fullName, "/HEAD") {
			continue
		}
		branches = append(branches, branch{name: name, tree: tree})
	}

	sort.Slice(branches, func(i, j int) bool { return branches[i].name < branches[j].name })
	return branches, nil
}

func listTreeIn(dir, tree string) ([]blobEntry, error) {
	out, err := gitOutputIn(dir, "ls-tree", "-r", "-z", "--full-tree", tree)
	if err != nil {
		return nil, err
	}

	var entries []blobEntry
	for _, record := range strings.Split(string(out), "\x00") {
		if record == "" {
			continue
		}
		tab := strings.IndexByte(record, '\t')
		if tab < 0 {
			continue
		}
		meta := strings.Fields(record[:tab])
		if len(meta) != 3 || meta[1] != "blob" {
			continue
		}
		if meta[0] != "100644" && meta[0] != "100755" {
			continue
		}
		entries = append(entries, blobEntry{oid: meta[2], path: record[tab+1:]})
	}
	return entries, nil
}

// blobReader keeps a single long-lived cat-file process, avoiding one fork per blob.
type blobReader struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout *bufio.Reader
}

func newBlobReader(dir string) (*blobReader, error) {
	cmd := exec.Command("git", "cat-file", "--batch")
	cmd.Dir = dir
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &blobReader{cmd: cmd, stdin: stdin, stdout: bufio.NewReaderSize(stdout, 1<<20)}, nil
}

func (b *blobReader) writeTo(oid, dest string) error {
	if _, err := fmt.Fprintf(b.stdin, "%s\n", oid); err != nil {
		return err
	}

	header, err := b.stdout.ReadString('\n')
	if err != nil {
		return err
	}
	fields := strings.Fields(header)
	if len(fields) != 3 || fields[1] != "blob" {
		return fmt.Errorf("cat-file said %q for %s", strings.TrimSpace(header), oid)
	}
	size, err := strconv.ParseInt(fields[2], 10, 64)
	if err != nil {
		return fmt.Errorf("cat-file size %q for %s", fields[2], oid)
	}

	file, err := os.Create(dest)
	if err != nil {
		return err
	}
	_, copyErr := io.CopyN(file, b.stdout, size)
	closeErr := file.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}

	_, err = b.stdout.Discard(1)
	return err
}

func (b *blobReader) close() error {
	if err := b.stdin.Close(); err != nil {
		return err
	}
	return b.cmd.Wait()
}
