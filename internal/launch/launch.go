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

func Onstart(m catalog.Model, context int, apiKey, hfToken string, bindAll bool) string {
	host := "127.0.0.1"
	if bindAll {
		host = "0.0.0.0"
	}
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
		_, _ = fmt.Fprintf(&b, "vllm serve %s --host %s --port %d --api-key %s --dtype auto --max-model-len %d --enable-auto-tool-choice --tool-call-parser %s --gpu-memory-utilization 0.90\n",
			shellQuote(m.Repo), host, port, shellQuote(apiKey), context, shellQuote(parser))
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
	for _, f := range files {
		url := "https://huggingface.co/" + m.Repo + "/resolve/main/" + f
		dest := "/models/" + filepathBase(f)
		_, _ = fmt.Fprintf(&b, "download %s %s\n", shellQuote(url), shellQuote(dest))
	}
	first := m.HFFile
	if first == "" && len(files) > 0 {
		first = files[0]
	}
	_, _ = fmt.Fprintf(&b, "BIN=/app/llama-server\nif [ ! -x \"$BIN\" ]; then BIN=$(command -v llama-server); fi\n")
	_, _ = fmt.Fprintf(&b, "if [ -f %s ]; then\n", shellQuote("/models/"+filepathBase(first)))
	_, _ = fmt.Fprintf(&b, "  \"$BIN\" -m %s --jinja --n-gpu-layers 99 --ctx-size %d --host %s --port %d --api-key %s\n",
		shellQuote("/models/"+filepathBase(first)), context, host, port, shellQuote(apiKey))
	b.WriteString("else\n")
	_, _ = fmt.Fprintf(&b, "  \"$BIN\" --hf-repo %s --hf-file %s --jinja --n-gpu-layers 99 --ctx-size %d --host %s --port %d --api-key %s\n",
		shellQuote(m.Repo), shellQuote(m.HFFile), context, host, port, shellQuote(apiKey))
	b.WriteString("fi\n")
	return b.String()
}

func watchdogScript() string {
	return `touch /tmp/vastly-heartbeat
(
  while true; do
    sleep 30
    if [ -f /tmp/vastly-heartbeat ]; then
      now=$(date +%s)
      mt=$(stat -c %Y /tmp/vastly-heartbeat 2>/dev/null || echo "$now")
      if [ $((now-mt)) -gt 900 ]; then
        if [ -n "${CONTAINER_API_KEY:-}" ] && [ -n "${CONTAINER_ID:-}" ]; then
          curl -fsS -X DELETE -H "Authorization: Bearer $CONTAINER_API_KEY" "https://console.vast.ai/api/v0/instances/${CONTAINER_ID}/" >/dev/null 2>&1 || true
        fi
        exit 0
      fi
    fi
  done
) &
`
}

func filepathBase(p string) string {
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[i+1:]
	}
	return p
}

func Env(m catalog.Model, apiKey, hfToken string, bindAll bool) map[string]string {
	port := backend.Port(m.Backend)
	env := map[string]string{
		"VASTLY_API_KEY": apiKey,
	}
	if hfToken != "" {
		env["HF_TOKEN"] = hfToken
		env["HUGGING_FACE_HUB_TOKEN"] = hfToken
	}
	if bindAll {
		env[fmt.Sprintf("-p %d:%d", port, port)] = "1"
	}
	return env
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}
