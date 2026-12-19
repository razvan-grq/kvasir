#!/bin/sh
# Install Kvasir git hooks after git init.
set -eu
ROOT="$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)"
ln -sf ../../scripts/commit-msg "$ROOT/.git/hooks/commit-msg"
echo "Installed .git/hooks/commit-msg -> ../../scripts/commit-msg"
