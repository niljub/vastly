#!/usr/bin/env bash
# Check a draft or published release before announcing it. Changes nothing.
# Needs a public tag, Go, gh (signed in as an owner to see a draft) and sha256sum.
set -euo pipefail
version="${1:?usage: $0 vX.Y.Z}"
[[ $version =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[a-zA-Z0-9.-]+)?$ ]]
repo=niljub/vastly
scratch=$(mktemp -d)
trap 'chmod -R u+w "$scratch"; rm -rf -- "$scratch"' EXIT
mkdir "$scratch/assets" "$scratch/bin" "$scratch/config"
export VASTLY_CONFIG_DIR="$scratch/config"

echo "== public install with an empty module cache"
(
  cd "$scratch"
  GOBIN="$scratch/bin" GOMODCACHE="$scratch/cache" GOPROXY=https://proxy.golang.org GONOPROXY=none GOFLAGS= \
    go install "github.com/$repo/cmd/vastly@$version"
)
[[ $("$scratch/bin/vastly" --version) == "vastly version $version" ]]
"$scratch/bin/vastly" models >/dev/null

echo "== provenance of every asset"
gh release download "$version" --repo "$repo" --dir "$scratch/assets"
cd "$scratch/assets"
# Six archives and their manifest, nothing else.
files=(*)
[[ ${#files[@]} -eq 7 && $(wc -l < checksums.txt) -eq 6 ]]
for file in "${files[@]}"; do
  gh attestation verify "$file" --repo "$repo" \
    --signer-workflow "$repo/.github/workflows/release.yml" --source-ref "refs/tags/$version"
done
# Trust the manifest only after its attestation.
sha256sum --check --strict checksums.txt

echo "== archive for this machine"
os=$(go env GOOS) arch=$(go env GOARCH)
if [[ $os != windows ]]; then
  tar -xzf "vastly_${version#v}_${os}_${arch}.tar.gz" -C "$scratch" vastly
  [[ $("$scratch/vastly" --version) == "vastly version $version" ]]
fi
echo "OK: $version installs publicly and every asset matches its provenance"
