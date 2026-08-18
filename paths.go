package main

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// Used only when rg cannot report its own flags. Numeric-valued flags are irrelevant
// here, since a number is never mistaken for an absolute path.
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

// valueFlags asks rg which flags consume a following argument. Deriving this from the
// installed rg beats hardcoding a table that silently drifts as rg gains flags.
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

// rebase rewrites path arguments so they address the materialized tree rather than the
// real filesystem. Without it rg resolves an absolute path against the working copy,
// searches bytes that belong to no branch, and reports paths that cannot be attributed.
//
// Path arguments are told apart from the pattern the way rg does it: the first
// positional is the pattern unless -e or -f supplied one, and everything after it is a
// path. Existence on disk is deliberately not consulted, because a file that only
// exists on another branch is exactly what rgb is for.
func rebase(args []string, searchRoot string, takesValue map[string]struct{}) ([]string, error) {
	rebased := make([]string, len(args))
	copy(rebased, args)

	patternCameFromFlag := false
	for _, arg := range args {
		name, _, _ := strings.Cut(arg, "=")
		if name == "-e" || name == "--regexp" || name == "-f" || name == "--file" {
			patternCameFromFlag = true
			break
		}
	}

	positionals := 0
	expectValue := false
	flagsEnded := false
	for index, arg := range args {
		if expectValue {
			expectValue = false
			continue
		}
		if !flagsEnded {
			if arg == "--" {
				flagsEnded = true
				continue
			}
			if strings.HasPrefix(arg, "-") && arg != "-" {
				name, _, inline := strings.Cut(arg, "=")
				if _, needsValue := takesValue[name]; needsValue && !inline {
					expectValue = true
				}
				continue
			}
		}

		positionals++
		isPattern := !patternCameFromFlag && positionals == 1
		if isPattern || !filepath.IsAbs(arg) {
			continue
		}

		relative, err := filepath.Rel(searchRoot, arg)
		if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			return nil, fmt.Errorf("%s is outside %s; rgb searches the branch content of the repository it runs in, so cd there first", arg, searchRoot)
		}
		rebased[index] = relative
	}
	return rebased, nil
}
