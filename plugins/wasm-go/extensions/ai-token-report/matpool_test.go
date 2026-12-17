package main

import "testing"

func TestHeaderReceipt(t *testing.T) {
	for _, tc := range []struct {
		headers [][2]string
		id      string
	}{
		{[][2]string{{"X-Oneapi-Request-Id", "abc_123-x"}}, "abc_123-x"},
		{[][2]string{{"x-oneapi-request-id", "r1"}, {"x-request-id", "gw"}}, "r1"},
		{[][2]string{{"x-request-id", "gw"}, {"task_id", "2026"}}, ""},
		{[][2]string{{"X-Oneapi-Request-Id", "1"}, {"x-oneapi-request-id", "2"}}, ""},
		{[][2]string{{"X-Oneapi-Request-Id", "bad,id"}}, ""},
	} {
		if got := receipt(tc.headers); got != tc.id {
			t.Fatal(got)
		}
	}
}
