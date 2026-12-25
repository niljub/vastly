# vastly

Rent a Vast.ai GPU, serve a model, and get one OpenAI-compatible endpoint.

You pick a model. vastly estimates VRAM, shows the live price range, rents only after you confirm, and writes `.env` (`OPENAI_BASE_URL`, `OPENAI_API_KEY`, `MODEL`).

## Install

Download a release binary for your OS from [GitHub Releases](https://github.com/niljub/vastly/releases), or install a tagged version:

```bash
go install github.com/niljub/vastly/cmd/vastly@v1.0.0
```

Release builds report the tag as the version. `go install` of a tag reports that module version.

## Quickstart

```bash
export VAST_API_KEY=...          # or put the key in ~/.config/vastai/vast_api_key
vastly models
vastly price qwen4-35b-abliterated
vastly up qwen4-35b-abliterated
```

`up` keeps the SSH tunnel in the foreground. In another terminal:

```bash
set -a && source .env && set +a
# any OpenAI-compatible client, or:
vastly goose
```

Ctrl-C during `up`, or `vastly down`, destroys the instance.

## Commands

| Command | What it does |
| --- | --- |
| `vastly models` | List shipped defaults and models you added |
| `vastly models add <hf url or id> [--quant TIER] [--context N]` | Read the Hugging Face API and save a model |
| `vastly price <model>` | Live cheapest / typical / fastest $/hr, offer count, and download ETA |
| `vastly up <model> [--context N] [--max-price X] [--disk GB] [--backend vllm\|llamacpp] [--yes] [--verbose] [--pull-stall D] [--pull-timeout D]` | Confirm, rent, wait for `/v1/models`, write `.env` |
| `vastly status` | Instances, cost so far, endpoint |
| `vastly down [--all]` | Stop a running `up`, destroy, and verify |
| `vastly hosts` / `vastly hosts clear` | Show or forget measured host download speeds |
| `vastly goose` | Launch goose with env vars only |

Shipped defaults:

- `qwen4-35b-abliterated` — `SC117/Qwen4-35B-A3B-abliterated-UD-GGUF` tier `UD-Q4_K_XL` (llama.cpp)
- `qwen2.5-coder-32b` — `Qwen/Qwen2.5-Coder-32B-Instruct` (vLLM, hermes)
- `qwen2.5-coder-7b` — `Qwen/Qwen2.5-Coder-7B-Instruct` (vLLM, hermes)

GGUF repos use the official `ghcr.io/ggml-org/llama.cpp:server-cuda` image. Safetensors repos use `vllm/vllm-openai`. Gated models need `HF_TOKEN`.

`vastly models` includes a tools column: `ok`, `unreliable`, or `unknown`. After `up`, vastly runs a `tool_choice=auto` probe and stores the result in `tools.json`. A measured value overrides the shipped default. `unreliable` means auto mode often writes the call as text (`tool_calls` is null), so clients such as goose may print the command instead of running it. Prefer a model marked `ok` for tool use.

## Cost and safety

- Default `--max-price` is **$1.20/hr**, including storage. Nothing is rented above that cap.
- `up` ranks offers by price and host quality. Advertised `inet_down` is not trusted. Datacenter hosts are marked `DC` in `price` output. Use `--datacenter-only` to consider only datacenter hosts.
- During download, vastly measures allocated bytes under `/models` and the Hugging Face / llama.cpp caches, including GGUF shards and `*.incomplete` blobs. Progress uses a high-water mark so temporary dips from renamed or merged files do not look like lost bytes. Speed is judged only after about 120 seconds of download, on a 90-second sliding window, and the host is switched only if the rate stays below `--min-real-down` (default 30 MB/s) for several consecutive windows. A host is kept if the download is already about 70% done or the remaining ETA is under a few minutes. Slow or stalled hosts are remembered for 7 days in `hosts.json`. Up to 3 hosts are tried.
- Image pull shows one collapsed status line. Apt, dpkg, and Docker build noise is hidden unless `--verbose` is set or startup fails. If image status stops changing for `--pull-stall` (default 7m) or the pull lasts longer than `--pull-timeout` (default 12m), vastly destroys the instance, remembers the host, and tries the next offer.
- Price ETAs are conservative and host-specific (remembered speed, datacenter flag, GPU memory bandwidth). They do not trust advertised `inet_down`.
- If the local `up` process dies, `vastly status` warns that an instance may be orphaned. The instance also shuts itself down after about 15 minutes without a tunnel heartbeat, when Vast provides `CONTAINER_API_KEY` and `CONTAINER_ID`.
- Default host filters: verified, amd64, reliability ≥ 0.98, compute capability ≥ 7.0 (7.5 for vLLM), CUDA ≥ 12, GPU memory bandwidth ≥ 400 GB/s, download ≥ 200 Mb/s, no CMP mining cards. Override with `--min-compute-cap`, `--min-cuda`, `--min-mem-bw`, `--min-reliability`, `--min-inet-down`, `--allow-unverified`, `--allow-arm`, `--allow-cmp`.
- Disk size is model bytes plus headroom (20 GB llama.cpp, 40 GB vLLM) so the container image and download temp files fit. Override with `--disk`. Offers are filtered by `disk_space`.
- Model downloads use multiple connections when `aria2c` or `hf_transfer` is available, and fall back to a single stream.
- Any failure, timeout, or Ctrl-C during `up` destroys the instance. Instances are labeled `vastly-<id>` so `down --all` can find them. `No space left on device` fails fast and suggests a larger `--disk`.
- The model server gets a random per-instance API key. The port stays on the remote localhost and is reached only through an SSH tunnel.
- vastly never writes client config files. Connectors pass environment variables only.
- The Vast API key is never logged.

## Security scans

Supported build toolchain is Go 1.26. CI runs `govulncheck ./...` on source and fails on reachable findings.

`govulncheck` on an unstripped binary uses symbol information and can report zero affected symbols when the vulnerable package is not linked into a called path. A stripped release binary (`-ldflags "-s -w"`) has no symbol table, so the same scan falls back to module-level reporting and may flag an advisory such as `GO-2026-5932` even when the unstripped build shows no affected symbols. Treat a stripped-binary module finding as needing review against the unstripped scan and source scan. It is not by itself proof of an exploitable path.

Price ranking uses the conservative host estimate documented above. `--min-inet-down` filters offers before ranking. `--min-real-down` applies only while `up` measures a download.

## License

MIT
