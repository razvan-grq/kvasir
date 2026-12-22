#!/bin/sh
# Install as RUN/bin/integration-focused next to the scoped-lint wrappers.
# Kvasir runs it in the integration worktree with exact top-level Go test names:
# integration-focused TestOwnerCrashAfterRedIntegration TestHungWakeRetriesAreBounded
# It lints everything, compiles all cmd and internal tests and runs only those named.
# Run the complete CI suite on the exact combined commit before promotion.
set -eu
fail() {
    echo "integration-focused: $*" >&2
    exit 1
}

bin=$(cd "$(dirname "$0")" && pwd -P)
repo=$(cd "${KVASIR_REPO:?}" && pwd -P)
test "$(pwd -P)" = "$repo/.kvasir/integration-worktree" || fail "run from the integration worktree"
for tool in go golangci-lint; do
    test -x "$bin/$tool" || fail "missing pinned $tool next to this script"
done

test "$#" -gt 0 || fail "name at least one test"
pattern=
for name in "$@"; do
    case "$name" in
        *[!A-Za-z0-9_]*) fail "not an exact test name: $name" ;;
        Test*) pattern="$pattern${pattern:+|}$name" ;;
        *) fail "not an exact test name: $name" ;;
    esac
done

"$bin/golangci-lint" run ./cmd/... ./internal/...

# Without a template, macOS mktemp ignores a sandbox's TMPDIR.
log=$(mktemp "${TMPDIR:-/tmp}/integration-focused.XXXXXXXX")
trap 'rm -f -- "$log"' EXIT
status=0
"$bin/go" test -count=1 -tags nosync -v -run "^($pattern)\$" ./cmd/... ./internal/... >"$log" 2>&1 || status=$?
if test "$status" -ne 0; then
    echo "integration-focused: go test failed" >&2
    # Kvasir echoes only the first lines of output, so leave out the passing noise.
    grep -Ev '^(=== |ok  |[?]  |PASS$|testing: warning: no tests| *--- PASS: )' "$log" >&2 || :
    exit "$status"
fi
# go test also succeeds when a name matches nothing or the test skips itself.
for name in "$@"; do
    grep -q "^--- PASS: $name " "$log" || fail "selected test did not run and pass: $name"
    if grep -q "^--- SKIP: $name " "$log"; then
        fail "selected test was skipped: $name"
    fi
done
echo "integration-focused: lint, test compilation and $# selected tests passed"
