package vast

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRecoveryContract(t *testing.T) {
	for _, tc := range []struct {
		code  int
		body  string
		retry bool
	}{
		{409, `{"msg":"offer unavailable"}`, false},
		{404, `{"success":false,"error":"no_such_ask","msg":"ask gone"}`, true},
		{410, `{"success":false,"error":"no_such_ask"}`, true},
		{410, `{"success":false,"error":"no_such_ask","new_contract":77}`, false},
	} {
		t.Run(fmt.Sprint(tc.code, tc.body), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(tc.code); _, _ = fmt.Fprint(w, tc.body) }))
			defer srv.Close()
			_, err := New(srv.URL, "synthetic").CreateInstance(7, CreateRequest{})
			if IsCreateRetryable(err) != tc.retry {
				t.Fatalf("retry=%t err=%v", IsCreateRetryable(err), err)
			}
		})
	}
	for _, field := range []string{`"partial":true`, `"has_more":true`, `"next":"page2"`, `"total":2`, `"complete":false`, `"pagination":{"next_cursor":"x"}`, `"next_token":"eyJpZCI6MTIzfQ=="`, `"total_instances":42`} {
		if _, err := decodeInstances([]byte(`{"instances":[],`+field+`}`), false); err == nil {
			t.Errorf("accepted incomplete inventory %s", field)
		}
	}
	if _, err := decodeInstances([]byte(`{"success":true,"instances_found":1,"total_instances":1,"next_token":null,"instances":[{"id":55,"actual_status":"running"}]}`), false); err != nil {
		t.Errorf("rejected complete inventory: %v", err)
	}
	rows, err := decodeInstances([]byte(`{"instances":[{"id":55,"actual_status":null}]}`), false)
	if err != nil || len(rows) != 1 || rows[0].ActualStatus != "provisioning" {
		t.Errorf("null status: %v %v", rows, err)
	}
}
