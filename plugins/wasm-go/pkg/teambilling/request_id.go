package teambilling

import (
	"strings"

	"github.com/higress-group/proxy-wasm-go-sdk/proxywasm"
)

func RequestID() string {
	if value, err := proxywasm.GetHttpRequestHeader("request-id"); err == nil {
		if requestID := NormalizeRequestID(value); requestID != "" {
			return requestID
		}
	}

	if value, err := proxywasm.GetProperty([]string{"wasm.requestId"}); err == nil {
		if requestID := NormalizeRequestID(string(value)); requestID != "" {
			return requestID
		}
	}

	if value, err := proxywasm.GetProperty([]string{"x_request_id"}); err == nil {
		if requestID := NormalizeRequestID(string(value)); requestID != "" {
			return requestID
		}
	}

	if value, err := proxywasm.GetHttpRequestHeader("x-request-id"); err == nil {
		return NormalizeRequestID(value)
	}

	return ""
}

func NormalizeRequestID(value string) string {
	requestID := strings.TrimSpace(value)
	if requestID == "" || requestID == "-" {
		return ""
	}
	return requestID
}
