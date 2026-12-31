package vast

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/niljub/vastly/internal/vasttest"
)

func TestSearchCreateDestroy(t *testing.T) {
	var destroyed bool
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v0/bundles/", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-key" {
			t.Errorf("missing auth")
		}
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "test-key") {
			t.Fatal("api key leaked into body")
		}
		_ = json.NewEncoder(w).Encode(SearchResponse{Offers: []Offer{
			{ID: 11, GPUName: "RTX 4090", GPURAM: 24576, DPHTotal: 0.35, DLPerf: 30, DiskSpace: 100, Rentable: true},
			{ID: 12, GPUName: "A100", GPURAM: 81920, DPHTotal: 1.10, DLPerf: 90, DiskSpace: 200, Rentable: true},
		}})
	})
	mux.HandleFunc("/api/v0/asks/11/", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(CreateResponse{Success: true, NewContract: 99})
	})
	mux.HandleFunc("/api/v0/instances/99/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			destroyed = true
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"instances": Instance{ID: 99, ActualStatus: "running", Label: "vastly-abcd", DPHTotal: 0.35, SSHHost: "ssh.example", SSHPort: 1234},
		})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	c := New(srv.URL, "test-key")
	offers, err := c.SearchOffers(Filter{MinVRAMMB: 20000, MaxPrice: 1.20, DiskGB: 32})
	if err != nil {
		t.Fatal(err)
	}
	if len(offers) != 2 {
		t.Fatalf("%d", len(offers))
	}
	id, err := c.CreateInstance(11, CreateRequest{Image: "img", Label: "vastly-abcd"})
	if err != nil || id != 99 {
		t.Fatalf("id=%d err=%v", id, err)
	}
	inst, err := c.GetInstance(99)
	if err != nil || inst.ActualStatus != "running" {
		t.Fatalf("%+v %v", inst, err)
	}
	if err := c.DestroyInstance(99); err != nil {
		t.Fatal(err)
	}
	if !destroyed {
		t.Fatal("destroy not called")
	}
}

func TestCreateHTTPErrorIncludesBodyNotKey(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v0/asks/64589501/", func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.Header.Get("Authorization"), "secret-key") == false {
			t.Fatal("missing auth")
		}
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"success":false,"error":"invalid_args","msg":"offer 64589501 is no longer available"}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	c := New(srv.URL, "secret-key")
	_, err := c.CreateInstance(64589501, CreateRequest{Image: "img", Label: "vastly-abcd"})
	if err == nil {
		t.Fatal("expected create error")
	}
	if !strings.Contains(err.Error(), "HTTP 400") || !strings.Contains(err.Error(), "no longer available") {
		t.Fatalf("error missing status/body: %v", err)
	}
	if strings.Contains(err.Error(), "secret-key") {
		t.Fatal("api key leaked in error")
	}
	if !IsCreateRetryable(err) || IsAuthError(err) {
		t.Fatalf("400 should be offer-retryable: %v", err)
	}
}

func TestListInstancesRejectsFailedEnvelope(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(strings.Replace(vasttest.EmptyInventory, "true", "false", 1)))
	}))
	defer srv.Close()
	_, err := New(srv.URL, "k").ListInstances()
	if err == nil {
		t.Fatal("success=false inventory must be unknown, not empty")
	}
}

func TestCreateRejectedResponseDoesNotReturnID(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"success":false,"new_contract":999,"msg":"rejected"}`))
	}))
	defer srv.Close()
	id, err := New(srv.URL, "k").CreateInstance(1, CreateRequest{Image: "img", Label: "vastly-abcd"})
	if err == nil || id != 0 {
		t.Fatalf("rejected create must not return an id, id=%d err=%v", id, err)
	}
}

func TestProviderErrorRedactsCanaryKey(t *testing.T) {
	const canary = "vast-canary-secret-key"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"msg":"bad key vast-canary-secret-key"}`))
	}))
	defer srv.Close()
	_, err := New(srv.URL, canary).CreateInstance(1, CreateRequest{Image: "img"})
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), canary) {
		t.Fatalf("canary leaked: %v", err)
	}
}

func TestCreateAuthErrorIsNotRetryable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"msg":"invalid api key secret-key"}`))
	}))
	defer srv.Close()
	c := New(srv.URL, "secret-key")
	_, err := c.CreateInstance(1, CreateRequest{Image: "img"})
	if err == nil {
		t.Fatal("expected auth error")
	}
	if !IsAuthError(err) || IsCreateRetryable(err) {
		t.Fatalf("auth error should not retry: %v", err)
	}
	if strings.Contains(err.Error(), "secret-key") {
		t.Fatal("api key leaked in auth error")
	}
	if !strings.Contains(err.Error(), "authentication failed") {
		t.Fatalf("%v", err)
	}
}
