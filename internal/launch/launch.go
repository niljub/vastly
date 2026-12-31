package launch

import (
	"fmt"
	"strings"

	"github.com/niljub/vastly/internal/backend"
	"github.com/niljub/vastly/internal/catalog"
)

const (
	llamaHeadroomGB = 20
	vllmHeadroomGB  = 40
	minDiskGB       = 32
)

func DiskGB(m catalog.Model) int {
	bytes := catalog.DownloadBytes(m)
	gb := int((bytes + 999_999_999) / 1_000_000_000)
	headroom := llamaHeadroomGB
	if m.Backend == backend.VLLM {
		headroom = vllmHeadroomGB
	}
	gb += headroom
	if gb < minDiskGB {
		gb = minDiskGB
	}
	return gb
}

func ResolveDiskGB(m catalog.Model, override int) int {
	if override > 0 {
		return override
	}
	return DiskGB(m)
}

func Onstart(m catalog.Model, context int, apiKey, hfToken string) string {
	host := "127.0.0.1"
	port := backend.Port(m.Backend)
	var b strings.Builder
	b.WriteString("#!/bin/bash\nset -euo pipefail\n")
	if hfToken != "" {
		b.WriteString("export HF_TOKEN=" + shellQuote(hfToken) + "\n")
		b.WriteString("export HUGGING_FACE_HUB_TOKEN=" + shellQuote(hfToken) + "\n")
	}
	b.WriteString(watchdogScript())
	b.WriteString("export HF_HUB_ENABLE_HF_TRANSFER=1\n")
	b.WriteString("python3 -m pip install -q hf_transfer >/dev/null 2>&1 || pip install -q hf_transfer >/dev/null 2>&1 || true\n")
	if m.Backend == backend.VLLM {
		parser := backend.ToolParser(m.Architecture, "", m.ToolParser)
		revision := ""
		if m.Revision != "" {
			revision = " --revision " + shellQuote(m.Revision)
		}
		_, _ = fmt.Fprintf(&b, "vllm serve %s%s --host %s --port %d --api-key %s --dtype auto --max-model-len %d --enable-auto-tool-choice --tool-call-parser %s --gpu-memory-utilization 0.90\n",
			shellQuote(m.Repo), revision, host, port, shellQuote(apiKey), context, shellQuote(parser))
		return b.String()
	}
	files := m.Files
	if len(files) == 0 && m.HFFile != "" {
		files = []string{m.HFFile}
	}
	b.WriteString("mkdir -p /models\n")
	b.WriteString("download() {\n")
	b.WriteString("  url=\"$1\"; dest=\"$2\"\n")
	auth := ""
	if hfToken != "" {
		auth = " --header=\"Authorization: Bearer $HF_TOKEN\""
	}
	b.WriteString("  if command -v aria2c >/dev/null 2>&1; then\n")
	b.WriteString("    aria2c -x16 -s16 -k1M --file-allocation=none --allow-overwrite=true --auto-file-renaming=false" + auth + " -d \"$(dirname \"$dest\")\" -o \"$(basename \"$dest\")\" \"$url\" && return 0\n")
	b.WriteString("  fi\n")
	curlAuth := ""
	if hfToken != "" {
		curlAuth = " -H \"Authorization: Bearer $HF_TOKEN\""
	}
	b.WriteString("  curl -L --fail --retry 3" + curlAuth + " -o \"$dest\" \"$url\"\n")
	b.WriteString("}\n")
	revision := m.Revision
	if revision == "" {
		revision = "main"
	}
	for _, f := range files {
		url := "https://huggingface.co/" + m.Repo + "/resolve/" + revision + "/" + f
		dest := "/models/" + filepathBase(f)
		_, _ = fmt.Fprintf(&b, "download %s %s\n", shellQuote(url), shellQuote(dest))
	}
	first := m.HFFile
	if first == "" && len(files) > 0 {
		first = files[0]
	}
	_, _ = fmt.Fprintf(&b, "BIN=/app/llama-server\nif [ ! -x \"$BIN\" ]; then BIN=$(command -v llama-server); fi\n")
	alias := m.Name
	if alias == "" {
		alias = m.Repo
	}
	_, _ = fmt.Fprintf(&b, "test -s %s\n", shellQuote("/models/"+filepathBase(first)))
	_, _ = fmt.Fprintf(&b, "\"$BIN\" -m %s --alias %s --jinja --n-gpu-layers 99 --ctx-size %d --host %s --port %d --api-key %s\n",
		shellQuote("/models/"+filepathBase(first)), shellQuote(alias), context, host, port, shellQuote(apiKey))
	return b.String()
}

// Only an explicit empty detail reply confirms the deletion. Vast also sends
// 404 for a rejected key. The retries cover an outage of about an hour.
func watchdogScript() string {
	return `touch /tmp/vastly-heartbeat
(
  if [ -z "${CONTAINER_API_KEY:-}" ] || [ -z "${CONTAINER_ID:-}" ] || ! command -v curl >/dev/null; then
    echo "vastly watchdog unavailable; verify shutdown manually" >&2
    exit 1
  fi
  url="https://console.vast.ai/api/v0/instances/${CONTAINER_ID}/"
  export -n CONTAINER_API_KEY
  request() {
    curl -s --connect-timeout 5 --max-time 15 -X "$1" -H @- -w '\n%{http_code}' "$url" <<< "Authorization: Bearer $CONTAINER_API_KEY" || true
  }
  while true; do
    sleep 30
    now=$(date +%s)
    mt=$(stat -c %Y /tmp/vastly-heartbeat 2>/dev/null || echo 0)
    if [ $((now-mt)) -gt 900 ]; then
      for ((attempt=1; attempt<=60; attempt++)); do
        request DELETE >/dev/null
        reply=$(request GET)
        if [ "${reply//[[:space:]]/}" = '{"instances":null}200' ]; then
          exit 0
        fi
        echo "vastly watchdog could not confirm shutdown (attempt $attempt)" >&2
        if [ "$attempt" != 60 ]; then sleep 60; fi
      done
      echo "vastly watchdog cleanup unresolved; check the Vast console" >&2
      exit 1
    fi
  done
) &
echo "$!" > /tmp/vastly-watchdog
unset CONTAINER_API_KEY
`
}

// WatchdogCheck succeeds only while the watchdog process runs in the container.
// It does not show that Vast would accept the container's key.
const WatchdogCheck = `kill -0 "$(cat /tmp/vastly-watchdog)"`

func filepathBase(p string) string {
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[i+1:]
	}
	return p
}

func Env(m catalog.Model, apiKey, hfToken string) map[string]string {
	env := map[string]string{
		"VASTLY_API_KEY": apiKey,
	}
	if hfToken != "" {
		env["HF_TOKEN"] = hfToken
		env["HUGGING_FACE_HUB_TOKEN"] = hfToken
	}
	return env
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}
