#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"
release=${1:?usage: release-verify.sh sha-<commit>|X.Y.Z|latest|latest-X.Y}
image=${REGISTRY:-ghcr.io/biniszer}/clockwise-release
workflows=https://github.com/Biniszer/ClockWise/.github/workflows
identity=(--certificate-identity-regexp '^https://github\.com/Biniszer/ClockWise/\.github/workflows/images\.yml@refs/heads/(main|release/[0-9]+\.[0-9]+)$')
if [[ $release =~ ^[0-9]+\.[0-9]+\.[0-9]+(-rc\.[0-9]+)?$ ]]; then
  identity=(--certificate-identity "$workflows/release.yml@refs/tags/v$release")
elif ! [[ $release =~ ^(sha-[0-9a-f]{7,40}|latest(-[0-9]+\.[0-9]+)?)$ ]]; then
  echo "a release is sha-<commit> or X.Y.Z, got $release" >&2
  exit 1
fi
digest=$(../tools/run oras resolve "$image:$release")
if ! ../tools/run cosign verify "$image@$digest" "${identity[@]}" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com >/dev/null; then
  echo "$image:$release has no valid signature of the ClockWise release workflow, refusing it" >&2
  exit 1
fi
if [[ $release == sha-* ]]; then
  revision=$(../tools/run oras manifest fetch "$image@$digest" --format go-template='{{index .content.annotations "org.opencontainers.image.revision"}}')
  if [[ $revision != "${release#sha-}"* ]]; then
    echo "$image:$release holds the release of commit $revision, refusing it" >&2
    exit 1
  fi
fi
echo "$image@$digest"
