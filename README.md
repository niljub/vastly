# vastly

[**Quick start**](#quick-start) | [**Commands**](#commands) | [**Models**](#models) | [**FAQ**](#faq) | [**Details**](#details)

[![CI](https://github.com/niljub/vastly/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/niljub/vastly/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/niljub/vastly?sort=semver)](https://github.com/niljub/vastly/releases)
[![Go reference](https://pkg.go.dev/badge/github.com/niljub/vastly.svg)](https://pkg.go.dev/github.com/niljub/vastly)
[![Go version](https://img.shields.io/github/go-mod/go-version/niljub/vastly)](go.mod)
![Platforms](https://img.shields.io/badge/platform-linux%20%7C%20macOS%20%7C%20windows-lightgrey)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)
[![GitHub stars](https://img.shields.io/github/stars/niljub/vastly?style=social)](https://github.com/niljub/vastly/stargazers)

**Rent a GPU on [Vast.ai](https://vast.ai), run an open model on it, and use it
like the OpenAI API. One command to start, one to stop.**

Vastly lets you compare matching offers, asks before renting, starts vLLM or llama.cpp,
and opens a private endpoint on your computer through SSH. When you stop, it
deletes the GPU and checks that it is gone.

> **This costs real money.** Billing starts when you confirm the rental and
> includes download and startup time. Hosts may charge for downloads on top of
> the hourly price. Always finish with `vastly down`.

## Quick start

**1. Install** with Go 1.26 or newer, or download a
[release](https://github.com/niljub/vastly/releases) for your system:

```bash
go install github.com/niljub/vastly/cmd/vastly@latest
```

**2. Add your Vast.ai API key.** Vastly also finds the key saved by the Vast CLI
in `~/.config/vastai/vast_api_key`.

```bash
export VAST_API_KEY=...
```

**3. Check prices.** This rents nothing.

```bash
vastly price qwen2.5-coder-7b --max-price 0.40
```

**4. Start.** Choose an offer, review the quote, type `y`, and leave this terminal open. The first
start can take 25 minutes, because the vLLM image alone is about 11 GB.

```bash
vastly up qwen2.5-coder-7b --max-price 0.40
```

**5. Use it** in a second terminal once you see `endpoint ready`. `up` prints the
path of a private settings file.

```bash
source "/path/printed/by/up/endpoint.env"
curl "$OPENAI_BASE_URL/chat/completions" \
  -H "Authorization: Bearer $OPENAI_API_KEY" \
  -H "Content-Type: application/json" \
  -d "{\"model\": \"$MODEL\", \"messages\": [{\"role\": \"user\", \"content\": \"Hello\"}]}"
```

Any client that accepts an OpenAI base URL, key and model works the same way.
For [goose](https://github.com/block/goose), run `vastly goose`.

**6. Stop** with Ctrl-C in the first terminal, or in the second:

```bash
vastly down
vastly ls      # should say: no active instances
```

If anything looks wrong, check the [Vast console](https://cloud.vast.ai/instances/).

## Commands

| Command | What it does |
|---|---|
| `vastly models` | List the available models |
| `vastly models add ORG/REPO --name NAME` | Add a public Hugging Face model |
| `vastly price MODEL` | Show live prices and download costs, without renting |
| `vastly up MODEL` | Rent a GPU and keep the endpoint open |
| `vastly status` | Show the session, its endpoint and the estimated cost |
| `vastly ls` | List every active instance on your account |
| `vastly down` | Delete the current instance |
| `vastly goose` | Start goose with the current endpoint |
| `vastly hosts` | Show remembered download speeds |

Add `--help` to any command for its options.

## Models

| Name | Runs on | Automatic tool calls |
|---|---|---|
| `qwen2.5-coder-7b` | vLLM | Unreliable |
| `qwen2.5-coder-32b` | vLLM | Not tested |
| `qwen4-35b-abliterated` | llama.cpp | Reported as working |

## FAQ

### What will it cost?

`--max-price` limits the hourly price only, $1.20 by default. It does not limit
downloads or your total bill. In one test, downloads cost $0.52 and the GPU and
disk $0.03. `vastly price` shows both rates before you rent.

### Why does `up` refuse to rent?

Vastly runs one session at a time. Run `vastly ls` to see what is still active
and `vastly down` to delete it. If a record cannot be cleared, see
[Recovery and configuration](#recovery-and-configuration).

### Why does `down` say "foreground lease is not visible"?

While `up` moves to another machine, `down` can be refused for a moment. Try
again, or press Ctrl-C in the terminal running `up`.

### What if my computer crashes or loses its connection?

Vastly reconnects after short interruptions of up to two minutes. If your
computer fails, a watchdog in the container tries to delete the instance after
about 15 minutes. It is a safety net, not a spending limit. Run `vastly ls` and
`vastly down` when you are back.

### Why does the model print a command instead of running it?

Some models do not call tools reliably. Check the [Models](#models) table.

### Can I use it for confidential data?

Not unless you verify the SSH host yourself. By default, any host key is accepted.

## Details

### Choosing a model and host

- `vastly models add ORG/REPO --name ALIAS` pins a public Hugging Face commit.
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

### Compare offers before renting

For a short session, try `vastly up qwen2.5-coder-7b --duration 20m`.
In a terminal, `up` lists matching offers by estimated total cost, lowest first.
Use the arrow keys or `j` and `k` to move. Sort with `h` (hourly quote including
requested disk), `d` (model download cost), `e` (startup ETA) or `t` (total).
Press the same key again to reverse the order. Unknowns stay last. The
highlight follows the same offer ID. Press Enter to review the selected
quote, then confirm separately. Esc, `q` or Ctrl-C cancels selection.

The estimate adds one model download (decimal GB × host price per GB) to
the hourly quote multiplied by startup hours plus usable inference hours.
Startup uses the host-specific model download ETA as a proxy. Image pull,
model loading and other delays can add billed time. Image transfer, uploads
and repeated downloads are excluded. Missing prices or ETAs make the
corresponding estimates unknown. **`--duration` defaults to 1h and only
affects the comparison.** It does not stop the rental or cap your bill.

Small or unsupported terminals use plain text. Enter a sort key, an offer ID
or `q`, followed by Enter. Use `--picker plain` to request this even with
redirected streams. With `--picker off` or redirected input or output in the
default `auto` mode, Vastly proposes its usual ranked offer for confirmation.
`--yes` bypasses selection and confirmation and cannot be combined with
`--picker plain`.

After confirmation, Vastly checks the selected offer against a fresh search
with the same filters and disk allocation. If the offer disappears, changes
host, hardware or price, or fails to start, Vastly stops. Run `up` again to
choose another offer. The startup deadline includes selection and confirmation.

### Costs and startup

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

With automatic selection, retries require confirmation by default. **`up --yes` authorizes the initial
offer and retries up to the cap**. Up to three hosts may be tried. The default
startup budget is `--timeout 45m` across attempts, including confirmation,
with `--pull-stall 15m` and `--pull-timeout 25m`
for image pulls. Once Vast reports a host running, it has three minutes to accept
SSH. After that Vastly deletes the rental, confirms the deletion and, with
automatic selection, offers the next host. It does not try another host if the SSH key is rejected or the host
key does not match. The vLLM image is about 11 GB, so starting it can take 25 minutes. Cleanup has a separate time budget. A ready session keeps
running, and billing continues until the provider ends the rental.

Readiness requires the expected model in authenticated `/v1/models` and a
nonempty assistant reply from `/v1/chat/completions`. The tools column reports
automatic tool-call reliability separately. A model marked `unreliable` may
print a command instead of calling a tool.

### Recovery and configuration

- `up` writes `OPENAI_BASE_URL`, `OPENAI_API_KEY` and `MODEL` to a private
  `endpoint.env` in the Vastly configuration directory. For a project dotenv
  file, add `--env-file .env`. Use the same account and configuration directory
  in both terminals.
- `vastly goose` requires an active session. It excludes provider and model-host
  keys from the child environment and leaves client configuration untouched.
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

### Build from source

```bash
git clone https://github.com/niljub/vastly && cd vastly
go build -o vastly ./cmd/vastly
./vastly --version
```

On Windows, use `go build -o vastly.exe ./cmd/vastly` and `.\vastly.exe`. CI and
releases use Go 1.26.12. Releases come with SHA-256 checksums and
[attestations](https://docs.github.com/actions/security-for-github-actions/using-artifact-attestations):
`gh attestation verify FILE --repo niljub/vastly`.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md) for tests, connectors and releases, and
[RELEASE_ACCEPTANCE.md](RELEASE_ACCEPTANCE.md) for what was tested and the known
limitations.

## License

MIT. See [LICENSE](LICENSE) and [third-party notices](THIRD_PARTY_NOTICES).
