#!/usr/bin/env bash
# Verify the pinned runtime images against their public registries. Reads
# manifests and image configuration only. It never pulls layers or runs them.
set -euo pipefail
root=$(git rev-parse --show-toplevel)
mapfile -t images < <(grep -oE '"[a-z0-9./_-]+:[A-Za-z0-9._-]+@sha256:[0-9a-f]{64}"' "$root/internal/backend/backend.go" | tr -d '"')
[[ ${#images[@]} == 2 ]] || { echo "expected two pinned images, found ${#images[@]}" >&2; exit 1; }
for image in "${images[@]}"; do
  tag=${image%@*}
  digest=${image#*@}
  repo=${tag%:*}
  raw=$(mktemp)
  # Hash the bytes ourselves instead of trusting the reported digest.
  docker buildx imagetools inspect --raw "$repo@$digest" > "$raw"
  [[ "sha256:$(sha256sum < "$raw" | cut -d' ' -f1)" == "$digest" ]]
  child=$(jq -er '[.manifests[] | select(.platform.os == "linux" and .platform.architecture == "amd64")] | if length == 1 then .[0].digest else error("want one linux/amd64 image") end' "$raw")
  # The registry can move a tag. The digest is authoritative, so only report it.
  current=$(docker buildx imagetools inspect "$tag" --format '{{.Manifest.Digest}}')
  if [[ "$current" == "$digest" ]]; then
    echo "::notice::verified $image (linux/amd64 $child)"
  else
    echo "::warning::$tag now resolves to $current; pinned $digest still exists (linux/amd64 $child)"
  fi
  env=$(docker buildx imagetools inspect "$repo@$child" --format '{{json .Image}}' | jq -r '.config.Env[]? | select(test("^(CUDA_VERSION|NVIDIA_REQUIRE_CUDA)="))' | cut -c1-120 | paste -sd' ')
  # The host filter must require at least what the image itself requires.
  cuda=$(grep -oE 'cuda>=[0-9.]+' <<< "$env" | head -1 | cut -d'=' -f2)
  grep -qE "^[[:space:]]+return ${cuda//./\\.}$" "$root/internal/backend/backend.go"
  echo "::notice::$tag environment: ${env:-none declared}"
  rm -f "$raw"
done
