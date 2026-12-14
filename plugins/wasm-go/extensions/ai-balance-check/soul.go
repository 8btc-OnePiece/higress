package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"github.com/higress-group/proxy-wasm-go-sdk/proxywasm"
	"github.com/tidwall/gjson"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var soulStatusPath = regexp.MustCompile("^/(?:higgsfield-ai/)?requests/([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})/status$")

// The existing image worker signs each exact request; public callers cannot select a SKU or substitute an original UUID.
func verifySoulRequest(config *BalanceCheckConfig, body []byte) bool {
	get := func(name string) string { v, _ := proxywasm.GetHttpRequestHeader(name); return v }
	proof, resolution := get("X-Wujie-Soul-Proof"), get("X-Wujie-Soul-Resolution")
	_ = proxywasm.RemoveHttpRequestHeader("X-Wujie-Soul-Proof")
	_ = proxywasm.RemoveHttpRequestHeader("X-Wujie-Soul-Resolution")
	// Generic request-id headers are rewritten on provider routes. The worker
	// signs this Soul-specific business ID, so billing can keep the original ID.
	id, team, key, method, path := get("X-Wujie-Soul-Request-Id"), get(teamUUIDHeader), get(OriginalAPIKey), get(":method"), get(":path")
	if !validFallbackRequestID(id) || !strings.HasPrefix(id, "wjat-") || !canonicalTeamUUID.MatchString(team) || key == "" || (resolution != "720p" && resolution != "1080p") {
		return false
	}
	timestamp, encoded, ok := strings.Cut(proof, ".")
	issued, err := strconv.ParseInt(timestamp, 10, 64)
	now := time.Now().Unix()
	if !ok || err != nil || issued > now+60 || issued < now-60 {
		return false
	}
	expectedID := "creation-receipt-not-billable"
	if method == http.MethodPost {
		if path != "/higgsfield-ai/soul/v2/standard" || len(body) > 65536 || !gjson.ValidBytes(body) {
			return false
		}
		input := gjson.ParseBytes(body)
		if !input.IsObject() || input.Get("resolution").String() != resolution || input.Get("batch_size").Int() != 1 {
			return false
		}
	} else if method == http.MethodGet {
		match := soulStatusPath.FindStringSubmatch(path)
		if match == nil {
			return false
		}
		expectedID = match[1]
	} else {
		return false
	}
	// Ingress may already have rewritten the prefix. Sign the canonical public path.
	signedPath := path
	if strings.HasPrefix(path, "/requests/") {
		signedPath = "/higgsfield-ai" + path
	}
	keyHash, bodyHash := sha256.Sum256([]byte(key)), sha256.Sum256(body)
	payload := strings.Join([]string{"soul-v1", timestamp, id, team, hex.EncodeToString(keyHash[:]), method, signedPath, resolution, hex.EncodeToString(bodyHash[:])}, "\n")
	mac := hmac.New(sha256.New, []byte(config.soulSigningKey))
	mac.Write([]byte(payload))
	actual, err := hex.DecodeString(encoded)
	if err != nil || !hmac.Equal(actual, mac.Sum(nil)) {
		return false
	}
	if proxywasm.SetProperty([]string{"wasm.requestId"}, []byte(id)) != nil {
		return false
	}
	if proxywasm.SetProperty([]string{"wasm.soulBusinessRequestID"}, []byte(id)) != nil {
		return false
	}
	if proxywasm.RemoveHttpRequestHeader("X-Wujie-Soul-Request-Id") != nil {
		return false
	}
	config.teamImageBillingModel = "higgsfield-ai/soul/v2/standard-" + resolution
	return proxywasm.SetProperty([]string{"wasm.soulExpectedRequestID"}, []byte(expectedID)) == nil
}
