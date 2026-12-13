package main

import (
	"fmt"
	"testing"
)

func TestApprovalRequiresExactLineAndAllowedNumericID(t *testing.T) {
	const line = "assure-approve repo=example/ikesu pr=3 base=abc head=def delta=123"
	pages := func(body string, id uint64) []byte {
		return fmt.Appendf(nil, `[[],[{"body":%q,"user":{"id":%d,"login":"reviewer"}}]]`, body, id)
	}
	for _, tc := range []struct {
		body     string
		id, want uint64
	}{
		{line, 7, 7}, {line, 8, 0}, {line + "\n", 7, 0}, {line + "4", 7, 0},
	} {
		_, got, err := approvedBy([]byte("7\n"), pages(tc.body, tc.id), line)
		if err != nil || got != tc.want {
			t.Fatalf("approvedBy body=%q id=%d: got %d, %v; want %d", tc.body, tc.id, got, err, tc.want)
		}
	}
}
