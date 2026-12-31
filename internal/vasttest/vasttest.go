// Package vasttest holds Vast API replies for tests. The constants are exact
// bodies observed on 2026-12-27 with read-only requests:
// https://github.com/niljub/vastly/pull/22#issuecomment-8124334110
package vasttest

import (
	"encoding/json"
	"fmt"
)

const (
	// NoInstance is the 200 detail reply for destroyed and unknown IDs.
	NoInstance = `{"instances": null}`
	// EmptyInventory is the 200 reply of the v1 list on an empty account.
	EmptyInventory = `{"success": true, "total_instances": 0, "label_counts": {}, "instances_found": 0, "instances": [], "next_token": null}`
	// InvalidKey is the 404 reply of the list and detail calls to a bad key.
	InvalidKey = `{"success":false,"error":"auth_error","msg":"Invalid user key"}`
	// LoginRequired is the 403 reply to a request without a key.
	LoginRequired = `{"success":false,"error":"auth_error","msg":"This action requires login."}`
)

// Inventory is a complete single-page v1 list. Rows is a slice of instances or
// a JSON array in a string, which may hold invalid rows.
func Inventory(rows any) string {
	page, n := encode(rows)
	return Page(page, n, "")
}

// Page is one v1 page. An empty cursor marks the last one.
func Page(rows any, total int, next string) string {
	page, n := encode(rows)
	cursor := "null"
	if next != "" {
		cursor = fmt.Sprintf("%q", next)
	}
	return fmt.Sprintf(`{"success": true, "total_instances": %d, "instances_found": %d, "instances": %s, "next_token": %s}`, total, n, page, cursor)
}

func encode(rows any) (string, int) {
	text, ok := rows.(string)
	if !ok {
		b, err := json.Marshal(rows)
		if err != nil {
			panic(err)
		}
		text = string(b)
	}
	var list []json.RawMessage
	if err := json.Unmarshal([]byte(text), &list); err != nil {
		panic(err)
	}
	if list == nil { // nil slice
		text = "[]"
	}
	return text, len(list)
}
