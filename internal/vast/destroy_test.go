package vast

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDestroy404IsGone(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"not_found","msg":"Instance not found"}`))
	}))
	defer srv.Close()
	c := New(srv.URL, "k")
	if err := c.DestroyInstance(42); err != nil {
		t.Fatalf("404 should be treated as gone: %v", err)
	}
	if !IsGone(fmtError("vast.ai HTTP 404")) {
		t.Fatal("IsGone")
	}
}

type fmtError string

func (e fmtError) Error() string { return string(e) }
