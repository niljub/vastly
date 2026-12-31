#!/usr/bin/env bash
# Build the same commit from two independent source directories. Never publish.
set -euo pipefail
export LC_ALL=C
root=$(git rev-parse --show-toplevel)
cd "$root"
commit=$(git rev-parse HEAD)
version=v1.0.0
flags=(--snapshot)
case "$#" in
  0) ;;
  1)
    version="$1"
    [[ $version =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[a-zA-Z0-9.-]+)?$ ]]
    [[ $(git rev-parse --verify "refs/tags/$version^{commit}") == "$commit" ]]
    flags=(--skip=publish,announce)
    # A final version shares its commit with its release candidate. Without
    # this, GoReleaser would package the candidate's version.
    export GORELEASER_CURRENT_TAG="$version"
    ;;
  *) echo "usage: $0 [vX.Y.Z]" >&2; exit 2 ;;
esac
if [[ -n $(git status --porcelain --untracked-files=normal) ]]; then
  echo 'Use a clean checkout. Only committed files are packaged.' >&2
  exit 1
fi

scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
go mod download
go mod verify
goreleaser check
for name in first second; do
  (
  if [[ $name == first ]]; then umask 022; else umask 077; fi
  git clone --quiet --no-hardlinks --no-checkout . "$scratch/$name"
  (
    cd "$scratch/$name"
    git checkout --quiet --detach "$commit"
    git remote set-url origin https://github.com/niljub/vastly.git
    goreleaser release --parallelism 1 "${flags[@]}"
    cd dist
    sha256sum --check checksums.txt
    [[ $(wc -l < checksums.txt) == 6 ]]
    for archive in *.tar.gz; do
      tar -tzf "$archive" | grep -Fx THIRD_PARTY_NOTICES
    done
    for archive in *.zip; do
      unzip -Z1 "$archive" | grep -Fx THIRD_PARTY_NOTICES
    done
    sort -o checksums.txt checksums.txt
  )
  )
done
a="$scratch/first/dist"
b="$scratch/second/dist"
cmp "$a/checksums.txt" "$b/checksums.txt"
for archive in "$a"/*.tar.gz "$a"/*.zip; do
  cmp "$archive" "$b/$(basename "$archive")"
done

# Use a private file proxy and an empty module cache to exercise the documented
# install command before the module exists publicly. Dependencies come only
# from the download cache verified above. Never reuse this synthetic module.
module=github.com/niljub/vastly
proxy="$scratch/proxy/$module/@v"
mkdir -p "$proxy" "$scratch/bin"
git archive --format=zip --prefix="$module@$version/" -o "$proxy/$version.zip" "$commit"
git show "$commit:go.mod" > "$proxy/$version.mod"
printf '{"Version":"%s","Time":"%s"}\n' "$version" "$(git show -s --format=%cI "$commit")" > "$proxy/$version.info"
printf '%s\n' "$version" > "$proxy/list"
cache=$(go env GOMODCACHE)
(
  cd "$scratch"
  export GOBIN="$scratch/bin" GOMODCACHE="$scratch/cache"
  export GOPROXY="file://$scratch/proxy,file://$cache/cache/download" GONOPROXY=none
  # The private module is synthetic. No network lookups in this fixture.
  export GOSUMDB=off GOTOOLCHAIN=local
  go install "$module/cmd/vastly@$version"
  [[ $("$GOBIN/vastly" --version) == "vastly version $version" ]]
  "$GOBIN/vastly" --help >/dev/null
  go clean -modcache
)
linux=("$a"/*_linux_amd64.tar.gz)
archive_name=$(basename "${linux[0]}" _linux_amd64.tar.gz)
archive_version="v${archive_name#vastly_}"
tar -xzf "${linux[0]}" -C "$scratch" vastly
[[ $("$scratch/vastly" --version) == "vastly version $archive_version" ]]
# Replay the lifecycle fixtures through the binary that would be released.
VASTLY_TEST_PACKAGED_CLI="$scratch/vastly" go test -count=1 ./cmd/vastly
if (( $# )); then
  [[ "$archive_version" == "$version" ]]
  # Export only files checked above for the attestation and draft release.
  mkdir "$root/dist"
  cp "$a"/*.tar.gz "$a"/*.zip "$a/checksums.txt" "$root/dist/"
fi
