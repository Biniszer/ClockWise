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
own=()
external=()
if [[ $1 == --external ]]; then
  chart=${2:-$root/deploy/helm/clockwise}
  if [[ -d $chart ]]; then "$root/tools/run" helm dependency update "$chart" >&2; fi
  rendered=$("$root/tools/run" helm template clockwise "$chart" -f "$root/deploy/helm/clockwise/values-vm.yaml" -f "$root/deploy/helm/clockwise/ci-secrets.yaml")
  mapfile -t images < <(awk '$1 == "image:" { gsub(/"/, "", $2); print $2 }' <<<"$rendered" | grep -v /clockwise- | sort -u)
  for image in "${images[@]}"; do external+=("registry:$image"); done
else
  for sbom in "$@"; do
    case $(basename "$sbom") in
      postgres.json | postgres-operator.json) external+=("sbom:$sbom") ;;
      *) own+=("sbom:$sbom") ;;
    esac
  done
fi
failed=()
grype() { "$root/tools/run" grype "$@" -q -c "$config" --platform linux/amd64; }
for source in "${own[@]}"; do
  echo "== $source"
  grype "$source" --only-fixed --fail-on high || failed+=("$source")
done
for source in "${external[@]}"; do
  echo "== $source"
  grype "$source" -o json | node "$root/deploy/kev.mjs" || failed+=("$source")
done
if ((${#failed[@]} > 0)); then
  printf 'blocked (own image: high or critical with a fix, third-party image: known exploited) or not scanned: %s\n' "${failed[@]}" >&2
  exit 1
fi
