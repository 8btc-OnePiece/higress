package teambilling

import (
	"encoding/json"
	"strings"

	"github.com/tidwall/gjson"
)

// StandbyRules preserves SDK match order and reuses the original parsed policy,
// including any request delivery queue. Explicit rules always precede aliases.
type StandbyRules[T any] struct {
	explicit, generated []json.RawMessage
	policies, inherited []T
}

func (r *StandbyRules[T]) Add(raw gjson.Result, policy T, standby *T) {
	r.explicit = append(r.explicit, json.RawMessage(raw.Raw))
	r.policies = append(r.policies, policy)
	if standby == nil || raw.Get("_match_service_").Exists() || raw.Get("_match_domain_").Exists() || raw.Get("_match_route_prefix_").Exists() {
		return
	}
	var names []string
	for _, name := range raw.Get("_match_route_").Array() {
		if route := name.String(); IsManagedRoute(route) && !strings.HasSuffix(route, ".fallback.internal") {
			names = append(names, strings.TrimSuffix(route, ".internal")+".fallback.internal")
		}
	}
	if len(names) != 0 {
		match, _ := json.Marshal(map[string][]string{"_match_route_": names})
		r.generated = append(r.generated, match)
		r.inherited = append(r.inherited, *standby)
	}
}

// Build keeps the configured global default. Without one, report can supply
// a last-resort model-route guard without activating on unrelated services.
func (r *StandbyRules[T]) Build(withDefault bool, unmatchedModel *T) (gjson.Result, []T, error) {
	if len(r.generated) == 0 && unmatchedModel == nil {
		return gjson.Result{}, nil, nil
	}
	rules := append(r.explicit, r.generated...)
	policies := append(r.policies, r.inherited...)
	if unmatchedModel != nil {
		rules = append(rules, json.RawMessage(`{"_match_route_prefix_":["ai-route-"]}`))
		policies = append(policies, *unmatchedModel)
	}
	config := map[string]any{"_rules_": rules}
	if withDefault {
		config["_standby_default"] = true
	}
	raw, err := json.Marshal(config)
	return gjson.ParseBytes(raw), policies, err
}
