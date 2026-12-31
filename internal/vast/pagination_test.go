package vast

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/niljub/vastly/internal/vasttest"
)

func row(id string) string {
	return `{"id":` + id + `,"label":"vastly-` + id + `","actual_status":"running"}`
}

func rows(ids ...string) string {
	for i, id := range ids {
		ids[i] = row(id)
	}
	return "[" + strings.Join(ids, ",") + "]"
}

func TestListInstancesReadsEveryPageOrFails(t *testing.T) {
	const cursor = "eyJ2YWx1ZXMiOiB7ImlkIjogMTIzfX0=" // documented form, needs escaping
	without := func(field string) string { return strings.Replace(vasttest.EmptyInventory, field, "x_"+field, 1) }
	for _, tc := range []struct {
		name  string
		pages map[string]string // by after_token
		want  int               // -1 means unknown
	}{
		{"observed empty account", map[string]string{"": vasttest.EmptyInventory}, 0},
		{"one page", map[string]string{"": vasttest.Page(rows("1", "2"), 2, "")}, 2},
		{"three pages", map[string]string{"": vasttest.Page(rows("1", "2"), 5, cursor), cursor: vasttest.Page(rows("3", "4"), 5, "b"), "b": vasttest.Page(rows("5"), 5, "")}, 5},
		{"duplicate on a page", map[string]string{"": vasttest.Page(rows("1", "1"), 2, "")}, -1},
		{"duplicate across pages", map[string]string{"": vasttest.Page(rows("1", "2"), 4, "a"), "a": vasttest.Page(rows("2", "3"), 4, "")}, -1},
		{"repeated cursor", map[string]string{"": vasttest.Page(rows("1"), 9, "a"), "a": vasttest.Page(rows("2"), 9, "a")}, -1},
		{"cursor cycle", map[string]string{"": vasttest.Page(rows("1"), 9, "a"), "a": vasttest.Page(rows("2"), 9, "b"), "b": vasttest.Page(rows("3"), 9, "a")}, -1},
		{"empty page with a cursor", map[string]string{"": vasttest.Page("[]", 1, "a"), "a": vasttest.Page(rows("1"), 1, "")}, -1},
		{"cursor after the last instance", map[string]string{"": vasttest.Page(rows("1"), 1, "a"), "a": vasttest.Page("[]", 1, "")}, -1},
		{"fewer than total", map[string]string{"": vasttest.Page(rows("1"), 2, "")}, -1},
		{"more than total", map[string]string{"": vasttest.Page(rows("1", "2"), 1, "")}, -1},
		{"total changes between pages", map[string]string{"": vasttest.Page(rows("1"), 3, "a"), "a": vasttest.Page(rows("2"), 2, "")}, -1},
		{"page count mismatch", map[string]string{"": strings.Replace(vasttest.Page(rows("1"), 1, ""), `"instances_found": 1`, `"instances_found": 2`, 1)}, -1},
		{"empty cursor", map[string]string{"": strings.Replace(vasttest.EmptyInventory, `"next_token": null`, `"next_token": ""`, 1)}, -1},
		{"numeric cursor", map[string]string{"": strings.Replace(vasttest.EmptyInventory, `"next_token": null`, `"next_token": 7`, 1)}, -1},
		{"no success", map[string]string{"": without("success")}, -1},
		{"no total", map[string]string{"": without("total_instances")}, -1},
		{"no page count", map[string]string{"": without("instances_found")}, -1},
		{"no cursor field", map[string]string{"": without("next_token")}, -1},
		{"no instances", map[string]string{"": strings.Replace(vasttest.EmptyInventory, `"instances": []`, `"rows": []`, 1)}, -1},
		{"v0 shape", map[string]string{"": `{"instances_found": 0, "instances": []}`}, -1},
		{"second page fails", map[string]string{"": vasttest.Page(rows("1"), 2, "a")}, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requests := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if requests++; r.URL.Path != "/api/v1/instances/" || requests > 5 {
					t.Errorf("request %d: %s", requests, r.URL)
				}
				page, ok := tc.pages[r.URL.Query().Get("after_token")]
				if !ok {
					w.WriteHeader(http.StatusTooManyRequests)
					return
				}
				_, _ = io.WriteString(w, page)
			}))
			defer srv.Close()
			got, err := New(srv.URL, "fixture-key").ListInstances()
			if tc.want < 0 {
				if err == nil || got != nil {
					t.Fatalf("accepted %+v", got)
				}
				return
			}
			if err != nil || len(got) != tc.want {
				t.Fatalf("got %+v, %v", got, err)
			}
		})
	}
}

// Even with new rows and a matching total, a reused cursor is not trustworthy.
func TestListInstancesRejectsReusedCursor(t *testing.T) {
	pages := []string{vasttest.Page(rows("1"), 3, "a"), vasttest.Page(rows("2"), 3, "a"), vasttest.Page(rows("3"), 3, "")}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, pages[0])
		pages = pages[1:]
	}))
	defer srv.Close()
	if got, err := New(srv.URL, "fixture-key").ListInstances(); !errors.Is(err, ErrInventory) || got != nil {
		t.Fatalf("accepted %+v, %v", got, err)
	}
}

// The status codes and bodies were observed for a bad and for a missing key.
func TestAuthFailuresAreNeverAbsence(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
	}{{404, vasttest.InvalidKey}, {403, vasttest.LoginRequired}, {401, vasttest.LoginRequired}} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(tc.status)
			_, _ = io.WriteString(w, tc.body)
		}))
		defer srv.Close()
		c := New(srv.URL, "fixture-key")
		_, listErr := c.ListInstances()
		_, detailErr := c.GetInstance(55)
		_, createErr := c.CreateInstance(7, CreateRequest{})
		for call, err := range map[string]error{"list": listErr, "detail": detailErr, "delete": c.DestroyInstance(55), "create": createErr} {
			if !IsAuthError(err) || IsGone(err) || errors.Is(err, ErrNoInstance) || IsCreateRetryable(err) {
				t.Errorf("%d %s: %v", tc.status, call, err)
			}
		}
	}
	if IsAuthError(&HTTPError{Status: 502, Code: "auth_error"}) {
		t.Error("a server error proves nothing about the key")
	}
}

func TestOnlyExplicitNullMeansNoInstance(t *testing.T) {
	for body, want := range map[string]bool{
		vasttest.NoInstance:                    true,
		`{"instances": []}`:                    false,
		`{}`:                                   false,
		`null`:                                 false,
		`{"instances": null`:                   false,
		`{"success":false,"instances":null}`:   false,
		`{"error":"oops","instances":null}`:    false,
		`{"instances": {"id":55}}`:             false,
		`{"instances": {"actual_status":"x"}}`: false,
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) }))
		defer srv.Close()
		if _, err := New(srv.URL, "fixture-key").GetInstance(55); err == nil || errors.Is(err, ErrNoInstance) != want {
			t.Errorf("%s: %v", body, err)
		}
	}
}
