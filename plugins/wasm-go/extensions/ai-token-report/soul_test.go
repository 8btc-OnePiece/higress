package main

import "testing"

func TestSoulCompletedSingleImageOnly(t *testing.T) {
	const sku = "higgsfield-ai/soul/v2/standard-720p"
	for _, tc := range []struct {
		body, sku string
		want      bool
	}{
		{`{"request_id":"original","status":"completed","images":[{"url":"https://images.test/1.png"}]}`, sku, true},
		{`{"request_id":"original","status":"queued"}`, sku, false},
		{`{"request_id":"original","status":"failed","images":[{"url":"https://images.test/1.png"}]}`, sku, false},
		{`{"request_id":"original","status":"completed","images":[]}`, sku, false},
		{`{"request_id":"original","status":"completed","images":[{"url":"https://images.test/1.png"},{"url":"https://images.test/2.png"}]}`, sku, false},
		{`{"request_id":"original","status":"completed","images":[{"url":"https://images.test/1.png"}],"error":"failed"}`, sku, false},
		{`{"request_id":"original","status":"completed","images":[{"url":"https://images.test/1.png"}]}`, "gpt-image-2", false},
		{`{"request_id":"original","status":"completed","images":[{"url":"https://images.test/1.png"}]}`, "higgsfield-ai/soul/v2/standard-1080p", true},
	} {
		if got := soulImageComplete([]byte(tc.body), tc.sku); got != tc.want {
			t.Errorf("body=%s sku=%s got=%v want=%v", tc.body, tc.sku, got, tc.want)
		}
	}
}
