package backend

import (
	"fmt"
	"strings"
)

const (
	LlamaCPP = "llamacpp"
	VLLM     = "vllm"
)

func Normalize(s string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "auto":
		return "", nil
	case "llamacpp", "llama.cpp", "llama":
		return LlamaCPP, nil
	case "vllm":
		return VLLM, nil
	default:
		return "", fmt.Errorf("unknown backend %q (use vllm or llamacpp)", s)
	}
}

// Select chooses a backend from repo type. override wins when set.
func Select(hasGGUF, hasSafetensors bool, override string) (string, error) {
	ov, err := Normalize(override)
	if err != nil {
		return "", err
	}
	if ov != "" {
		return ov, nil
	}
	if hasGGUF && !hasSafetensors {
		return LlamaCPP, nil
	}
	if hasSafetensors && !hasGGUF {
		return VLLM, nil
	}
	if hasGGUF && hasSafetensors {
		return LlamaCPP, nil
	}
	return "", fmt.Errorf("could not detect repo type (need GGUF or safetensors files)")
}

func Image(backend string) string {
	if backend == VLLM {
		return "vllm/vllm-openai:latest"
	}
	return "ghcr.io/ggml-org/llama.cpp:server-cuda"
}

func Port(backend string) int {
	if backend == VLLM {
		return 8000
	}
	return 8080
}

func ToolParser(arch, modelType, override string) string {
	if override != "" {
		return override
	}
	s := strings.ToLower(arch + " " + modelType)
	switch {
	case strings.Contains(s, "qwen3") && strings.Contains(s, "coder"):
		return "qwen3_xml"
	case strings.Contains(s, "qwen"):
		return "hermes"
	case strings.Contains(s, "llama"):
		return "llama3_json"
	case strings.Contains(s, "mistral"):
		return "mistral"
	case strings.Contains(s, "hermes"):
		return "hermes"
	default:
		return "hermes"
	}
}

var llamaArch = map[string]bool{
	"llama": true, "qwen2": true, "qwen2moe": true, "qwen3": true, "qwen3moe": true,
	"qwen4exp": true, "gemma": true, "gemma2": true, "gemma3": true, "phi2": true,
	"phi3": true, "mistral": true, "mixtral": true, "deepseek2": true, "command-r": true,
	"stablelm": true, "gptneox": true, "orion": true, "internlm2": true, "minicpm": true,
	"chatglm": true, "glm4": true, "cohere2": true, "olmo": true, "olmoe": true,
}

var vllmArch = map[string]bool{
	"llamaforcausallm": true, "qwen2forcausallm": true, "qwen3forcausallm": true,
	"qwen2moeforcausallm": true, "qwen3moeforcausallm": true, "mistralforcausallm": true,
	"mixtralforcausallm": true, "gemmaforcausallm": true, "gemma2forcausallm": true,
	"phi3forcausallm": true, "gptneoxforcausallm": true, "cohereforcausallm": true,
}

func WarnUnsupported(backend, architecture string) string {
	arch := strings.ToLower(strings.TrimSpace(architecture))
	if arch == "" {
		return "architecture is unknown; the official image may fail to load this model"
	}
	if backend == LlamaCPP {
		if llamaArch[arch] {
			if arch == "qwen4exp" {
				return "architecture qwen4exp needs a recent llama.cpp build (ggml-org server-cuda)"
			}
			return ""
		}
		return fmt.Sprintf("architecture %q may be unsupported by llama.cpp", architecture)
	}
	if vllmArch[arch] {
		return ""
	}
	return fmt.Sprintf("architecture %q may be unsupported by vLLM", architecture)
}

// Supports reports whether the selected backend supports this model family.
func Supports(name, architecture string) bool {
	arch := strings.ToLower(strings.TrimSpace(architecture))
	return (name == LlamaCPP && llamaArch[arch]) || (name == VLLM && vllmArch[arch])
}
