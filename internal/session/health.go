package session

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// The endpoint is the loopback end of the forwarded port. A redirect is not
// evidence of readiness and must never carry the session bearer token onward.
func endpointRequest(ctx context.Context, baseURL, apiKey, path string, payload any, timeout time.Duration) ([]byte, error) {
	if strings.TrimSpace(apiKey) == "" {
		return nil, fmt.Errorf("missing endpoint key")
	}
	url := strings.TrimRight(baseURL, "/")
	if !strings.HasSuffix(url, "/v1") {
		url += "/v1"
	}
	method := http.MethodGet
	var body io.Reader
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		method, body = http.MethodPost, bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, url+path, body)
	if err != nil {
		return nil, fmt.Errorf("invalid model endpoint: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := &http.Client{Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s HTTP %d", path, resp.StatusCode)
	}
	const limit = 2 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if len(data) > limit {
		return nil, fmt.Errorf("%s response too large", path)
	}
	return data, ctx.Err()
}

func WaitModelsOnceContext(ctx context.Context, baseURL, apiKey, model string) error {
	body, err := endpointRequest(ctx, baseURL, apiKey, "/models", nil, 8*time.Second)
	if err != nil {
		return err
	}
	var models struct {
		Data  []struct{ ID string } `json:"data"`
		Error any                   `json:"error"`
	}
	if err := json.Unmarshal(body, &models); err != nil || models.Error != nil {
		return fmt.Errorf("invalid /models response")
	}
	for _, m := range models.Data {
		if strings.TrimSpace(m.ID) != "" && (model == "" || m.ID == model) {
			return nil
		}
	}
	return fmt.Errorf("/models did not advertise expected model %q", model)
}

func WaitModelsOnce(baseURL, apiKey string) error {
	return WaitModelsOnceContext(context.Background(), baseURL, apiKey, "")
}

type assistantMessage struct {
	Role             string `json:"role"`
	Content          string `json:"content"`
	Reasoning        string `json:"reasoning"`
	ReasoningContent string `json:"reasoning_content"`
	ToolCalls        []struct {
		ID       string `json:"id"`
		Type     string `json:"type"`
		Function struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"function"`
	} `json:"tool_calls"`
}

func decodeAssistant(body []byte, model string) (*assistantMessage, error) {
	var response struct {
		Model   string `json:"model"`
		Error   any    `json:"error"`
		Choices []struct {
			Message *assistantMessage `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(body, &response); err != nil || response.Error != nil ||
		len(response.Choices) == 0 || response.Choices[0].Message == nil {
		return nil, fmt.Errorf("invalid chat completion")
	}
	if model != "" && response.Model != "" && response.Model != model {
		return nil, fmt.Errorf("completion returned a different model")
	}
	msg := response.Choices[0].Message
	if msg.Role != "" && msg.Role != "assistant" {
		return nil, fmt.Errorf("completion missing assistant reply")
	}
	return msg, nil
}

func ConfirmReady(baseURL, apiKey, model string) error {
	return ConfirmReadyContext(context.Background(), baseURL, apiKey, model)
}

func ConfirmReadyContext(ctx context.Context, baseURL, apiKey, model string) error {
	if strings.TrimSpace(model) == "" {
		return fmt.Errorf("missing model name")
	}
	if err := WaitModelsOnceContext(ctx, baseURL, apiKey, model); err != nil {
		return err
	}
	payload := map[string]any{
		"model":      model,
		"messages":   []map[string]string{{"role": "user", "content": "Reply with the word pong."}},
		"max_tokens": 64,
	}
	for _, budget := range []int{64, 512} {
		payload["max_tokens"] = budget
		body, err := endpointRequest(ctx, baseURL, apiKey, "/chat/completions", payload, 90*time.Second)
		if err != nil {
			return fmt.Errorf("completion: %w", err)
		}
		msg, err := decodeAssistant(body, model)
		if err != nil {
			return err
		}
		if strings.TrimSpace(msg.Content) != "" {
			return ctx.Err()
		}
		if strings.TrimSpace(msg.Reasoning+msg.ReasoningContent) == "" {
			break
		}
	}
	return fmt.Errorf("completion returned no assistant text")
}

type toolProbe struct {
	name, argument, value, prompt, description, choice string
}

var pingProbe = toolProbe{
	name: "ping", argument: "value", value: "hello", choice: "required",
	prompt:      "Call the ping tool with value hello. Do not answer in text.",
	description: "Return the given value",
}
var weatherProbe = toolProbe{
	name: "get_weather", argument: "city", value: "Paris", choice: "auto",
	prompt:      "What is the weather in Paris right now? Use the get_weather tool. Do not guess or answer in text.",
	description: "Return the current weather for a city",
}

func (p toolProbe) request(ctx context.Context, baseURL, apiKey, model string) (*assistantMessage, error) {
	payload := map[string]any{
		"model":    model,
		"messages": []map[string]string{{"role": "user", "content": p.prompt}},
		"tools": []map[string]any{{
			"type": "function",
			"function": map[string]any{
				"name": p.name, "description": p.description,
				"parameters": map[string]any{
					"type":       "object",
					"properties": map[string]any{p.argument: map[string]string{"type": "string"}},
					"required":   []string{p.argument},
				},
			},
		}},
		"tool_choice": p.choice,
		"max_tokens":  128,
	}
	body, err := endpointRequest(ctx, baseURL, apiKey, "/chat/completions", payload, 40*time.Second)
	if err != nil {
		return nil, err
	}
	return decodeAssistant(body, model)
}

func (p toolProbe) valid(msg *assistantMessage) bool {
	if len(msg.ToolCalls) != 1 {
		return false
	}
	call := msg.ToolCalls[0]
	if call.Type != "function" || strings.TrimSpace(call.ID) == "" || call.Function.Name != p.name {
		return false
	}
	var args map[string]string
	return json.Unmarshal([]byte(call.Function.Arguments), &args) == nil &&
		strings.EqualFold(strings.TrimSpace(args[p.argument]), p.value)
}

func ToolCallCheckContext(ctx context.Context, baseURL, apiKey, model string) error {
	msg, err := pingProbe.request(ctx, baseURL, apiKey, model)
	if err != nil {
		return fmt.Errorf("tool-call check: %w", err)
	}
	if !pingProbe.valid(msg) {
		return fmt.Errorf("tool-call check: expected a valid ping call")
	}
	return nil
}

const (
	ToolReplyProper      = "proper"
	ToolReplyTextWrapped = "text"
	ToolReplyPlain       = "plain"
)

func ClassifyToolReply(body []byte) string {
	msg, err := decodeAssistant(body, "")
	if err != nil {
		return ToolReplyPlain
	}
	return classifyWeatherReply(msg)
}

func classifyWeatherReply(msg *assistantMessage) string {
	if weatherProbe.valid(msg) {
		return ToolReplyProper
	}
	text := strings.ToLower(msg.Content + "\n" + msg.Reasoning + "\n" + msg.ReasoningContent)
	if strings.Contains(text, "<tool") || strings.Contains(text, "<function_call") || strings.Contains(text, "```xml") {
		return ToolReplyTextWrapped
	}
	return ToolReplyPlain
}

func AutoToolOK(kinds []string) bool {
	proper := 0
	for _, k := range kinds {
		if k == ToolReplyProper {
			proper++
		}
	}
	return proper*2 > len(kinds)
}

// A transport or protocol failure says nothing about a model's tool support.
func AutoToolProbeContext(ctx context.Context, baseURL, apiKey, model string, tries int) (string, error) {
	if tries <= 0 {
		tries = 3
	}
	kinds := make([]string, 0, tries)
	for i := 0; i < tries; i++ {
		msg, err := weatherProbe.request(ctx, baseURL, apiKey, model)
		if err != nil {
			return "unknown", err
		}
		kinds = append(kinds, classifyWeatherReply(msg))
	}
	if AutoToolOK(kinds) {
		return "ok", nil
	}
	return "unreliable", nil
}
