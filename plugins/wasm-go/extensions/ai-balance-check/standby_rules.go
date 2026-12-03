package main

import (
	"github.com/alibaba/higress/plugins/wasm-go/pkg/teambilling"
	"github.com/higress-group/proxy-wasm-go-sdk/proxywasm/types"
	"github.com/higress-group/wasm-go/pkg/matcher"
	"github.com/higress-group/wasm-go/pkg/wrapper"
	"github.com/tidwall/gjson"
)

type balanceVM struct{ types.DefaultVMContext }

type balanceRoot struct {
	*wrapper.CommonPluginCtx[BalanceCheckConfig]
	global bool
	rules  teambilling.StandbyRules[BalanceCheckConfig]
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
			var inherited *BalanceCheckConfig
			if cfg.routeAdmission != nil {
				standby := *cfg
				standby.inheritedStandby = true
				inherited = &standby
			}
			root.rules.Add(raw, *cfg, inherited)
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
	defer func() { root.rules = teambilling.StandbyRules[BalanceCheckConfig]{} }()
	status := root.CommonPluginCtx.OnPluginStart(size)
	if status != types.OnPluginStartStatusOK {
		root.RuleMatcher = previous
		return status
	}
	if root.global {
		return status
	}
	raw, policies, err := root.rules.Build(false, nil)
	if err != nil {
		return types.OnPluginStartStatusFailed
	}
	if !raw.Exists() {
		return status
	}
	var expanded matcher.RuleMatcher[BalanceCheckConfig]
	i := 0
	err = expanded.ParseRuleConfig(root, raw, parseGlobalConfig, func(_ gjson.Result, _ BalanceCheckConfig, cfg *BalanceCheckConfig) error {
		*cfg = policies[i]
		i++
		return nil
	})
	if err != nil {
		return types.OnPluginStartStatusFailed
	}
	root.RuleMatcher = expanded
	return status
}
