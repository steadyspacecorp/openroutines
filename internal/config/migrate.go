package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
)

const legacyHarness = "opencode.json"

var oldEnv = regexp.MustCompile(`\{env:([A-Za-z_][A-Za-z0-9_]*)\}`)

// Only carry forward settings we can translate without silently relaxing a
// policy. An operator can always supply pi.json explicitly before updating.
func MigratePi(dir string) (bool, error) {
	path := filepath.Join(dir, PiFileName)
	if _, err := os.Lstat(path); err == nil {
		return false, nil
	} else if !os.IsNotExist(err) {
		return false, err
	}
	raw, err := os.ReadFile(filepath.Join(dir, legacyHarness))
	if os.IsNotExist(err) {
		raw = []byte("{}")
	} else if err != nil {
		return false, err
	}
	var cfg map[string]any
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return false, err
	}
	p, err := translateLegacy(cfg)
	if err != nil {
		return false, fmt.Errorf("%s: %w -- supply pi.json manually before updating", legacyHarness, err)
	}
	out, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return false, err
	}
	if err := decodePi(out, &Pi{}); err != nil {
		return false, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return false, err
	}
	_, err = f.Write(append(out, '\n'))
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		_ = os.Remove(path)
		if err != nil {
			return false, err
		}
		return false, closeErr
	}
	return true, nil
}

func translateLegacy(cfg map[string]any) (Pi, error) {
	p := Pi{Providers: make(map[string]map[string]any), Servers: make(map[string]map[string]any)}
	for k, v := range cfg {
		switch k {
		case "$schema", "provider", "mcp":
			continue
		case "permission":
			if reflect.DeepEqual(v, map[string]any{"skill": map[string]any{"*": "deny"}, "question": "deny"}) {
				continue
			}
		case "agent":
			if reflect.DeepEqual(v, map[string]any{"title": map[string]any{"disable": true}}) {
				continue
			}
		}
		return Pi{}, fmt.Errorf("custom %q settings require review", k)
	}
	for _, k := range []string{"provider", "mcp"} {
		if _, ok := cfg[k].(map[string]any); cfg[k] != nil && !ok {
			return Pi{}, fmt.Errorf("invalid %s block", k)
		}
	}
	servers, _ := cfg["mcp"].(map[string]any)
	for name, v := range servers {
		entry, _ := v.(map[string]any)
		if entry["type"] != "remote" || entry["url"] == nil {
			return Pi{}, fmt.Errorf("unsupported MCP server %q", name)
		}
		dst := map[string]any{"url": entry["url"]}
		for key, value := range entry {
			switch key {
			case "url", "type":
			case "enabled":
				dst[key] = value
			case "headers":
				headers, ok := value.(map[string]any)
				if !ok {
					return Pi{}, fmt.Errorf("invalid headers on %s", name)
				}
				for h, x := range headers {
					s, ok := x.(string)
					if !ok || len(s) > 0 && s[0] == '!' {
						return Pi{}, fmt.Errorf("review header on %s", name)
					}
					headers[h] = oldEnv.ReplaceAllStringFunc(s, func(match string) string { return "${" + match[5:len(match)-1] + "}" })
				}
				dst[key] = headers
			default:
				return Pi{}, fmt.Errorf("unsupported %s MCP option %q", name, key)
			}
		}
		p.Servers[name] = dst
	}
	providers, _ := cfg["provider"].(map[string]any)
	for id, v := range providers {
		entry, ok := v.(map[string]any)
		if !ok {
			return Pi{}, fmt.Errorf("invalid provider %q", id)
		}
		dst := map[string]any{}
		for k, val := range entry {
			switch k {
			case "npm":
				if val != "@ai-sdk/openai-compatible" {
					return Pi{}, fmt.Errorf("unsupported provider SDK for %s", id)
				}
				dst["api"] = "openai-completions"
			case "options":
				opts, ok := val.(map[string]any)
				if !ok {
					return Pi{}, fmt.Errorf("invalid options for %s", id)
				}
				for key, opt := range opts {
					switch key {
					case "baseURL":
						dst["baseUrl"] = opt
					case "headers":
						dst["headers"] = opt
					default:
						return Pi{}, fmt.Errorf("unsupported provider option %q", key)
					}
				}
			case "models":
				models, ok := val.(map[string]any)
				if !ok || id != "openrouter" {
					return Pi{}, fmt.Errorf("custom models for %s require review", id)
				}
				overrides := map[string]any{}
				for name, m := range models {
					model, _ := m.(map[string]any)
					opts, _ := model["options"].(map[string]any)
					routing, _ := opts["provider"].(map[string]any)
					if len(model) != 1 || len(opts) != 1 || routing == nil {
						return Pi{}, fmt.Errorf("unsupported model settings for %s", name)
					}
					overrides[name] = map[string]any{"compat": map[string]any{"openRouterRouting": routing}}
				}
				dst["modelOverrides"] = overrides
			default:
				return Pi{}, fmt.Errorf("unsupported field %q on provider %s", k, id)
			}
		}
		p.Providers[id] = dst
	}
	return p, nil
}
