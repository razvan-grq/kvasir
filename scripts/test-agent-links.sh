#!/bin/sh
# Check local skill links against committed files, even if a skill is staged.
set -eu
cd "$(git rev-parse --show-toplevel)"
sed -n 's|.*](\(\.agents/skills/[^)]*\)).*|\1|p' AGENTS.md |
while IFS= read -r skill; do
    git cat-file -e "HEAD:$skill" || {
        echo "AGENTS.md links to an uncommitted skill: $skill" >&2
        exit 1
    }
done
grep -q '^> Before editing, trace the behavior' AGENTS.md
