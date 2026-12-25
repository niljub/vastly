package session

import (
	"net/http"
	"net/http/httptest"
	"testing"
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
