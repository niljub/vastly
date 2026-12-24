package launch

import (
	"fmt"
	"strings"

	"github.com/niljub/vastly/internal/backend"
	"github.com/niljub/vastly/internal/catalog"
)

func DiskGB(m catalog.Model) int {
	var bytes int64
	if m.FileBytes > 0 {
		bytes = m.FileBytes
	} else if m.ParamCount > 0 {
		bytes = m.ParamCount * 2
	}
	gb := int(bytes/(1000*1000*1000)) + 24
	if gb < 32 {
		gb = 32
	}
	if gb < 80 && m.Backend == backend.VLLM && m.ParamCount > 20_000_000_000 {
		gb = 80
	}
	return gb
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
