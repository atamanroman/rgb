_default:
    @just --list

# Build rgb and the site, or only the named targets
build *targets:
    #!/usr/bin/env sh
    set -eu
    targets={{ quote(targets) }}
    [ -n "$targets" ] || targets="rgb site"
    for target in $targets; do
        case "$target" in
            rgb) go build -o rgb . ;;
            site) (cd site && zola build) ;;
            *) echo "unknown build target: $target (expected rgb or site)" >&2; exit 2 ;;
        esac
    done

# Install rgb into ~/.local/bin
install:
    go build -o ~/.local/bin/rgb .

# Run the test suite
test:
    go test ./...

# Run the test suite with the race detector
test-race:
    go test -race -count=1 ./...

# Check formatting and run go vet
lint:
    #!/usr/bin/env sh
    set -e
    unformatted=$(gofmt -l .)
    if [ -n "$unformatted" ]; then
        echo "gofmt would change:" >&2
        echo "$unformatted" >&2
        exit 1
    fi
    go vet ./...

# Format the Go code
format:
    gofmt -w .

# Everything CI checks
check: lint test

# Run the project site locally
site-dev:
    cd site && zola serve --drafts

# Build the project site; optionally override its base URL
site-build base_url="":
    cd site && zola build {{ if base_url == "" { "" } else { "--base-url=" + base_url } }}

# Validate the project site and its links
site-check:
    cd site && zola check

# Build and publish the project site to Cloudflare
site-deploy: (site-build "https://rgb.atamanroman.dev")
    cd site && npx wrangler deploy

# Build every flake output the same way CI does
check-nix:
    nix flake check

# Check if all dev tools are available and install the Git pre-commit hook
setup-dev:
    @echo "Check available dev tools"
    @type go > /dev/null 2>&1 && printf 'go\t\t\t\t[✓]\n' || printf 'go\t\t\t\t[-]\n'
    @type rg > /dev/null 2>&1 && printf 'ripgrep\t\t\t\t[✓]\n' || printf 'ripgrep\t\t\t\t[-]\n'
    @type git > /dev/null 2>&1 && printf 'git\t\t\t\t[✓]\n' || printf 'git\t\t\t\t[-]\n'
    @type lefthook > /dev/null 2>&1 && printf 'lefthook*\t\t\t[✓]\n' || printf 'lefthook*\t\t\t[-]\n'
    @type nix > /dev/null 2>&1 && printf 'nix**\t\t\t\t[✓]\n' || printf 'nix**\t\t\t\t[-]\n'
    @echo "---"
    @echo "* = dev only, ** = optional"
    @echo
    @echo "Install pre-commit hook"
    @type lefthook > /dev/null 2>&1 && lefthook install || echo "lefthook is not installed!"
