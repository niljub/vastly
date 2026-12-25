package session

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

func WaitModels(baseURL, apiKey string, deadline time.Time) error {
	var last error
	for time.Now().Before(deadline) {
		if err := WaitModelsOnce(baseURL, apiKey); err == nil {
			return nil
		} else {
			last = err
		}
		time.Sleep(3 * time.Second)
	}
	if last == nil {
		last = fmt.Errorf("health timeout")
	}
	return last
}

func WaitModelsOnce(baseURL, apiKey string) error {
	client := &http.Client{Timeout: 8 * time.Second}
	url := strings.TrimRight(baseURL, "/")
	if !strings.HasSuffix(url, "/v1") {
		url += "/v1"
	}
	url += "/models"
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	req.Header.Set("Authorization", "Bearer "+apiKey)
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	_ = resp.Body.Close()
	if resp.StatusCode == 200 && modelsReady(body) {
		return nil
	}
	return fmt.Errorf("health HTTP %d", resp.StatusCode)
}

func modelsReady(body []byte) bool {
	var wrap struct {
		Data []json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &wrap); err != nil {
		return false
	}
	return len(wrap.Data) > 0
}

func ConfirmReady(baseURL, apiKey, model string) error {
	if err := WaitModelsOnce(baseURL, apiKey); err != nil {
		return err
	}
	return completionReady(baseURL, apiKey, model)
}

func completionReady(baseURL, apiKey, model string) error {
	url := strings.TrimRight(baseURL, "/")
	if !strings.HasSuffix(url, "/v1") {
		url += "/v1"
	}
	payload := map[string]any{
		"model": model,
		"messages": []map[string]string{
			{"role": "user", "content": "Reply with the word pong."},
		},
		"max_tokens": 8,
	}
	b, _ := json.Marshal(payload)
	req, err := http.NewRequest(http.MethodPost, url+"/chat/completions", bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 90 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("completion HTTP %d", resp.StatusCode)
	}
	var wrap struct {
		Choices []json.RawMessage `json:"choices"`
	}
	if err := json.Unmarshal(body, &wrap); err != nil || len(wrap.Choices) == 0 {
		return fmt.Errorf("completion returned no choices")
	}
	return nil
}

func Warmup(baseURL, apiKey, model string) error {
	url := strings.TrimRight(baseURL, "/")
	if !strings.HasSuffix(url, "/v1") {
		url += "/v1"
	}
	payload := map[string]any{
		"model": model,
		"messages": []map[string]string{
			{"role": "user", "content": "Reply with the word pong."},
		},
		"max_tokens": 8,
	}
	b, _ := json.Marshal(payload)
	req, err := http.NewRequest(http.MethodPost, url+"/chat/completions", bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 90 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("warmup HTTP %d", resp.StatusCode)
	}
	return nil
}

func ToolCallCheck(baseURL, apiKey, model string) error {
	url := strings.TrimRight(baseURL, "/")
	if !strings.HasSuffix(url, "/v1") {
		url += "/v1"
	}
	payload := map[string]any{
		"model": model,
		"messages": []map[string]string{
			{"role": "user", "content": "Call the ping tool with value hello. Do not answer in text."},
		},
		"tools": []map[string]any{
			{
				"type": "function",
				"function": map[string]any{
					"name":        "ping",
					"description": "Return the given value",
					"parameters": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"value": map[string]any{"type": "string"},
						},
						"required": []string{"value"},
					},
				},
			},
		},
		"tool_choice": "required",
		"max_tokens":  96,
	}
	b, _ := json.Marshal(payload)
	req, err := http.NewRequest(http.MethodPost, url+"/chat/completions", bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 40 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("tool-call check HTTP %d", resp.StatusCode)
	}
	var parsed struct {
		Choices []struct {
			Message struct {
				Content          string `json:"content"`
				Reasoning        string `json:"reasoning"`
				ReasoningContent string `json:"reasoning_content"`
				ToolCalls        []any  `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return fmt.Errorf("tool-call check decode: %w", err)
	}
	if len(parsed.Choices) == 0 {
		return fmt.Errorf("tool-call check: empty response")
	}
	msg := parsed.Choices[0].Message
	if len(msg.ToolCalls) > 0 {
		return nil
	}
	return fmt.Errorf("tool-call check: model did not return a tool call")
}

const (
	ToolReplyProper      = "proper"
	ToolReplyTextWrapped = "text"
	ToolReplyPlain       = "plain"
)

// ClassifyToolReply distinguishes a real tool_calls entry from a call written
// as text (XML/function_call tags) or a plain answer.
func ClassifyToolReply(body []byte) string {
	var parsed struct {
		Choices []struct {
			Message struct {
				Content          string `json:"content"`
				Reasoning        string `json:"reasoning"`
				ReasoningContent string `json:"reasoning_content"`
				ToolCalls        []any  `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil || len(parsed.Choices) == 0 {
		return ToolReplyPlain
	}
	msg := parsed.Choices[0].Message
	if len(msg.ToolCalls) > 0 {
		return ToolReplyProper
	}
	text := strings.ToLower(msg.Content + "\n" + msg.Reasoning + "\n" + msg.ReasoningContent)
	if strings.Contains(text, "<tool") || strings.Contains(text, "<function_call") || strings.Contains(text, "<tool_call") || strings.Contains(text, "```xml") {
		return ToolReplyTextWrapped
	}
	return ToolReplyPlain
}

// AutoToolOK reports whether most auto-mode replies were proper tool_calls.
func AutoToolOK(kinds []string) bool {
	if len(kinds) == 0 {
		return false
	}
	proper := 0
	for _, k := range kinds {
		if k == ToolReplyProper {
			proper++
		}
	}
	return proper*2 >= len(kinds)
}

func AutoToolProbe(baseURL, apiKey, model string, tries int) (string, error) {
	if tries <= 0 {
		tries = 3
	}
	url := strings.TrimRight(baseURL, "/")
	if !strings.HasSuffix(url, "/v1") {
		url += "/v1"
	}
	payload := map[string]any{
		"model": model,
		"messages": []map[string]string{
			{"role": "user", "content": "What is the weather in Paris right now? Use the get_weather tool. Do not guess or answer in text."},
		},
		"tools": []map[string]any{
			{
				"type": "function",
				"function": map[string]any{
					"name":        "get_weather",
					"description": "Return the current weather for a city",
					"parameters": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"city": map[string]any{"type": "string"},
						},
						"required": []string{"city"},
					},
				},
			},
		},
		"tool_choice": "auto",
		"max_tokens":  128,
	}
	b, _ := json.Marshal(payload)
	client := &http.Client{Timeout: 40 * time.Second}
	kinds := make([]string, 0, tries)
	var last error
	for i := 0; i < tries; i++ {
		req, err := http.NewRequest(http.MethodPost, url+"/chat/completions", bytes.NewReader(b))
		if err != nil {
			return "", err
		}
		req.Header.Set("Authorization", "Bearer "+apiKey)
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			last = err
			kinds = append(kinds, ToolReplyPlain)
			continue
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		_ = resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			last = fmt.Errorf("auto tool probe HTTP %d", resp.StatusCode)
			kinds = append(kinds, ToolReplyPlain)
			continue
		}
		kinds = append(kinds, ClassifyToolReply(body))
	}
	if AutoToolOK(kinds) {
		return "ok", last
	}
	return "unreliable", last
}

func Probe(baseURL string) bool {
	client := &http.Client{Timeout: 2 * time.Second}
	url := strings.TrimRight(baseURL, "/")
	if !strings.HasSuffix(url, "/v1") {
		url += "/v1"
	}
	resp, err := client.Get(url + "/models")
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode == 200 || resp.StatusCode == 401
}
