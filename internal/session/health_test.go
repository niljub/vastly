package session

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestEmptyModelsAndFailedCompletionAreNotReady(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			_, _ = w.Write([]byte(`{"data":[]}`))
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	if err := ConfirmReady(srv.URL+"/v1", "vk-test", "m"); err == nil {
		t.Fatal("empty models and failed completion must not be ready")
	}
}

func TestConfirmReadyRequiresAuthenticatedCompletion(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer vk-test" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/v1/models" {
			_, _ = w.Write([]byte(`{"data":[{"id":"m"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"pong"}}]}`))
	}))
	defer srv.Close()
	if err := ConfirmReady(srv.URL+"/v1", "vk-test", "m"); err != nil {
		t.Fatal(err)
	}
}

func TestClassifyToolReply(t *testing.T) {
	proper := []byte(`{"choices":[{"message":{"content":null,"tool_calls":[{"id":"1","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"Paris\"}"}}]}}]}`)
	if got := ClassifyToolReply(proper); got != ToolReplyProper {
		t.Fatalf("proper: %s", got)
	}
	xml := []byte("{\"choices\":[{\"message\":{\"content\":\"```xml\\n<tool>{\\\"name\\\":\\\"get_weather\\\"}</tool>\\n```\",\"tool_calls\":null}}]}")
	if got := ClassifyToolReply(xml); got != ToolReplyTextWrapped {
		t.Fatalf("xml text: %s", got)
	}
	fn := []byte(`{"choices":[{"message":{"content":"<function_call>{\"name\":\"get_weather\"}</function_call>","tool_calls":null}}]}`)
	if got := ClassifyToolReply(fn); got != ToolReplyTextWrapped {
		t.Fatalf("function_call text: %s", got)
	}
	plain := []byte(`{"choices":[{"message":{"content":"It is sunny in Paris.","tool_calls":null}}]}`)
	if got := ClassifyToolReply(plain); got != ToolReplyPlain {
		t.Fatalf("plain: %s", got)
	}
}

func TestAutoToolOK(t *testing.T) {
	if !AutoToolOK([]string{ToolReplyProper, ToolReplyProper, ToolReplyProper}) {
		t.Fatal("all proper should be ok")
	}
	if !AutoToolOK([]string{ToolReplyProper, ToolReplyProper, ToolReplyTextWrapped}) {
		t.Fatal("most proper should be ok")
	}
	if AutoToolOK([]string{ToolReplyProper, ToolReplyTextWrapped, ToolReplyPlain}) {
		t.Fatal("minority proper should be unreliable")
	}
	if AutoToolOK([]string{ToolReplyTextWrapped, ToolReplyTextWrapped, ToolReplyTextWrapped}) {
		t.Fatal("text-wrapped should be unreliable")
	}
}

func TestConfirmReadyRejectsInvalidResponses(t *testing.T) {
	const list = `{"data":[{"id":"expected"}]}`
	const good = `{"choices":[{"message":{"role":"assistant","content":"pong"}}]}`
	for _, tc := range []struct {
		name, models, response string
		status                 int
	}{
		{"wrong-model", `{"data":[{"id":"other"}]}`, good, 200},
		{"null-model", `{"data":[null]}`, good, 200},
		{"completion-failed", list, good, 503},
		{"malformed-json", list, `{"choices":`, 200},
		{"null-choice", list, `{"choices":[null]}`, 200},
		{"empty-message", list, `{"choices":[{"message":{}}]}`, 200},
		{"wrong-role", list, `{"choices":[{"message":{"role":"user","content":"pong"}}]}`, 200},
		{"wrong-returned-model", list, `{"model":"other","choices":[{"message":{"content":"pong"}}]}`, 200},
		{"error-envelope", list, `{"error":"unavailable","choices":[{"message":{"content":"pong"}}]}`, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v1/models" {
					io.WriteString(w, tc.models)
					return
				}
				if tc.models != list {
					t.Error("completion requested without expected model")
				}
				var req struct{ Model string }
				if json.NewDecoder(r.Body).Decode(&req) != nil || req.Model != "expected" {
					t.Error("incorrect request model")
				}
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.response)
			}))
			defer srv.Close()
			if err := ConfirmReady(srv.URL, "test", "expected"); err == nil {
				t.Fatal("published invalid endpoint")
			}
		})
	}
}

func TestToolProbeValidation(t *testing.T) {
	for _, tc := range []struct {
		name, reply, want string
		status            int
	}{
		{"wrong-function", `{"choices":[{"message":{"tool_calls":[{"id":"1","type":"function","function":{"name":"ping","arguments":"{\"city\":\"Paris\"}"}}]}}]}`, "unreliable", 200},
		{"wrong-arguments", `{"choices":[{"message":{"tool_calls":[{"id":"1","type":"function","function":{"name":"get_weather","arguments":"invalid"}}]}}]}`, "unreliable", 200},
		{"empty-call", `{"choices":[{"message":{"tool_calls":[{}]}}]}`, "unreliable", 200},
		{"unavailable", "", "unknown", 503},
		{"invalid-response", `{"choices":[null]}`, "unknown", 200},
		{"correct", `{"choices":[{"message":{"tool_calls":[{"id":"1","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"Paris\"}"}}]}}]}`, "ok", 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.reply)
			}))
			defer srv.Close()
			status, err := AutoToolProbeContext(t.Context(), srv.URL, "test", "expected", 1)
			if status != tc.want || (err != nil) != (tc.want == "unknown") {
				t.Fatalf("status %q (%v)", status, err)
			}
			if err := ToolCallCheckContext(t.Context(), srv.URL, "test", "expected"); err == nil {
				t.Fatal("accepted incorrect forced tool reply")
			}
		})
	}
}

func TestCompletionHonorsCancellation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			io.WriteString(w, `{"data":[{"id":"expected"}]}`)
			return
		}
		cancel()
		<-ctx.Done()
	}))
	defer srv.Close()
	if err := ConfirmReadyContext(ctx, srv.URL, "test", "expected"); !errors.Is(err, context.Canceled) {
		t.Fatalf("want canceled completion, got %v", err)
	}
}

func TestReasoningWarmupNeedsFinalAnswer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			_, _ = io.WriteString(w, `{"data":[{"id":"m"}]}`)
			return
		}
		var req struct {
			Budget int `json:"max_tokens"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Budget < 512 {
			_, _ = io.WriteString(w, `{"choices":[{"finish_reason":"length","message":{"reasoning_content":"thinking","content":""}}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"choices":[{"finish_reason":"stop","message":{"content":"pong"}}]}`)
	}))
	defer srv.Close()
	if err := ConfirmReady(srv.URL, "synthetic", "m"); err != nil {
		t.Fatal(err)
	}
}
