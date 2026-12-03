package main

import (
	"encoding/json"
	"strings"

	"github.com/alibaba/higress/plugins/wasm-go/pkg/teambilling"
	"github.com/higress-group/proxy-wasm-go-sdk/proxywasm/types"
	"github.com/higress-group/wasm-go/pkg/matcher"
	"github.com/higress-group/wasm-go/pkg/wrapper"
	"github.com/tidwall/gjson"
)

type balanceVM struct{ types.DefaultVMContext }

type balanceRoot struct {
	*wrapper.CommonPluginCtx[BalanceCheckConfig]
	global   bool
	rules    []json.RawMessage
	policies []BalanceCheckConfig
}

func (balanceVM) NewPluginContext(id uint32) types.PluginContext {
	root := &balanceRoot{}
	vm := wrapper.NewCommonVmCtx("ai-balance-check",
		wrapper.ParseOverrideConfig(func(raw gjson.Result, cfg *BalanceCheckConfig) error {
			root.global = true
			return parseGlobalConfig(raw, cfg)
		}, func(raw gjson.Result, global BalanceCheckConfig, cfg *BalanceCheckConfig) error {
			if err := parseRuleConfig(raw, global, cfg); err != nil {
				return err
			}
			root.rules = append(root.rules, json.RawMessage(raw.Raw))
			root.policies = append(root.policies, *cfg)
			return nil
		}),
		wrapper.ProcessRequestHeaders(onHttpRequestHeaders),
		wrapper.ProcessRequestBody(onTaskBody),
	)
	root.CommonPluginCtx = vm.NewPluginContext(id).(*wrapper.CommonPluginCtx[BalanceCheckConfig])
	return root
}

func (root *balanceRoot) OnPluginStart(size int) types.OnPluginStartStatus {
	// A reload must not retain a previous global policy or generated standby.
	previous := root.RuleMatcher
	root.RuleMatcher = matcher.RuleMatcher[BalanceCheckConfig]{}
	root.global = false
	defer func() { root.rules, root.policies = nil, nil }()
	status := root.CommonPluginCtx.OnPluginStart(size)
	if status != types.OnPluginStartStatusOK {
		root.RuleMatcher = previous
		return status
	}
	if root.global {
		return status
	}
	// The controller emits only configured ingress names. Extend exact route-only
	// rules locally, after all explicit rules, using their parsed balance policy.
	original := len(root.rules)
	for i, raw := range root.rules {
		cfg := root.policies[i]
		if cfg.routeAdmission == nil {
			continue
		}
		rule := gjson.ParseBytes(raw)
		if rule.Get("_match_service_").Exists() || rule.Get("_match_domain_").Exists() || rule.Get("_match_route_prefix_").Exists() {
			continue
		}
		var names []string
		for _, name := range rule.Get("_match_route_").Array() {
			if r := name.String(); teambilling.IsManagedRoute(r) && !strings.HasSuffix(r, ".fallback.internal") {
				names = append(names, strings.TrimSuffix(r, ".internal")+".fallback.internal")
			}
		}
		if len(names) != 0 {
			raw, _ := json.Marshal(map[string][]string{"_match_route_": names})
			cfg.inheritedStandby = true
			root.rules = append(root.rules, raw)
			root.policies = append(root.policies, cfg)
		}
	}
	if original == len(root.rules) {
		return status
	}
	raw, err := json.Marshal(map[string][]json.RawMessage{"_rules_": root.rules})
	if err != nil {
		return types.OnPluginStartStatusFailed
	}
	var expanded matcher.RuleMatcher[BalanceCheckConfig]
	i := 0
	err = expanded.ParseRuleConfig(root, gjson.ParseBytes(raw), parseGlobalConfig, func(_ gjson.Result, _ BalanceCheckConfig, cfg *BalanceCheckConfig) error {
		*cfg = root.policies[i]
		i++
		return nil
	})
	if err != nil {
		return types.OnPluginStartStatusFailed
	}
	root.RuleMatcher = expanded
	return status
}
