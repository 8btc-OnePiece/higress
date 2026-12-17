package provider

import (
	"crypto/sha256"
	"fmt"
	"strings"

	"github.com/tidwall/gjson"
)

// ResponsesBridge belongs to one HTTP request. Only functions declared by this
// request can acquire a namespace on the way back from a chat-only provider.
type ResponsesBridge struct {
	declared map[string]responseToolName
}

type responseToolName struct {
	namespace string
	name      string
}

func responseTool(item gjson.Result) responseToolName {
	return responseToolName{item.Get("namespace").String(), item.Get("name").String()}
}

// Reserve plain functions first. A separator is not a reversible encoding:
// e.g. (a__b, c), (a, b__c) and the plain function a__b__c can all coexist.
type chatToolNames struct {
	aliases map[responseToolName]string
	used    map[string]bool
}

func (n *chatToolNames) alias(key responseToolName) string {
	if key.namespace == "" {
		return key.name
	}
	if name, ok := n.aliases[key]; ok {
		return name
	}
	raw := key.namespace + "__" + key.name
	name := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, raw)
	if len(name) > 64 || name != raw || n.used[name] {
		digest := sha256.Sum256([]byte(key.namespace + "\x00" + key.name))
		base := name[:min(len(name), 47)]
		name = fmt.Sprintf("%s_%x", base, digest[:8])
		for i := 1; n.used[name]; i++ {
			name = fmt.Sprintf("%x_%d", digest[:16], i)
		}
	}
	n.used[name] = true
	n.aliases[key] = name
	return name
}

func (b *ResponsesBridge) chatTools(tools []gjson.Result, names *chatToolNames) ([]map[string]interface{}, error) {
	b.declared = nil
	names.aliases = make(map[responseToolName]string)
	names.used = make(map[string]bool)
	for _, t := range tools {
		if t.Get("type").String() == "function" {
			names.used[t.Get("name").String()] = true
		}
	}
	result := make([]map[string]interface{}, 0, len(tools))
	for _, t := range tools {
		namespace := ""
		group := []gjson.Result{t}
		if t.Get("type").String() == "namespace" {
			namespace = t.Get("name").String()
			if namespace == "" || !t.Get("tools").IsArray() {
				return nil, fmt.Errorf("invalid responses namespace")
			}
			group = t.Get("tools").Array()
		}
		for _, tool := range group {
			if tool.Get("type").String() != "function" {
				continue
			}
			key := responseToolName{namespace, tool.Get("name").String()}
			name := names.alias(key)
			if namespace != "" {
				if b.declared == nil {
					b.declared = make(map[string]responseToolName)
				}
				if _, dup := b.declared[name]; dup || key.name == "" {
					return nil, fmt.Errorf("invalid or duplicate namespaced function")
				}
				b.declared[name] = key
			}
			// Keep the Chat schema; Responses-specific strict/defer_loading do not apply.
			fn := map[string]interface{}{"name": name}
			if desc := tool.Get("description").String(); desc != "" {
				fn["description"] = desc
			}
			if params := tool.Get("parameters"); params.Exists() {
				fn["parameters"] = params.Value()
			}
			result = append(result, map[string]interface{}{"type": "function", "function": fn})
		}
	}
	return result, nil
}

func (b *ResponsesBridge) callItem(id, name, args, status string) responsesFunctionCallItem {
	item := responsesFunctionCallItem{Id: id, Type: "function_call", CallId: id, Name: name, Arguments: args, Status: status}
	if key, ok := b.declared[name]; ok {
		item.Namespace = key.namespace
		item.Name = key.name
	}
	return item
}
