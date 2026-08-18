# rgb

Run ripgrep across every git branch, not just the one checked out.

```
rgb 'TODO'
```

```
git:dead-end:only-here.txt:1:TODO only on dead-end
git:feature/auth:src/auth.py:2:    # TODO verify token
git:main:src/app.py:2:    # TODO drop this
git:release/1.2:src/app.py:2:    # TODO drop this
```

## Why not just git grep

`git grep` already searches multiple refs and is the right tool when its regex engine is enough.

```
git grep -n 'pattern' $(git for-each-ref --format='%(refname)' refs/heads)
```

rgb exists for when you want ripgrep itself: `-t py`, `-g '!vendor/**'`, `--pcre2` lookarounds, `-A3`, rg's type definitions and its regex dialect.
Every flag rgb does not recognize is handed to the real rg binary, so anything rg can do works here.

## Install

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

## Development

```
nix develop
```

```
just setup-dev
```

`setup-dev` reports which tools are present and installs the lefthook pre-commit hook, which runs `just lint`.

| Recipe | Effect |
| --- | --- |
| `just build` | build the binary into `./rgb` |
| `just install` | build into `~/.local/bin/rgb` |
| `just test` | run the test suite |
| `just test-race` | run the test suite under the race detector |
| `just lint` | check `gofmt` and run `go vet` |
| `just format` | format the code |
| `just check` | lint and test, what CI checks |
| `just check-nix` | `nix flake check`, exactly what CI builds |

## CI

Buildbot evaluates the flake and builds every check, so there is no workflow file.

| Check | Covers |
| --- | --- |
| `checks.build` | `go build` plus `go test ./...` in the sandbox |
| `checks.race` | the test suite under the race detector |
| `checks.lint` | `gofmt -l` and `go vet ./...` |

The test suite runs hermetically inside the Nix sandbox, since `git` and `ripgrep` are declared as check inputs and the fixtures build their own throwaway repositories.

Reproduce the whole thing locally with:

```
nix flake check -L
```

## Usage

Default is local branches.

```
rgb 'TODO'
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
| `--jobs <n>` | directories to search concurrently, default CPU count |
| `--rg <path>` | rg binary to use |
| `--keep-temp` | keep the temporary directories and print their location |
| `--verbose` | report branch, file and blob counts on stderr |

Everything else is forwarded to rg verbatim.
Arguments after `--` are never interpreted by rgb, so a pattern that looks like an rgb flag still works.

Exit codes match rg: 0 a match was found, 1 no match, 2 an error occurred.

## How it works

rg can only search bytes that exist as a file, and a file version on another branch is not on disk.
`git ls-tree` names those files but cannot produce their content, so rgb writes the content out and lets the real rg walk it.

Done naively that is very wasteful.
Branches overlap almost completely, so 30 branches of a 2000-file repo means 60,000 files written to search 2,029 distinct ones.

So rgb deduplicates on the pair git actually stores, `(path, blob)`.
Two branches holding the same path at the same blob give rg byte-identical results, so the file is searched once and the hits are relabelled for each branch afterwards.
A path needs a second directory only when branches disagree on its content, which makes the directory count the largest number of versions any single path has, not the number of branches.

Paths inside those directories are the real repo-relative paths, which is what keeps `-g`, `-t` and path arguments anchoring exactly as they would in a working copy.
Blobs are written once and hardlinked into place.

On a 30-branch, 2000-file repo this is about 18 times faster than materializing per branch, and roughly the speed of `git grep` over the same refs.

## Behavior worth knowing

Only tracked, non-symlink files are searched.
Submodules are not descended into.

As in a real checkout, rg skips hidden files unless you pass `--hidden`.

`.gitignore` never excludes anything, because every file rgb materializes is tracked by git.
A tracked file that `.gitignore` also names is still searched, matching `git grep`.

Bare repositories work, since nothing is read from a working tree.

Paths and scope follow the directory you run rgb in, exactly as with rg and `git grep`.
Run it in a subdirectory and only that subtree is searched, with paths reported relative to it.

A path argument must live inside that directory.
An absolute path pointing elsewhere is refused, because rgb searches branch content rather than the filesystem, and quietly searching your working copy instead would report matches that belong to no branch.

```
rgb 'TODO' src/
```

```
cd ~/repo && rgb 'TODO' ~/repo/src
```

A filter matching nothing on some branches is normal and not an error.
It only fails if it matches nothing on every branch, which is what a mistyped glob looks like.

Output is sorted by branch, then path, then line, so runs are byte-for-byte reproducible and diffable.

`--files`, `-l` and `-c` report per branch as expected.
Whole-run aggregates such as `--stats` count the deduplicated set rather than per-branch totals.

## Tests

```
go test ./...
```

The suite builds the binary, creates throwaway repos covering shared trees, deleted files, tags, remote refs, hidden files, tracked-but-ignored files and bare clones, and checks output and exit codes end to end.
