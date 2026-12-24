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
	if m.Backend == backend.VLLM {
		parser := backend.ToolParser(m.Architecture, "", m.ToolParser)
		_, _ = fmt.Fprintf(&b, "vllm serve %s --host %s --port %d --api-key %s --dtype auto --max-model-len %d --enable-auto-tool-choice --tool-call-parser %s --gpu-memory-utilization 0.90\n",
			shellQuote(m.Repo), host, port, shellQuote(apiKey), context, shellQuote(parser))
		return b.String()
	}
	_, _ = fmt.Fprintf(&b, "BIN=/app/llama-server\nif [ ! -x \"$BIN\" ]; then BIN=$(command -v llama-server); fi\n")
	_, _ = fmt.Fprintf(&b, "\"$BIN\" --hf-repo %s --hf-file %s --jinja --n-gpu-layers 99 --ctx-size %d --host %s --port %d --api-key %s\n",
		shellQuote(m.Repo), shellQuote(m.HFFile), context, host, port, shellQuote(apiKey))
	return b.String()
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
