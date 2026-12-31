# Contributing

Vastly is a single Go CLI. Build with Go 1.26.12, the version used by CI.

## Adding a connector

Use the current session's verified endpoint. Reject stale records and conflicting
settings. Pass only the variables the child needs and keep provider credentials
out of the child environment. Leave client configuration files untouched.
Document the command in the README and add a fixture with a local stub client.

The foreground `vastly up` process owns the SSH tunnel. A connector runs in
another terminal while that process is alive.

The operating system lock on `session.lock` decides whether a session is active.
Its content names the last holder for error messages. Never infer liveness from
a stored PID and never signal one. `down` stops a live session through its stop
file. The lease journal `state.json` is separate and outlives the process.

## Local verification

Use a disposable config directory and synthetic provider responses. Keep real
provider keys, SSH agents and project dotenv files out of the test environment.

```bash
go mod download
go mod verify
go vet ./...
go test -count=1 ./...
go test -race -count=1 ./...
go build -o vastly ./cmd/vastly
./vastly --version
./vastly --help
```

CI runs golangci-lint v2.16.0, checks source and six unstripped binaries with
govulncheck v1.11.0, and exercises the CLI on Linux, Windows and macOS. The
native subset includes a loopback SSH peer that never sends a handshake. The
test interrupts the real CLI on Unix and runs `down` on Windows, then verifies
cleanup through a mock provider. Cross-builds alone do not verify native
process, filesystem or signal behavior.

## Endpoint file changes

Use `envfile.CheckAvailable` before rental and `WriteOwned` after readiness.
Store the absolute path with the lease. After confirmed teardown, pass the
original complete endpoint to `RemoveOwned`. A changed or duplicated assignment
belongs to the user until resolved. Preserve unrelated bytes, including line
endings and an unterminated final line.

An interrupted writer can leave a sibling `.vastly.lock` directory. Confirm
that no writer is still running and inspect the endpoint file before removing
an empty stale lock. Treat any leftover `.vastly-env-*` temporary files as
private. Never paste their contents into logs or issues.

## Preparing a release

Run this from a clean Linux amd64 checkout with Git, Go, GoReleaser 2.20.7,
Bash, GNU coreutils, tar and unzip available.

```bash
bash .github/scripts/check-packages.sh
```

The check builds two snapshots from independent clones of the same commit.
It compares all six archives byte for byte, verifies the manifests and notices,
and checks a local versioned installation through a disposable file proxy.
The fixture does not establish that the public tag exists.

Runtime images are pinned by digest in `internal/backend/backend.go`. To update
one, confirm that the upstream build supports every shipped architecture, then
replace the tag, digest and `MinCUDA` together. `.github/scripts/check-images.sh`
verifies all three against the registry.

Before tagging, verify that the reviewed commit is on main. Reconcile open
release blockers, refresh third-party notices, and verify the runtime image
digests and model revisions. Review the source and symbol-level binary reports.
Investigate any stripped-binary advisory against the corresponding unstripped
build. Record the affected package and disposition.

A version tag triggers CI and repeats packaging against that tag. The release
job checks ancestry, verifies version parity, attests the six archives and
checksum manifest, and creates a **draft**. Publication is a manual step.
Before publishing, perform these checks in an isolated environment.

1. Run `bash .github/scripts/verify-release.sh vX.Y.Z`. It installs the public
   module with an empty cache, verifies the GitHub attestation of every asset
   against `release.yml` and the tag, checks the SHA-256 manifest, and compares
   the versions of the installed and downloaded CLI.
2. Test the tag as a release candidate first (`v1.0.0-rc.1`). It exercises the
   attestation step, which cannot run before a tag exists. Module versions are
   cached publicly, so never move or reuse a tag.
3. Exercise startup, cancellation, restart, cleanup and configuration migration
   using mock providers on supported native targets. Resolve failures before
   declaring platform support.
4. Rehearse rollback with a disposable copy of an older configuration. Settle
   or recover any recorded lease before restoring the previous binary and
   configuration. Never discard an unresolved recovery record. `v1.0.0` has no
   earlier release to return to. If it must be withdrawn, delete the release but
   keep the tag, add a `retract` directive in a patch release, and tell users to
   run `vastly ls` and `vastly down` first.
