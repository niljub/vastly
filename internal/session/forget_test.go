package session

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/niljub/vastly/internal/envfile"
	"github.com/niljub/vastly/internal/vast"
	"github.com/niljub/vastly/internal/vasttest"
)

func TestForgetNeedsAbsenceAndTypedConfirmation(t *testing.T) {
	const other = `{"id":9,"label":"mine","actual_status":"running"}`
	const answer = "forget vastly-old\n"
	for _, tc := range []struct {
		name, input, list, detail string
		status                    int // of the list
		id                        int64
		otherKey, busy, ok        bool
	}{
		{name: "confirmed", input: answer, id: 55, ok: true},
		{name: "no ID", input: answer, ok: true},
		{name: "another API key", input: answer, id: 55, otherKey: true, ok: true},
		{name: "plain yes", input: "yes\n", id: 55},
		{name: "wrong label", input: "forget vastly-new\n", id: 55},
		{name: "no answer", id: 55},
		{name: "still listed", input: answer, id: 55, list: `[{"id":55,"label":"vastly-old","actual_status":"exited"}]`},
		{name: "listed by label", input: answer, list: `[{"id":56,"label":"vastly-old","actual_status":null}]`},
		{name: "listed by ID", input: answer, id: 55, list: `[{"id":55,"label":"renamed","actual_status":"running"}]`},
		{name: "detail still returns it", input: answer, id: 55, detail: `{"instances":{"id":55,"label":"vastly-old","actual_status":"running"}}`},
		{name: "detail unknown", input: answer, id: 55, detail: `{}`},
		{name: "invalid key", input: answer, id: 55, status: 404},
		{name: "active session", input: answer, id: 55, busy: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("VASTLY_CONFIG_DIR", dir)
			mux := http.NewServeMux()
			handleInstances(mux, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Errorf("sent %s %s", r.Method, r.URL)
				}
				switch {
				case tc.status != 0:
					w.WriteHeader(tc.status)
					_, _ = io.WriteString(w, vasttest.InvalidKey)
				case r.URL.Path != "/api/v1/instances/" && tc.detail != "":
					_, _ = io.WriteString(w, tc.detail)
				case r.URL.Path != "/api/v1/instances/":
					_, _ = io.WriteString(w, vasttest.NoInstance)
				case tc.list != "":
					_, _ = io.WriteString(w, vasttest.Inventory(tc.list))
				default:
					_, _ = io.WriteString(w, vasttest.Inventory("["+other+"]"))
				}
			})
			srv := serializedProvider(mux)
			defer srv.Close()
			var out bytes.Buffer
			rt := &Runtime{Vast: vast.New(srv.URL, "fixture-key"), Stdin: strings.NewReader(tc.input), Stdout: &out, Stderr: &out}
			env := filepath.Join(dir, ".env")
			st := &State{InstanceID: tc.id, Label: "vastly-old", Account: rt.account(), EnvPath: env, BaseURL: "http://127.0.0.1:9/v1", APIKey: "vk-old", Model: "m"}
			if tc.otherKey {
				st.Account = (&Runtime{Vast: vast.New(srv.URL, "old-key")}).account()
			}
			if err := Save(st); err != nil {
				t.Fatal(err)
			}
			if err := envfile.WriteOwned(env, st.endpoint()); err != nil {
				t.Fatal(err)
			}
			if tc.busy {
				release, err := acquire("session", "up")
				if err != nil {
					t.Fatal(err)
				}
				defer release()
			}
			err := rt.Forget()
			left, loadErr := Load()
			data, _ := os.ReadFile(env)
			if loadErr != nil || (err == nil) != tc.ok || (left == nil) != tc.ok || strings.Contains(string(data), "vk-old") == tc.ok {
				t.Fatalf("err=%v lease=%+v (%v) env=%q", err, left, loadErr, data)
			}
			if tc.ok {
				for _, want := range []string{"vastly-old", "mine", "does not destroy", "billing continues"} {
					if !strings.Contains(out.String(), want) {
						t.Errorf("missing %q:\n%s", want, out.String())
					}
				}
				if strings.Contains(out.String(), "different API key") != tc.otherKey {
					t.Errorf("key warning:\n%s", out.String())
				}
			}
		})
	}
	t.Run("nothing recorded", func(t *testing.T) {
		t.Setenv("VASTLY_CONFIG_DIR", t.TempDir())
		if err := (&Runtime{Vast: vast.New("http://127.0.0.1:1", "k")}).Forget(); err == nil {
			t.Fatal("forgot nothing successfully")
		}
	})
}
