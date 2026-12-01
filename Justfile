prefix := env("prefix", "/usr/local")
bindir := env("bindir", "")

default:
    @just --list

build:
    go build -ldflags "-X main.version=$(git describe --tags --always --dirty 2>/dev/null || echo dev)" -o claude-mv .

test:
    go test ./...

lint:
    go vet ./...
    @test -z "$(gofmt -l .)" || { gofmt -l .; echo "gofmt needed"; exit 1; }

# mode: "system" (prefix/bin) or "user" ($HOME/.local/bin); bindir overrides both
install mode="system": build
    #!/usr/bin/env bash
    set -euo pipefail
    case "{{mode}}" in system|user) ;; *) echo "invalid mode '{{mode}}' (want system or user)" >&2; exit 1 ;; esac
    dest="{{bindir}}"
    if [ -z "$dest" ]; then
      if [ "{{mode}}" = "user" ]; then dest="$HOME/.local/bin"; else dest="{{prefix}}/bin"; fi
    fi
    mkdir -p "$dest"
    install -m 0755 claude-mv "$dest/claude-mv"
    echo "installed $dest/claude-mv"

uninstall mode="system":
    #!/usr/bin/env bash
    set -euo pipefail
    case "{{mode}}" in system|user) ;; *) echo "invalid mode '{{mode}}' (want system or user)" >&2; exit 1 ;; esac
    dest="{{bindir}}"
    if [ -z "$dest" ]; then
      if [ "{{mode}}" = "user" ]; then dest="$HOME/.local/bin"; else dest="{{prefix}}/bin"; fi
    fi
    rm -f "$dest/claude-mv"
    echo "removed $dest/claude-mv"

release:
    #!/usr/bin/env bash
    set -euo pipefail
    v=$(git describe --tags --always --dirty 2>/dev/null || echo dev)
    mkdir -p dist
    for os in darwin linux; do for arch in amd64 arm64; do
      CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath -ldflags "-X main.version=$v" -o dist/claude-mv-$os-$arch .
    done; done

# real-binary end-to-end check against a fake HOME in a temp dir
smoke: build
    scripts/smoke.sh ./claude-mv
