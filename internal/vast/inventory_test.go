package vast

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/niljub/vastly/internal/vasttest"
)

func TestInvalidInventoryCannotProveAbsence(t *testing.T) {
	const item = `{"id":55,"label":"vastly-a","actual_status":"running"}`
	for _, tc := range []struct{ name, reply string }{
		{"null row", vasttest.Inventory(`[null]`)},
		{"missing id", vasttest.Inventory(`[{"actual_status":"running"}]`)},
		{"zero id", vasttest.Inventory(`[{"id":0,"actual_status":"destroyed"}]`)},
		{"negative id", vasttest.Inventory(`[{"id":-1,"actual_status":"destroyed"}]`)},
		{"string id", vasttest.Inventory(`[{"id":"55","actual_status":"running"}]`)},
		{"missing status", vasttest.Inventory(`[{"id":55}]`)},
		{"blank status", vasttest.Inventory(`[{"id":55,"actual_status":"   "}]`)},
		{"duplicate id", vasttest.Inventory(`[` + item + "," + item + `]`)},
		{"duplicate conflicting status", vasttest.Inventory(`[` + item + `,{"id":55,"actual_status":"destroyed"}]`)},
		{"empty with error", strings.Replace(vasttest.EmptyInventory, "{", `{"error":"inventory unavailable",`, 1)},
		{"contradictory envelope", strings.Replace(vasttest.EmptyInventory, "{", `{"error":{"message":"inventory unavailable"},`, 1)},
		{"null success", strings.Replace(vasttest.EmptyInventory, "true", "null", 1)},
		{"mixed valid and null", vasttest.Inventory(`[` + item + `,null]`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(tc.reply))
			}))
			defer srv.Close()
			rows, err := New(srv.URL, "fixture-key").ListInstances()
			if !errors.Is(err, ErrInventory) || rows != nil {
				t.Fatalf("expected unknown inventory, got %+v, %v", rows, err)
			}
		})
	}
}

func TestDetailRequiresExactlyOneExpectedInstance(t *testing.T) {
	const right = `{"id":55,"label":"vastly-a","actual_status":"running"}`
	const wrong = `{"id":56,"label":"vastly-b","actual_status":"running"}`
	for _, tc := range []struct {
		name, body string
		valid      bool
	}{
		{"object", right, true}, {"array", "[" + right + "]", true},
		{"missing id", `{"actual_status":"running"}`, false},
		{"wrong object", wrong, false}, {"wrong array", "[" + wrong + "]", false},
		{"multiple rows", "[" + right + "," + wrong + "]", false},
		{"empty list", "[]", false}, {"null", "null", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/v0/instances/55/" {
					t.Errorf("unexpected detail request %s", r.URL.Path)
				}
				fmt.Fprintf(w, `{"success":true,"instances":%s}`, tc.body)
			}))
			defer srv.Close()
			got, err := New(srv.URL, "fixture-key").GetInstance(55)
			if tc.valid {
				if err != nil || got == nil || got.ID != 55 || got.Label != "vastly-a" {
					t.Fatalf("valid detail rejected: %+v, %v", got, err)
				}
			} else if got != nil || !errors.Is(err, ErrInventory) {
				t.Fatalf("unexpected detail accepted: %+v, %v", got, err)
			}
		})
	}
}

func TestProviderDiagnosticsSuppressSyntheticSecrets(t *testing.T) {
	const account = "synthetic-account-key"
	const endpoint = "synthetic-session-key"
	const hub = "synthetic-hub-key"
	const openai = "synthetic-client-key"
	t.Setenv("HF_TOKEN", hub)
	t.Setenv("OPENAI_API_KEY", openai)
	secrets := []string{account, endpoint, hub, openai}
	for _, tc := range []string{"HTTP error", "raw diagnostic", "rejected create", "ambiguous create", "rejected delete"} {
		t.Run(tc, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				msg := "provider diagnostic " + strings.Join(secrets, " ")
				switch tc {
				case "raw diagnostic":
					w.WriteHeader(http.StatusBadGateway)
					_, _ = w.Write([]byte("raw body should stay private " + msg))
					return
				case "HTTP error":
					w.WriteHeader(http.StatusBadRequest)
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"success": tc == "ambiguous create", "msg": msg})
			}))
			defer srv.Close()
			client := New(srv.URL, account).WithContext(t.Context(), endpoint)
			var err error
			if tc == "rejected delete" {
				err = client.DestroyInstance(55)
			} else {
				_, err = client.CreateInstance(7, CreateRequest{})
			}
			if err == nil {
				t.Fatal("expected a diagnostic")
			}
			for _, value := range secrets {
				if strings.Contains(err.Error(), value) {
					t.Fatal("secret echoed in diagnostic")
				}
			}
			if tc == "raw diagnostic" {
				if strings.Contains(err.Error(), "raw body should stay private") {
					t.Fatal("raw provider body echoed")
				}
			} else if !strings.Contains(err.Error(), "provider diagnostic") {
				t.Fatal("discarded useful nonsecret error context")
			}
		})
	}
}
