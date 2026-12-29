package main

import (
	"strings"

	"github.com/higress-group/wasm-go/pkg/wrapper"
	"github.com/tidwall/gjson"
)

// Only the dedicated Soul price SKU opts into its non-OpenAI response shape.
// Creation acknowledgements, failures and unsupported batch results never bill.
func soulPriceSKU(sku string) bool {
	return sku == "higgsfield-ai/soul/v2/standard-720p" || sku == "higgsfield-ai/soul/v2/standard-1080p"
}

func soulMatchesRequest(body []byte, expected string) bool {
	return expected != "" && expected != "creation-receipt-not-billable" && gjson.GetBytes(body, "request_id").String() == expected
}

func soulImageComplete(body []byte, sku string) bool {
	if !soulPriceSKU(sku) {
		return false
	}
	if !gjson.ValidBytes(body) {
		return false
	}
	root := gjson.ParseBytes(body)
	images := root.Get("images")
	return root.IsObject() && root.Get("status").String() == "completed" &&
		!root.Get("error").Exists() && root.Get("request_id").Type == gjson.String && root.Get("request_id").String() != "" &&
		images.IsArray() && len(images.Array()) == 1 && images.Array()[0].Get("url").Type == gjson.String &&
		strings.HasPrefix(images.Array()[0].Get("url").String(), "https://")
}

// The wrapper calls this for chunked JSON too; this is not an upstream SSE capability.
func observeSoulResultChunk(ctx wrapper.HttpContext, data []byte, endOfStream bool, sku string) {
	body := append(ctx.GetByteSliceContext("soulResultBody", nil), data...)
	if len(body) <= 65536 {
		ctx.SetContext("soulResultBody", body)
	} else {
		ctx.SetContext("soulResultOversize", true)
		ctx.SetContext("soulResultBody", nil)
	}
	if !endOfStream {
		return
	}
	complete := !ctx.GetBoolContext("soulResultOversize", false) && soulImageComplete(body, sku) &&
		soulMatchesRequest(body, ctx.GetStringContext("soulExpectedRequestID", ""))
	if complete {
		ctx.SetContext(CtxKeyTotalToken, uint64(0))
	}
	ctx.SetContext("teamHasBillableResult", complete)
	ctx.SetContext("soulResultBody", nil)
}
