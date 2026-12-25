package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/higress-group/proxy-wasm-go-sdk/proxywasm"
	"github.com/higress-group/proxy-wasm-go-sdk/proxywasm/types"
	"github.com/higress-group/wasm-go/pkg/log"
	"github.com/higress-group/wasm-go/pkg/wrapper"
)

const ctxMatpoolTaskID = "matpoolTaskId"

type matpoolConfig struct{ account, secret string }
type matpoolEvent struct {
	Finished        bool   `json:"finished,omitempty"`
	Input           uint64 `json:"input,omitempty"`
	Output          uint64 `json:"output,omitempty"`
	Total           uint64 `json:"total,omitempty"`
	Attempt         string `json:"attempt"`
	Account         string `json:"account"`
	Gateway         string `json:"gateway"`
	Business        string `json:"business"`
	Model           string `json:"model"`
	Upstream        string `json:"upstream"`
	Team            int64  `json:"team,omitempty"`
	TaskID          string `json:"taskId,omitempty"`
	ProductSource   string `json:"productSource"`
	Key             string `json:"key,omitempty"`
	ProviderRequest string `json:"providerRequest,omitempty"`
	Status          int    `json:"status,omitempty"`
	Timestamp       int64  `json:"timestamp"`
}

var oneapiID = regexp.MustCompile("^[A-Za-z0-9_-]{1,64}$")

func receipt(headers [][2]string) string {
	id := ""
	for _, h := range headers {
		if strings.EqualFold(h[0], "X-Oneapi-Request-Id") {
			if id != "" || !oneapiID.MatchString(h[1]) {
				return ""
			}
			id = h[1]
		}
	}
	return id
}

func readMatpoolTaskID() string {
	headers, err := proxywasm.GetHttpRequestHeaders()
	if err != nil {
		return ""
	}
	taskID := ""
	for _, h := range headers {
		if !strings.EqualFold(h[0], WujieTaskID) {
			continue
		}
		// Inspect the original header list so repeated values are ambiguous.
		id, err := strconv.ParseUint(h[1], 10, 63)
		if taskID != "" || err != nil || id == 0 {
			return ""
		}
		taskID = strconv.FormatUint(id, 10)
	}
	return taskID
}

func startMatpool(ctx wrapper.HttpContext, c TokenUsageReportConfig, model, upstream string) types.Action {
	identity, ok := ctx.GetContext("billingIdentity").(usageIdentity)
	if !ok {
		identity = readUsageIdentity()
	}
	key := identity.userKey
	gw, _ := proxywasm.GetHttpRequestHeader("x-request-id")
	team, _ := ctx.GetContext("billingTeamId").(int64)
	if key == "" || gw == "" || model == "" || upstream == "" || ctx.GetContext("billingPersonalOwnerUid") != nil {
		return rejectTeamUsage(503)
	}
	id, err := uuid.NewRandom()
	if err != nil {
		return rejectTeamUsage(503)
	}
	event := matpoolEvent{
		Attempt:       id.String(),
		Account:       c.matpool.account,
		Gateway:       gw,
		Business:      identity.requestID,
		Model:         model,
		Upstream:      upstream,
		Team:          team,
		TaskID:        ctx.GetStringContext(ctxMatpoolTaskID, ""),
		ProductSource: ctx.GetStringContext(CtxProductSource, "unknown"),
	}
	ctx.SetContext("matpoolAttempt", event)
	event.Key = key
	if err := deliverReceipt(c, event, 0); err != nil {
		return rejectTeamUsage(503)
	}
	return types.ActionPause
}

func captureMatpool(ctx wrapper.HttpContext, c TokenUsageReportConfig) types.Action {
	event, ok := ctx.GetContext("matpoolAttempt").(matpoolEvent)
	if !ok {
		return types.ActionContinue
	}
	headers, _ := proxywasm.GetHttpResponseHeaders()
	event.ProviderRequest = receipt(headers)
	status, _ := proxywasm.GetHttpResponseHeader(":status")
	event.Status, _ = strconv.Atoi(status)
	if event.Status < 100 {
		event.Status = 502
	}
	ctx.SetContext("matpoolAttempt", event)
	if err := deliverReceipt(c, event, 0); err != nil {
		log.Errorf("matpool receipt dispatch failed attempt=%s request=%s", event.Attempt, event.ProviderRequest)
		return types.ActionContinue
	}
	return types.HeaderStopAllIterationAndWatermark
}

func deliverReceipt(c TokenUsageReportConfig, e matpoolEvent, retry int) error {
	e.Timestamp = time.Now().UnixMilli()
	body, err := json.Marshal(e)
	if err != nil {
		return err
	}
	// The endpoint consumes JSON byte[] (base64). Sign the original bytes.
	wire, err := json.Marshal(body)
	if err != nil {
		return err
	}
	mac := hmac.New(sha256.New, []byte(c.matpool.secret))
	mac.Write(body)
	cluster := c.teamReportCluster
	_, err = proxywasm.DispatchHttpCall(cluster.ClusterName(), [][2]string{
		{":method", "POST"}, {":authority", cluster.HostName()}, {":path", "/internal/model/usage/matpool"},
		{"content-type", "application/json"}, {"x-receipt-signature", hex.EncodeToString(mac.Sum(nil))}},
		wire, nil, uint32(c.reportTimeout), func(_, _, _ int) {
			if e.Finished {
				return
			}
			headers, _ := proxywasm.GetHttpCallResponseHeaders()
			confirmed := false
			for _, h := range headers {
				if h[0] == ":status" && h[1] == "204" {
					confirmed = true
				}
			}
			if !confirmed {
				if retry < 2 && deliverReceipt(c, e, retry+1) == nil {
					return
				}
				log.Errorf("matpool missing acknowledgement attempt=%s request=%s", e.Attempt, e.ProviderRequest)
				if e.Status == 0 {
					rejectTeamUsage(503)
					return
				}
			}
			if e.Status == 0 {
				_ = proxywasm.ResumeHttpRequest()
			} else {
				_ = proxywasm.ResumeHttpResponse()
			}
		})
	return err
}

// Completion telemetry never participates in pricing or gates a streaming response.
func finishMatpool(ctx wrapper.HttpContext, c TokenUsageReportConfig) {
	e, ok := ctx.GetContext("matpoolAttempt").(matpoolEvent)
	if !ok || e.Status == 0 || e.Finished {
		return
	}
	e.Finished = true
	e.Input, _ = convertToUInt(ctx.GetContext(CtxKeyInputToken))
	e.Output, _ = convertToUInt(ctx.GetContext(CtxKeyOutputToken))
	e.Total, _ = convertToUInt(ctx.GetContext(CtxKeyTotalToken))
	ctx.SetContext("matpoolAttempt", e)
	if err := deliverReceipt(c, e, 0); err != nil {
		log.Warnf("matpool telemetry pending attempt=%s", e.Attempt)
	}
}
