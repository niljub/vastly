# vastly

Vastly rents a GPU on Vast.ai, starts an OpenAI-compatible model server and
connects it to a local port over SSH. **Rentals cost money from creation,
including time spent downloading, starting and cleaning up.**

## Install and try it

Build this candidate from the repository root with Go 1.26.12.

```bash
go build -o vastly ./cmd/vastly
./vastly --version
./vastly models
```

On Windows, build with `go build -o vastly.exe ./cmd/vastly` and run
`.\vastly.exe`. For a published version, choose a matching
[release](https://github.com/niljub/vastly/releases) or install its exact tag
with `go install github.com/niljub/vastly/cmd/vastly@TAG`. Replace `TAG` with
an existing version including the leading `v`. Check `vastly --version`.

Set `VAST_API_KEY` privately or use the Vast CLI key file at
`~/.config/vastai/vast_api_key`. Use the same account and local configuration in both terminals.

```bash
./vastly price qwen2.5-coder-7b --max-price 0.80
./vastly up qwen2.5-coder-7b --max-price 0.80
```

`price` checks live offers without renting. Review the specific offer in
`up` before confirming. Leave that terminal open. Once the endpoint is ready,
use a client that reads `OPENAI_BASE_URL`, `OPENAI_API_KEY` and `MODEL` from
the private `endpoint.env` in your Vastly configuration directory. The CLI
prints its path. For a project dotenv file, explicitly add `--env-file .env`
to `up`. With goose installed, run `./vastly goose` in a second terminal.
It requires an active Vastly session. It excludes provider and model-host keys
from the child environment and leaves client configuration untouched.

Press **Ctrl-C** in the first terminal or run `./vastly down` in the second.
Check `./vastly ls` and confirm teardown in the Vast console if uncertain.

## Choosing a model and host

- The shipped catalog includes `qwen4-35b-abliterated` (llama.cpp, GGUF
  `UD-Q4_K_XL`) and `qwen2.5-coder-7b` / `qwen2.5-coder-32b` (vLLM, safetensors).
  `vastly models add ORG/REPO --name ALIAS` pins a public Hugging Face commit.
  Use `--quant TIER` for GGUF and `--replace` to replace a user alias.
  Shipped names are reserved. Exact repository IDs take precedence over aliases.
  Specify the quant when a repository has multiple entries.
- `price` and `up` resolve a commit and check the config or GGUF metadata,
  selected shard set, lengths and read access. Gated and private models are
  unsupported. The CLI does not forward your HF token to a rental. Preflight
  cannot guarantee the entire download or that the runtime image will load it.
- `--backend` must match the selected artifacts. Weights, context-dependent
  KV cache and runtime headroom must fit on one GPU, using 90% of device memory
  for vLLM. `--disk` must cover the weights plus 20 GB for llama.cpp or 40 GB
  for vLLM, with a 32 GB minimum. Use `--context` to adjust the context length.
- Default filters require verified amd64 hosts with reliability ≥ 0.98, CUDA ≥ 12.9
  for vLLM or ≥ 12.8 for llama.cpp (required by the pinned images),
  GPU bandwidth ≥ 400 GB/s, compute capability ≥ 7.0 (7.5 for vLLM) and advertised
  download ≥ 200 Mb/s. CMP cards are excluded. `--datacenter-only` selects DC hosts.
  See `vastly up --help` for overrides.
- `--min-inet-down` filters advertised Mb/s. Download ETAs use cached measurements
  or estimates based on host type and GPU bandwidth. `--min-real-down` defaults to
  30 MB/s for cached measurements and sustained slow downloads. After a
  two-minute grace period, three slow windows or a projected wait above
  25 minutes can trigger a retry. Downloads at least 70% complete or within
  three minutes of completion are allowed to continue. Use `vastly hosts` to inspect the seven-day
  cache and `vastly hosts clear` to reset it.

## Costs and startup

`--max-price` defaults to **$1.20/hour** and must be finite and positive.
Vastly requests a quote for the specified storage allocation. `price` and the
`up` confirmation also show the host's download price per GB and the estimated
cost of downloading the model files, or `unknown` if the host reports no price.
The runtime image (about 11 GB for vLLM), uploads and repeated downloads are not
in that estimate. Vast may bill more or less. In one live test the estimate would
have been $0.59 and Vast billed $0.52 for downloads. The cap controls the hourly
rental rate, not transfer charges, which some hosts bill per GB and which can
exceed the rental itself. It cannot limit total spend or prevent charges before an unexpected
rate is detected. Vastly checks the reported rate after creation and attempts
cleanup if it is missing or exceeds the individual quote. Every 30 seconds,
it refreshes the heartbeat and checks the running contract. If Vast or the
connection does not answer, Vastly keeps the rental for up to two minutes and
reconnects on the same local port. **Billing continues meanwhile.** After that,
or at once on a wrong instance, a rate above the quote, `down` or Ctrl-C, it
destroys the rental. Cleanup retries for up to two minutes too, then keeps the
lease for `vastly down`. `status` reports estimates. Check provider
billing for actual charges.

Interactive retries require confirmation. **`up --yes` authorizes the initial
offer and retries up to the cap**. Up to three hosts may be tried. The default
startup budget is `--timeout 45m` across attempts, including confirmation,
with `--pull-stall 15m` and `--pull-timeout 25m`
for image pulls. Once Vast reports a host running, it has three minutes to accept
SSH. After that Vastly deletes the rental, confirms the deletion and offers the
next host. It does not try another host if the SSH key is rejected or the host
key does not match. The vLLM image is about 11 GB, so starting it can take 25 minutes. Cleanup has a separate time budget. A ready session keeps
running, and billing continues until the provider ends the rental.

Readiness requires the expected model in authenticated `/v1/models` and a
nonempty assistant reply from `/v1/chat/completions`. The tools column reports
automatic tool-call reliability separately. A model marked `unreliable` may
print a command instead of calling a tool.

## Recovery and configuration

- One foreground session owns a lock in the user configuration directory.
  Keep `VASTLY_CONFIG_DIR` consistent if you override it. A second `up` cannot
  take over a running session. The operating system releases the lock when the
  process ends, even after a crash. The PID in `session.lock` is diagnostic only.
- `vastly ls` lists every active instance on the account with its ID, status,
  hourly rate and whether Vastly manages it, meaning its label starts with
  `vastly-`. Stopped instances are included because storage can still be billed.
- `up` stops before renting if any managed instance, recorded lease or pending
  cleanup exists, or if the instance list cannot be read completely. It shows
  the instances and deletes nothing. Destroy one with `vastly down` or
  `vastly down ID`, or replace the recorded lease as follows.
- `up MODEL --replace-id ID` explicitly authorizes deletion of a verified
  recorded instance with no live local owner. **Deletion happens before you
  confirm the next offer.** Declining that offer cannot restore the old instance.
- An interrupted create or unverified deletion can leave a billable instance.
  Keep `state.json` and `cleanup.json`. Restore the original account credentials,
  inspect the recorded ID or label in the console, and retry `vastly down`.
  Use `vastly down ID` to recover an individual target independently. Never
  delete recovery files to force a new rental.
- If a rental that Vast has shown at least once to the same account has since
  disappeared, `down` and `down --all` clear its record only after Vast answers
  the ID with an explicit empty result and two consecutive complete inventories
  contain neither the ID nor the label. Authentication failures, other errors
  and incomplete or inconsistent pages count as unknown. Other invisible
  records, including every record without an ID, stay unresolved, and `up`
  does not rent while one exists.
- `vastly down --forget` is a last resort for a record that `down` cannot clear,
  for example after the API key was replaced. Destroy the instance in the Vast
  console first. The command shows the lease and the current instances, refuses
  while a session runs or the instance is still visible, and asks you to type
  `forget` and the label. **It destroys nothing. If the rental still exists, its
  billing continues untracked.**
- `vastly down --all` can affect **every matching Vastly instance on the
  account**, including other projects. Review the targets before confirming.
  `down --all --yes` skips that prompt.
- Vastly records the absolute path of the selected file (ending in `.env`). Existing endpoint keys block startup.
  After verified teardown it removes only an unchanged, unambiguous set of its
  three assignments. Resolve edited or duplicate keys manually. Keep `.env`,
  configuration files and logs private and out of version control.
- The endpoint uses a per-session key and a loopback SSH tunnel. Set
  `VASTLY_SSH_HOST_FINGERPRINT` to an independently verified OpenSSH SHA256
  fingerprint to check the host key.
- **Known 1.0 limitation:** without that variable, any SSH host key is accepted,
  because Vast supplies no fingerprint that Vastly could check. Someone able to
  intercept the connection could impersonate the host and read prompts, replies
  and the session endpoint key. Your Vast API key and Hugging Face token are not
  sent over this connection. Do not use Vastly for confidential data unless you
  can verify the fingerprint yourself.
- The container watchdog attempts shutdown after about 15 minutes without a
  heartbeat and retries for about an hour. It is not a spending limit. It requires container-scoped provider credentials, curl and network access.
  `up` reports the endpoint as ready only if the watchdog is running, and otherwise
  destroys the instance. This does not prove that Vast would accept its credentials.
  Always verify shutdown independently if the local process dies.
- **Known billing risk:** the watchdog exists only once the container has started.
  If this computer fails or the reply to the create request is lost before that,
  an instance can keep running and charging. Run `vastly ls`, then `vastly down`
  or `vastly down ID`, and check the Vast console. The hourly rate cap limits the
  price per hour, not the total.

## Release checks

CI covers Linux tests, native Windows and macOS smoke tests, and Linux,
macOS and Windows builds for amd64 and arm64. Packaging compares two builds
and checks a local module installation. A release tag creates a draft after
CI, with SHA-256 checksums, notices and attestations. Before publishing,
verify the public install, native lifecycle and rollback, and review source
and unstripped binary dependency reports. See [CONTRIBUTING.md](CONTRIBUTING.md)
for the verification commands and remaining release gates.

## License

MIT. See [third-party notices](THIRD_PARTY_NOTICES).
