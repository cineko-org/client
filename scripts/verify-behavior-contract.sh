#!/usr/bin/env bash
set -euo pipefail

# refuse fails when its command finds something; a bare `! command` would not
# stop the script under errexit.
refuse() {
  if "$@"; then
    printf 'Behavior boundary violated: %s\n' "$*" >&2
    exit 1
  fi
}

test -f internal/adapters/storage/local/store.go
test -f desktop_monitor.go
test -f desktop_probe.go
grep -Fq 'probe.LocalScanner' desktop_probe.go
grep -Fq 'localstore.Open' main.go
test ! -e internal/adapters/storage/centralhttp/store.go
test ! -e desktop_execution.go
refuse grep -R -En --include='*.go' 'gen/go/cineko/service|centralhttp' . --exclude-dir=vendor
refuse grep -Fq 'github.com/wailsapp/wails' go.mod
refuse grep -Fq 'replace github.com/cineko-org/contracts/v3' go.mod
refuse grep -Fq 'replace github.com/cineko-org/probe/v2' go.mod
grep -Fq 'github.com/cineko-org/contracts/v3 v3.8.0' go.mod
grep -Fq 'github.com/cineko-org/probe/v2 v2.9.0' go.mod

printf 'Client-only behavior boundary checks passed\n'
