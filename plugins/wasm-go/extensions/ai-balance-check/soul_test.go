package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"github.com/higress-group/proxy-wasm-go-sdk/proxywasm"
	"github.com/higress-group/proxy-wasm-go-sdk/proxywasm/types"
	"github.com/higress-group/wasm-go/pkg/test"
	"github.com/stretchr/testify/require"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestSoulSignedWorkerRequest(t *testing.T) {
	const secret = "soul-fixture-signing-key-32-characters"
	const team = "3493d4d9-d20b-49db-809d-88586f950fc7"
	const uuid = "892b2420-ddf0-4fee-97f9-2f1e9963334e"
	const body = `{"resolution":"1080p","batch_size":1}`
	for _, tc := range []struct {
		name, method, path, body, resolution, request, team, key string
		valid                                                    bool
	}{
		{"create", "POST", "/higgsfield-ai/soul/v2/standard", body, "1080p", "wjat-original", team, "fixture", true},
		{"status", "GET", "/higgsfield-ai/requests/" + uuid + "/status", "", "1080p", "wjat-original", team, "fixture", true},
		{"gateway rewrites generic ID", "GET", "/higgsfield-ai/requests/" + uuid + "/status", "", "1080p", "gateway-generated", team, "fixture", true},
		{"rewritten status", "GET", "/requests/" + uuid + "/status", "", "1080p", "wjat-original", team, "fixture", true},
		{"changed resolution", "GET", "/higgsfield-ai/requests/" + uuid + "/status", "", "720p", "wjat-original", team, "fixture", false},
		{"changed team", "GET", "/higgsfield-ai/requests/" + uuid + "/status", "", "1080p", "wjat-original", "4493d4d9-d20b-49db-809d-88586f950fc7", "fixture", false},
		{"changed request", "GET", "/higgsfield-ai/requests/" + uuid + "/status", "", "1080p", "wjat-other", team, "fixture", false},
		{"changed actor", "GET", "/higgsfield-ai/requests/" + uuid + "/status", "", "1080p", "wjat-original", team, "other", false},
		{"changed provider id", "GET", "/higgsfield-ai/requests/992b2420-ddf0-4fee-97f9-2f1e9963334e/status", "", "1080p", "wjat-original", team, "fixture", false},
		{"changed body", "POST", "/higgsfield-ai/soul/v2/standard", `{"resolution":"1080p","batch_size":4}`, "1080p", "wjat-original", team, "fixture", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			test.RunTest(t, func(t *testing.T) {
				cfg := []byte(fmt.Sprintf(`{"apiUrl":"https://a.test/legacy","teamApiUrl":"https://a.test/admit","serviceName":"billing","teamBilling":true,"teamRouteMode":"strict","teamSettlement":"image","teamImageBillingModel":"soul-dynamic","soulSigningKey":%q}`, secret))
				h, start := test.NewTestHost(cfg)
				defer h.Reset()
				require.Equal(t, types.OnPluginStartStatusOK, start)
				timestamp := strconv.FormatInt(time.Now().Unix(), 10)
				if strings.HasSuffix(t.Name(), "/wasm") {
					timestamp = "1640995200"
				} // wazero fixture clock starts at 2022-01-01.
				path := "/higgsfield-ai/requests/" + uuid + "/status"
				raw := ""
				if tc.method == "POST" {
					path = "/higgsfield-ai/soul/v2/standard"
					raw = body
				}
				keyHash, bodyHash := sha256.Sum256([]byte("fixture")), sha256.Sum256([]byte(raw))
				mac := hmac.New(sha256.New, []byte(secret))
				mac.Write([]byte(strings.Join([]string{"soul-v1", timestamp, "wjat-original", team, hex.EncodeToString(keyHash[:]), tc.method, path, "1080p", hex.EncodeToString(bodyHash[:])}, "\n")))
				soulID := tc.request
				if tc.name == "gateway rewrites generic ID" {
					soulID = "wjat-original"
				}
				h.CallOnHttpRequestHeaders([][2]string{{":method", tc.method}, {":authority", "a.test"}, {":path", tc.path}, {"content-type", "application/json"}, {"content-length", strconv.Itoa(len(tc.body))}, {OriginalAPIKey, tc.key}, {"request-id", tc.request}, {"X-Wujie-Soul-Request-Id", soulID}, {teamUUIDHeader, tc.team}, {"X-Wujie-Billing-Version", "2"}, {"X-Wujie-Soul-Resolution", tc.resolution}, {"X-Wujie-Soul-Proof", timestamp + "." + hex.EncodeToString(mac.Sum(nil))}})
				if tc.method == "POST" {
					h.CallOnHttpRequestBody([]byte(tc.body))
				}
				if !tc.valid {
					require.Empty(t, h.GetHttpCalloutAttributes())
					require.NotNil(t, h.GetLocalResponse())
					return
				}
				require.Len(t, h.GetHttpCalloutAttributes(), 1)
				h.CallOnHttpCall([][2]string{{":status", "200"}}, []byte(`{"teamId":"42","teamUuid":"`+team+`"}`))
				require.Nil(t, h.GetLocalResponse())
				sku, _ := proxywasm.GetProperty([]string{"wasm.teamBillingPerCallModel"})
				require.Equal(t, "higgsfield-ai/soul/v2/standard-1080p", string(sku))
				businessID, _ := proxywasm.GetProperty([]string{"wasm.requestId"})
				require.Equal(t, "wjat-original", string(businessID))
				proof, _ := proxywasm.GetHttpRequestHeader("X-Wujie-Soul-Proof")
				require.Empty(t, proof)
			})
		})
	}
}
