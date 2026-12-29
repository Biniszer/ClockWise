#!/usr/bin/env bash
set -euo pipefail
usage="usage: scan.sh <sbom.json>... | scan.sh --external [chart]"
: "${1:?$usage}"
root=$(cd "$(dirname "$0")/.." && pwd)
config=${GRYPE_CONFIG_FILE:-$root/deploy/grype.yaml}
if ! awk '
  /^  - / { if (open && !reason) bad = 1; open = 1; reason = 0 }
  /^(  - |    )reason: *[^ ]/ { reason = 1 }
  END { exit (open && !reason) || bad }' "$config"; then
  echo "every exception in $config needs a reason" >&2
  exit 1
fi
sources=()
if [[ $1 == --external ]]; then
  chart=${2:-$root/deploy/helm/clockwise}
  if [[ -d $chart ]]; then "$root/tools/run" helm dependency build "$chart" >&2; fi
  operator=$(sed -n 's/.*postgres-operator --version \([0-9.]*\).*/\1/p' "$root/deploy/k8s-install.sh")
  rendered=$(
    "$root/tools/run" helm template clockwise "$chart" -f "$root/deploy/helm/clockwise/values-vm.yaml" -f "$root/deploy/helm/clockwise/ci-secrets.yaml"
    "$root/tools/run" helm template postgres-operator postgres-operator \
      --repo https://opensource.zalando.com/postgres-operator/charts/postgres-operator --version "${operator:?}"
  )
  mapfile -t images < <(awk '$1 == "image:" || $1 == "docker_image:" { gsub(/"/, "", $2); print $2 }' <<<"$rendered" | grep -v /clockwise- | sort -u)
  for image in "${images[@]}"; do sources+=("registry:$image"); done
else
  for sbom in "$@"; do sources+=("sbom:$sbom"); done
fi
failed=()
for source in "${sources[@]}"; do
  echo "== $source"
  "$root/tools/run" grype "$source" -q -c "$config" --platform linux/amd64 --only-fixed --fail-on high || failed+=("$source")
done
if ((${#failed[@]} > 0)); then
  printf 'blocked by a high or critical vulnerability with a fix, or not scanned: %s\n' "${failed[@]}" >&2
  exit 1
fi
