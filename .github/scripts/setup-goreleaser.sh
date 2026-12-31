# Source from a Linux amd64 CI job.
set -euo pipefail
tool_dir=$(mktemp -d)
(
  cd "$tool_dir"
  curl -fsSL --retry 3 -o goreleaser.tar.gz \
    https://github.com/goreleaser/goreleaser/releases/download/v2.20.7/goreleaser_Linux_x86_64.tar.gz
  echo '64e922d54505a8ac65e01b8d494833092c28310c49f4601a41a9d5bc7cda8553  goreleaser.tar.gz' | sha256sum --check
  tar -xzf goreleaser.tar.gz goreleaser
)
export PATH="$tool_dir:$PATH"
