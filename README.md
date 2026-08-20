# rgb

ripgrep everything, plus every git branch.

```
rgb 'TODO'
```

```
git:feature/auth:src/auth.py:2:    # TODO verify token
git:main:src/app.py:2:    # TODO drop this
git:release/1.2:src/app.py:2:    # TODO drop this
scratch.txt:1:TODO not committed yet
```

rgb searches what rg searches, and wherever a git repository turns up it also searches every branch of it.
Point it at any directory: one repository, a workspace holding two hundred of them, or a tree holding none.

## Reading the output

A line labelled `git:<branch>:` is committed on that branch.
An unlabelled line exists only in your working copy, which is what makes untracked files and uncommitted edits stand out.

A modified file has two versions and shows both.

```
config.yml:12:SKIP_DEPLOY = true
git:main:config.yml:12:SKIP_DEPLOY = false
```

The first line is your uncommitted edit, the second is what is committed.
Those are genuinely different bytes at the same path, not a duplicate.

Output is grouped by path, then line, then branch, so every version of a file sits together and runs are byte-for-byte reproducible.

## Why not just git grep

`git grep` already searches multiple refs and is the right tool when its regex engine is enough.

```
git grep -n 'pattern' $(git for-each-ref --format='%(refname)' refs/heads)
```

rgb exists for when you want ripgrep itself: `-t py`, `-g '!vendor/**'`, `--pcre2` lookarounds, `-A3`, rg's type definitions and its regex dialect.
Every flag rgb does not recognize is handed to the real rg binary, so anything rg can do works here.
It also does not care whether you are standing inside a repository, or whether the thing you point it at is one.

## Install

Homebrew, built from source against main.

```
brew install --HEAD atamanroman/taps/rgb
```

The formula is head-only, so a later update has to be told to look at upstream.

```
brew upgrade --fetch-HEAD rgb
```

```
go build -o ~/.local/bin/rgb .
```

```
just install
```

Needs `git` and `rg` on PATH.

With Nix, both are wrapped into the binary, so nothing else is required.

```
nix run '.#'
```

```
nix profile install '.#'
```

## Usage

Default is local branches of every repository found.

```
rgb 'TODO'
```

```
rgb -i SKIP_DEPLOY ~/work
```

Include remotes and tags.

```
rgb --all 'TODO'
```

Restrict to a ref pattern.

```
rgb --refs 'refs/heads/feature/*' -i 'api_key'
```

Pass anything through to rg.

```
rgb --all -t go -A2 --pcre2 'func \w+\(ctx'
```

rgb's own flags:

| Flag | Effect |
| --- | --- |
| `--remotes` | also search `refs/remotes` |
| `--tags` | also search `refs/tags` |
| `--all` | search heads, remotes and tags |
| `--refs <pattern>` | search this ref pattern instead of the default, repeatable |
| `--jobs <n>` | repositories and directories to handle concurrently |
| `--rg <path>` | rg binary to use |
| `--keep-temp` | keep the temporary directories and print their location |
| `--verbose` | report per-phase timings and counts on stderr |

Everything else is forwarded to rg verbatim.
Arguments after `--` are never interpreted by rgb, so a pattern that looks like an rgb flag still works.

`--color` and `-p` are the exception: rgb reads them itself rather than forwarding them.
rgb assembles the output line by line, so rg cannot paint it and rgb has to.
The rule is rg's own, and so is the palette: colors when stdout is a terminal, off under `NO_COLOR` or `TERM=dumb`, forced either way by `--color=always` and `--color=never`.
Branch labels are cyan, the one component rg has no color for.
`--colors` is forwarded but has nothing left to customize.

Exit codes match rg: 0 a match was found, 1 no match, 2 an error occurred.

## How it works

rg can only search bytes that exist as a file, and a file version on another branch is not on disk.
`git ls-tree` names those files but cannot produce their content, so the content has to be written somewhere before rg can walk it.

Done naively that is hopeless at scale.
A workspace of 212 repositories here holds 136,512 files at HEAD, so materializing every branch of every repository would mean writing well over a hundred thousand files to find a handful of matches.

The way out is that most of those bytes are already on disk.
A tracked file that is unmodified *is* its committed blob, so rg finds it in the ordinary worktree pass and the only thing missing is the label.
rgb therefore searches the filesystem once, asks each repository which files are unmodified, and materializes only the versions no working copy holds: other branches, deleted files, and paths with uncommitted changes.

On that 212-repository tree it comes to 3,000 files instead of 136,512, a 45-fold reduction, which is what keeps the whole scan within a few times the cost of plain rg.

Whatever does need materializing is deduplicated on the pair git actually stores, `(path, blob)`, and laid out mirroring the real directory structure, so `-g`, `-t` and path arguments anchor exactly as they would in a working copy.
Blobs are written once and hardlinked into place.

Ask rgb where the time went with `--verbose`.

## Behavior worth knowing

Branch content covers tracked, non-symlink files only.
A submodule is a commit to its parent, so no branch of the parent ever contributes its content.

Branch content is searched whatever `.gitignore` says, because a tracked file is committed by definition.
Your working copy is searched exactly as rg would search it, so hidden files still need `--hidden`.

Bare repositories work, and are searched entirely from git since they have no working copy.

Every repository under the search path is discovered, including one checked out inside another and one reached through a linked worktree or a submodule.
Each is searched in its own right, so a nested repository is labelled with its own branches rather than the enclosing one's.

A repository git refuses to read is reported on stderr and skipped, since one broken `.git` in a workspace of hundreds must not cost the whole search.

A filter that matches nothing is not an error, just no match.

`--files`, `-l` and `-c` report per branch as expected.
Whole-run aggregates such as `--stats` count the deduplicated set rather than per-branch totals.

## Tests

```
just test
```

```
nix flake check -L
```

The suite builds the binary and creates throwaway repositories covering shared trees, deleted files, tags, remote refs, hidden files, tracked-but-ignored files, bare clones, untracked and modified files, directories that are not repositories, and workspaces holding several repositories at once.
