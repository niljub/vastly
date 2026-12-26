package vast

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestInvalidInventoryCannotProveAbsence(t *testing.T) {
	const item = `{"id":55,"label":"vastly-a","actual_status":"running"}`
	for _, tc := range []struct{ name, reply string }{
		{"null row", `{"instances":[null]}`},
		{"missing id", `{"instances":[{"actual_status":"running"}]}`},
		{"zero id", `{"instances":[{"id":0,"actual_status":"destroyed"}]}`},
		{"negative id", `{"instances":[{"id":-1,"actual_status":"destroyed"}]}`},
		{"string id", `{"instances":[{"id":"55","actual_status":"running"}]}`},
		{"numeric status", `{"instances":[{"id":55,"actual_status":1}]}`},
		{"null status without id", `{"instances":[{"actual_status":null}]}`},
		{"duplicate null status", `{"instances":[{"id":55,"actual_status":null},{"id":55,"actual_status":null}]}`},
		{"duplicate id", `{"instances":[` + item + "," + item + `]}`},
		{"duplicate conflicting status", `{"instances":[` + item + `,{"id":55,"actual_status":"destroyed"}]}`},
		{"empty with error", `{"error":"inventory unavailable","instances":[]}`},
		{"contradictory envelope", `{"success":true,"error":{"message":"inventory unavailable"},"instances":[]}`},
		{"null success", `{"success":null,"instances":[]}`},
		{"mixed valid and null", `{"instances":[` + item + `,null]}`},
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

// Vast documents null as "Instance is being provisioned". A row without a
// usable status is present and billable, so it must stay visible to cleanup.
func TestInstanceWithoutStatusIsProvisioning(t *testing.T) {
	for _, row := range []string{`{"id":55,"actual_status":null}`, `{"id":55}`, `{"id":55,"actual_status":"   "}`} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v0/instances/" {
				fmt.Fprintf(w, `{"instances":[%s]}`, row)
				return
			}
			fmt.Fprintf(w, `{"instances":%s}`, row)
		}))
		defer srv.Close()
		c := New(srv.URL, "fixture-key")
		rows, err := c.ListInstances()
		if err != nil || len(rows) != 1 || rows[0].ID != 55 || rows[0].ActualStatus != "provisioning" {
			t.Fatalf("list %s: %+v, %v", row, rows, err)
		}
		inst, err := c.GetInstance(55)
		if err != nil || inst.ID != 55 || inst.ActualStatus != "provisioning" {
			t.Fatalf("detail %s: %+v, %v", row, inst, err)
		}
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
