#!/usr/bin/env bash
set -euo pipefail
title=${1:?usage: issue.sh <title> <body-file>}
body=${2:?usage: issue.sh <title> <body-file>}
number=$(gh issue list --state open --author "app/github-actions" --limit 100 --json number,title | jq -r --arg title "$title" 'map(select(.title == $title))[0].number // empty')
if [[ ! -s $body ]]; then
  if [[ -n $number ]]; then gh issue close "$number" --comment "Nothing left to do in the last nightly run."; fi
elif [[ -z $number ]]; then
  gh issue create --title "$title" --body-file "$body" --assignee "${GITHUB_REPOSITORY_OWNER:?}"
elif [[ $(gh issue view "$number" --json body --jq .body | tr -d '\r') != "$(cat "$body")" ]]; then
  gh issue edit "$number" --body-file "$body"
  gh issue comment "$number" --body-file "$body"
fi
