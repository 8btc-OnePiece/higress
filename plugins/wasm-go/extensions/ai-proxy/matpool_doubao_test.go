package main

import (
	"encoding/json"
	"testing"

	"github.com/higress-group/proxy-wasm-go-sdk/proxywasm/types"
	"github.com/higress-group/wasm-go/pkg/test"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestMatpoolDoubaoChatPath(t *testing.T) {
	const legacy = "/api/v3/chat/completions"
	const standard = "/v1/chat/completions"
	cases := []struct {
		name       string
		providerID string
		incoming   string
		upstream   string
		mapModel   bool
	}{
		{"matpool legacy", "matpool", legacy, standard, true},
		{"matpool standard", "matpool", standard, standard, true},
		{"other OpenAI provider", "other", legacy, legacy, false},
		{"unrecognized matpool path", "matpool", "/api/v3/responses", "/api/v3/responses", false},
	}

	test.RunTest(t, func(t *testing.T) {
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				config, err := json.Marshal(map[string]any{"provider": map[string]any{
					"id":              tc.providerID,
					"type":            "openai",
					"openaiCustomUrl": "https://example.com/v1",
					"apiTokens":       []string{"test-only"},
					"modelMapping":    map[string]string{"doubao-pro": "Doubao-Seed-2.0-Pro"},
				}})
				require.NoError(t, err)
				host, status := test.NewTestHost(config)
				defer host.Reset()
				require.Equal(t, types.OnPluginStartStatusOK, status)
				host.CallOnHttpRequestHeaders([][2]string{
					{":authority", "gateway.example.com"},
					{":path", tc.incoming},
					{":method", "POST"},
					{"content-type", "application/json"},
				})

				upstream, ok := test.GetHeaderValue(host.GetRequestHeaders(), ":path")
				require.True(t, ok)
				require.Equal(t, tc.upstream, upstream)

				if tc.mapModel {
					host.CallOnHttpRequestBody([]byte(`{"model":"doubao-pro","messages":[{"role":"user","content":"OK"}],"stream":true}`))
					body := gjson.ParseBytes(host.GetRequestBody())
					require.Equal(t, "Doubao-Seed-2.0-Pro", body.Get("model").String())
					require.True(t, body.Get("stream").Bool())
				}
			})
		}
	})
}
