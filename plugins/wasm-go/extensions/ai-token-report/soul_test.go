package main

import "testing"

// A field rename cannot enforce Soul's success contract. This comparison guards
// against replacing the adapter with a configuration that bills failed images.
func TestSoulCannotUseLegacyImageShapeWithoutStatusValidation(t *testing.T) {
	for _, tc := range []struct {
		body           string
		legacyBillable bool
	}{
		{
			`{"request_id":"original","status":"completed","images":[{"url":"https://images.test/1.png"}]}`,
			false,
		},
		{
			`{"request_id":"original","status":"failed","data":[{"url":"https://images.test/1.png"}]}`,
			true,
		},
		{
			`{"request_id":"original","status":"queued","data":[{"url":"https://images.test/1.png"}]}`,
			true,
		},
	} {
		result := resultJSON{}
		result.feed([]byte(tc.body))
		if result.billable() != tc.legacyBillable {
			t.Errorf("legacy contract changed: body=%s billable=%v", tc.body, result.billable())
		}
	}
}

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
