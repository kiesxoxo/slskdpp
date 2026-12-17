#!/usr/bin/env bash
# Compare the PR merge result with its base, or the entire push with its old tip.
# Missing history, new branches, and releases always get full coverage.
set -euo pipefail
files=$(mktemp)
trap 'rm -f "$files"' EXIT
go=false
app=false
source=false
if [[ $BASE =~ ^[0-9a-f]{40}$ ]] &&
   { git cat-file -e "$BASE^{commit}" || git fetch --depth=1 origin "$BASE"; } &&
   git diff --no-renames --name-only -z "$BASE" HEAD > "$files"; then
  while IFS= read -r -d '' path; do
    case "$path" in
      README.md|CHANGELOG.md|docs/*|.github/dependabot.yml) ;;
      Dockerfile|.dockerignore|.github/smoke-test.sh) source=true ;;
      web/*.go|web/dist/*) go=true; app=true; source=true ;;
      web/package*.json) app=true; source=true ;;
      web/*) app=true ;;
      cmd/*|internal/*) go=true; app=true ;;
      *) go=true; app=true; source=true ;;
    esac
  done < "$files"
else
  go=true; app=true; source=true
fi
if [[ $GITHUB_EVENT_NAME != pull_request && $app == true ]]; then
  source=true
fi
printf 'go=%s\napp=%s\nsource=%s\n' "$go" "$app" "$source" >> "$GITHUB_OUTPUT"
