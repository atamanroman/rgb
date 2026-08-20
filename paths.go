package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// Used only when rg cannot report its own flags.
// Numeric-valued flags are irrelevant here, since a number is never mistaken for an
// absolute path.
var fallbackValueFlags = []string{
	"-e", "--regexp",
	"-f", "--file",
	"-g", "--glob", "--iglob",
	"-r", "--replace",
	"-t", "--type", "-T", "--type-not", "--type-add",
	"--ignore-file", "--pre", "--pre-glob",
	"--path-separator", "--context-separator",
	"--colors", "--sort", "--sortr", "--engine",
}

// valueFlags asks rg which flags consume a following argument.
// Deriving this from the installed rg beats hardcoding a table that silently drifts as rg
// gains flags.
func valueFlags(rgBin string) map[string]struct{} {
	flags := make(map[string]struct{})

	out, err := exec.Command(rgBin, "--generate", "complete-fish").Output()
	if err == nil {
		for _, line := range strings.Split(string(out), "\n") {
			if !strings.HasPrefix(line, "complete ") {
				continue
			}

			// Lines read: complete -c rg -s A -l after-context -d 'Show NUM ...' -r -f
			// The -r marking a required value can sit between quoted sections, so those
			// are removed before the flags are read.
			fields := strings.Fields(unquote(line))
			if !slices.Contains(fields, "-r") {
				continue
			}
			for index, field := range fields[:max(len(fields)-1, 0)] {
				switch field {
				case "-s":
					flags["-"+fields[index+1]] = struct{}{}
				case "-l":
					flags["--"+fields[index+1]] = struct{}{}
				}
			}
		}
	}

	if len(flags) == 0 {
		for _, flag := range fallbackValueFlags {
			flags[flag] = struct{}{}
		}
	}
	return flags
}

// unquote drops single-quoted sections, which is enough to read fish completion lines
// where descriptions and candidate lists would otherwise be mistaken for flags.
func unquote(line string) string {
	var bare strings.Builder
	quoted := false
	for index := 0; index < len(line); index++ {
		switch character := line[index]; {
		case character == '\\' && index+1 < len(line):
			index++
		case character == '\'':
			quoted = !quoted
		case !quoted:
			bare.WriteByte(character)
		}
	}
	return bare.String()
}

// layout records which arguments are the pattern and which are paths, told apart the way
// rg does it: the first positional is the pattern unless -e or -f supplied one, and
// every positional after that is a path.
type layout struct {
	patternIndex int
	pathIndexes  []int
}

// shortFlags reads a run-together argument such as -it the way rg does: every letter is a
// flag of its own until one takes a value, which swallows the rest of the cluster or, when
// it is the last letter, the argument that follows.
func shortFlags(arg string, takesValue map[string]struct{}) (flags []string, consumesNext bool) {
	for index := 1; index < len(arg); index++ {
		flag := "-" + string(arg[index])
		flags = append(flags, flag)
		if _, needsValue := takesValue[flag]; needsValue {
			return flags, index == len(arg)-1
		}
	}
	return flags, false
}

func isShortCluster(arg string) bool {
	return strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && arg != "-"
}

func suppliesPattern(flag string) bool {
	return flag == "-e" || flag == "--regexp" || flag == "-f" || flag == "--file"
}

func classify(args []string, takesValue map[string]struct{}) layout {
	found := layout{patternIndex: -1}
	var positionals []int
	patternCameFromFlag := false

	expectValue, flagsEnded := false, false
	for index, arg := range args {
		switch {
		case expectValue:
			expectValue = false
		case flagsEnded:
			positionals = append(positionals, index)
		case arg == "--":
			flagsEnded = true
		case isShortCluster(arg):
			flags, consumesNext := shortFlags(arg, takesValue)
			expectValue = consumesNext
			patternCameFromFlag = patternCameFromFlag || slices.ContainsFunc(flags, suppliesPattern)
		case strings.HasPrefix(arg, "--"):
			name, _, inline := strings.Cut(arg, "=")
			patternCameFromFlag = patternCameFromFlag || suppliesPattern(name)
			if _, needsValue := takesValue[name]; needsValue && !inline {
				expectValue = true
			}
		default:
			// A lone "-" reaches here, which is rg's name for stdin rather than a flag.
			positionals = append(positionals, index)
		}
	}

	if !patternCameFromFlag && len(positionals) > 0 {
		found.patternIndex = positionals[0]
		positionals = positionals[1:]
	}
	found.pathIndexes = positionals
	return found
}

// searchPaths returns the paths rg would walk, defaulting to the working directory the
// way rg does when given none.
func (l layout) searchPaths(args []string) []string {
	if len(l.pathIndexes) == 0 {
		return []string{"."}
	}
	paths := make([]string, 0, len(l.pathIndexes))
	for _, index := range l.pathIndexes {
		paths = append(paths, args[index])
	}
	return paths
}

// rebase rewrites the path arguments to address the mirrored layout the packs are built
// in, so rg resolves them against materialized branch content instead of the real files.
func (l layout) rebase(args []string, cwd, base string) ([]string, error) {
	rebased := make([]string, len(args))
	copy(rebased, args)

	for _, index := range l.pathIndexes {
		absolute := args[index]
		if !filepath.IsAbs(absolute) {
			absolute = filepath.Join(cwd, absolute)
		}
		// The base was derived from resolved paths, so these must be resolved too or the
		// two disagree wherever a symlink such as /var is involved.
		absolute = resolve(absolute)
		relative, err := filepath.Rel(base, absolute)
		if err != nil {
			return nil, fmt.Errorf("cannot place %s under %s: %w", args[index], base, err)
		}
		rebased[index] = relative
	}
	if len(l.pathIndexes) == 0 {
		relative, err := filepath.Rel(base, cwd)
		if err != nil {
			return nil, err
		}
		rebased = append(rebased, relative)
	}
	return rebased, nil
}

// Flags that shape output rather than traversal.
// Listing files does not accept them, and several refuse to run without a pattern, which
// the file list pass drops.
var outputOnlyFlags = map[string]struct{}{
	"-l": {}, "--files-with-matches": {}, "--files-without-match": {},
	"-c": {}, "--count": {}, "--count-matches": {},
	"-o": {}, "--only-matching": {}, "--vimgrep": {}, "--json": {},
	"--passthru": {}, "--stats": {}, "-r": {}, "--replace": {},
	"--heading": {}, "--no-heading": {},
}

// fileListArgs turns the arguments into an rg invocation that only lists the files rg
// would search.
// Asking rg directly is the sole reliable way to know which files the worktree pass
// covered, since that depends on ignore rules, globs and type filters.
func (l layout) fileListArgs(args []string) []string {
	listed := []string{"--files"}
	skipValue := false
	for index, arg := range args {
		if skipValue {
			skipValue = false
			continue
		}
		if index == l.patternIndex {
			continue
		}
		name, _, inline := strings.Cut(arg, "=")
		if _, dropped := outputOnlyFlags[name]; dropped {
			// -r takes a value that would otherwise look like a path.
			skipValue = !inline && (name == "-r" || name == "--replace")
			continue
		}
		listed = append(listed, arg)
	}
	return listed
}

// commonBase is the deepest directory containing every search path, and becomes the root
// the materialized layout mirrors.
func commonBase(paths []string) string {
	if len(paths) == 0 {
		return string(filepath.Separator)
	}

	base := paths[0]
	if info, err := os.Stat(base); err != nil || !info.IsDir() {
		base = filepath.Dir(base)
	}
	for _, path := range paths[1:] {
		for !within(base, path) {
			parent := filepath.Dir(base)
			if parent == base {
				return base
			}
			base = parent
		}
	}
	return base
}

// resolve follows symlinks so that paths from git, from the walk and from the shell can
// be compared.
// On macOS /tmp and /var are symlinks, so without this the same directory has two names and
// nothing lines up.
func resolve(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	// The path need not exist: a file living only on another branch is the ordinary case
	// here, so the closest existing ancestor is resolved and the rest kept as given.
	parent := filepath.Dir(path)
	if parent == path {
		return path
	}
	return filepath.Join(resolve(parent), filepath.Base(path))
}

// within reports whether path sits under base.
// Only a leading ".." component means it does not, so a directory named "..cache" has to
// stay inside.
func within(base, path string) bool {
	relative, err := filepath.Rel(base, path)
	if err != nil {
		return false
	}
	return relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

// pathCanon turns the paths rg reports into their symlink-free form, memoized per
// directory.
// Resolving each of a hundred thousand files on its own would cost more than the search
// that found them.
type pathCanon struct {
	dirs map[string]string
}

func newPathCanon() *pathCanon {
	return &pathCanon{dirs: make(map[string]string)}
}

func (c *pathCanon) of(path string) string {
	dir := filepath.Dir(path)
	resolved, known := c.dirs[dir]
	if !known {
		resolved = resolve(dir)
		c.dirs[dir] = resolved
	}
	return filepath.Join(resolved, filepath.Base(path))
}
