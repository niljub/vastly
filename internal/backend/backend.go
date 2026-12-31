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

// Runtime images are pinned to an index digest. The tag only documents the
// build. Update MinCUDA with them. The llama.cpp
// build must support qwen4exp, the architecture of a shipped model.
// .github/scripts/check-images.sh verifies these against their registries.
const (
	vllmImage  = "vllm/vllm-openai:v0.28.0-cu129@sha256:ac259a0111c6cf462a72e449962b84f7a624b5cbec24bd7d9ec3b67d40ffd1bf"
	llamaImage = "ghcr.io/ggml-org/llama.cpp:server-cuda12-b13709@sha256:c2a5213104868a3620e65d19d7610433783f59bdd08595425d9b7b3f47acf631"
)

// MinCUDA is the version the pinned image declares in NVIDIA_REQUIRE_CUDA. An
// older host can be rented and billed but may refuse to start the container.
func MinCUDA(backend string) float64 {
	if backend == VLLM {
		return 12.9
	}
	return 12.8
}

func Image(backend string) string {
	if backend == VLLM {
		return vllmImage
	}
	return llamaImage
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
