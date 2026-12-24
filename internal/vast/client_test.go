package vast

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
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
	offers, err := c.SearchOffers(Filter{MinVRAMMB: 20000, MaxPrice: 1.20, DiskGB: 32}, false)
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
