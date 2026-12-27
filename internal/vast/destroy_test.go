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
	if err := c.DestroyInstance(42); err == nil || !IsGone(err) {
		t.Fatalf("404 should be reported as gone for verification: %v", err)
	}
	if !IsGone(fmtError("vast.ai HTTP 404")) {
		t.Fatal("IsGone")
	}
	// Vast also answers an invalid key with 404.
	if IsGone(&HTTPError{Status: http.StatusNotFound, Code: "auth_error", Msg: "Invalid user key"}) {
		t.Fatal("authentication failure counted as gone")
	}
}

func TestDestroyFailureEnvelope(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"success":false,"error":"unavailable","msg":"try later"}`))
	}))
	defer srv.Close()
	c := New(srv.URL, "k")
	if err := c.DestroyInstance(42); err == nil {
		t.Fatal("200 failure envelope must not count as destroyed")
	}
}

func TestListInstancesRejectsMalformed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	c := New(srv.URL, "k")
	if _, err := c.ListInstances(); err == nil {
		t.Fatal("missing instances list must fail")
	}
}

type fmtError string

func (e fmtError) Error() string { return string(e) }
