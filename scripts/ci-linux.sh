#!/bin/sh
# From the repository root with Git, Go 1.27.5, a C compiler and Node 26.14.0:
# sh scripts/ci-linux.sh
# Network access is needed for dependencies and the Go vulnerability database.
set -eux
export GOTOOLCHAIN=go1.27.5 GOWORK=off
out=$(mktemp -d)
trap 'rm -rf -- "$out"' EXIT

# Record the runner's Git for checkout --end-of-options failures.
git --version

# Tests grew to 38,000 lines once. Merge or delete cases before raising this cap.
test "$(git ls-files -z '*_test.go' | xargs -0 cat | wc -l)" -le 26500

go build ./cmd/... ./internal/...
# No package may take longer than 5 minutes with disk syncs off.
go test -count=1 -timeout 5m -tags nosync ./cmd/... ./internal/...
# The race run keeps real disk syncs.
CGO_ENABLED=1 go test -count=1 -race ./cmd/... ./internal/...
# Go package wildcards skip the standalone scripted provider in testdata.
go vet ./cmd/... ./internal/... ./cmd/kvasir/testdata/t1stub
go tool -modfile=tools/go.mod golangci-lint run ./cmd/... ./internal/... ./cmd/kvasir/testdata/t1stub
go tool -modfile=tools/go.mod govulncheck ./cmd/... ./internal/...
CGO_ENABLED=0 go build -o "$out/kvasir" ./cmd/kvasir

TMPDIR="$out" "$out/kvasir" demo
sh scripts/test-agent-links.sh

# Use the committed lockfile for CI and local reproduction outside the checkout.
cp spec/measurements/package.json spec/measurements/package-lock.json "$out/"
(cd "$out" && npm ci --ignore-scripts --no-audit --no-fund)
export NODE_PATH="$out/node_modules"
node spec/measurements/validate.cjs spec/measurements/examples/s4-001.jsonl
node --test spec/measurements/validate.test.cjs
