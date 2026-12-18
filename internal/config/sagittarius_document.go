package config

import (
	"encoding/json"
	"fmt"
)

var reservedSagittariusKeys = map[string]struct{}{
	"defaultModel":                 {},
	"defaultModels":                {},
	"defaultMode":                  {},
	"modes":                        {},
	"subagents":                    {},
	"mcp":                          {},
	"compression":                  {},
	"tools":                        {},
	"systemPrompt":                 {},
	"snapshots":                    {},
	"verify":                       {},
	"web":                          {},
	"edit":                         {},
	"symbols":                      {},
	"editorLsp":                    {},
	"update":                       {},
	"goal":                         {},
	"grill":                        {},
	"sessions":                     {},
	"maxToolRounds":                {},
	"modelSwitchConfirm":           {},
	"modelSwitchConfirmTokens":     {},
	"contextLimitPreferDiscovered": {},
	"scriptToolEnabled":            {},
	"scratchpadEnabled":            {},
	"skillsEnabled":                {},
	"memory":                       {},
	"chat":                         {},
	"debug":                        {},
}

var reservedSagittariusModeKeys = map[string]struct{}{
	"plan":  {},
	"ask":   {},
	"debug": {},
	"agent": {},
}

// reservedSagittariusSubagentKeys names the keys under sagittarius.subagents
// that are decoded into struct fields. Anything else becomes a Named entry, so
// a new field MUST be listed here or it would be double-handled: decoded into
// the field and then again into Named, with its scalar members swallowed into
// that entry's Extra.
var reservedSagittariusSubagentKeys = map[string]struct{}{
	"default":       {},
	"enabled":       {},
	"research":      {},
	"coding":        {},
	"reviewer":      {},
	"maxAttempts":   {},
	"maxConcurrent": {},
}

func unmarshalModeConfig(raw json.RawMessage) (*SagittariusModeConfig, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, fmt.Errorf("decode mode config: %w", err)
	}
	cfg := &SagittariusModeConfig{Extra: make(map[string]json.RawMessage)}
	for key, val := range obj {
		switch key {
		case "model":
			if err := json.Unmarshal(val, &cfg.Model); err != nil {
				return nil, err
			}
		case "provider":
			if err := json.Unmarshal(val, &cfg.Provider); err != nil {
				return nil, err
			}
		case "systemPromptSuffix":
			if err := json.Unmarshal(val, &cfg.SystemPromptSuffix); err != nil {
				return nil, err
			}
		default:
			cfg.Extra[key] = val
		}
	}
	if len(cfg.Extra) == 0 {
		cfg.Extra = nil
	}
	return cfg, nil
}

func marshalModeConfig(cfg *SagittariusModeConfig) (json.RawMessage, error) {
	if cfg == nil {
		return nil, nil
	}
	obj := make(map[string]json.RawMessage)
	add := func(key string, v any) error {
		if isEmptyValue(v) {
			return nil
		}
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		obj[key] = b
		return nil
	}
	if err := add("model", cfg.Model); err != nil {
		return nil, err
	}
	if err := add("provider", cfg.Provider); err != nil {
		return nil, err
	}
	if err := add("systemPromptSuffix", cfg.SystemPromptSuffix); err != nil {
		return nil, err
	}
	for key, val := range cfg.Extra {
		obj[key] = val
	}
	if len(obj) == 0 {
		return json.RawMessage("{}"), nil
	}
	return json.Marshal(obj)
}

func unmarshalModes(raw json.RawMessage) (*SagittariusModes, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, fmt.Errorf("decode sagittarius.modes: %w", err)
	}
	m := &SagittariusModes{Extra: make(map[string]json.RawMessage)}
	for key, val := range obj {
		if _, reserved := reservedSagittariusModeKeys[key]; reserved {
			cfg, err := unmarshalModeConfig(val)
			if err != nil {
				return nil, fmt.Errorf("decode sagittarius.modes.%s: %w", key, err)
			}
			switch key {
			case "plan":
				m.Plan = cfg
			case "ask":
				m.Ask = cfg
			case "debug":
				m.Debug = cfg
			case "agent":
				m.Agent = cfg
			}
			continue
		}
		m.Extra[key] = val
	}
	if len(m.Extra) == 0 {
		m.Extra = nil
	}
	return m, nil
}

func marshalModes(m *SagittariusModes) (json.RawMessage, error) {
	if m == nil {
		return nil, nil
	}
	obj := make(map[string]json.RawMessage)
	add := func(key string, cfg *SagittariusModeConfig) error {
		if cfg == nil {
			return nil
		}
		b, err := marshalModeConfig(cfg)
		if err != nil {
			return err
		}
		obj[key] = b
		return nil
	}
	if err := add("plan", m.Plan); err != nil {
		return nil, err
	}
	if err := add("ask", m.Ask); err != nil {
		return nil, err
	}
	if err := add("debug", m.Debug); err != nil {
		return nil, err
	}
	if err := add("agent", m.Agent); err != nil {
		return nil, err
	}
	for key, val := range m.Extra {
		obj[key] = val
	}
	if len(obj) == 0 {
		return json.RawMessage("{}"), nil
	}
	return json.Marshal(obj)
}

func unmarshalSubagentConfig(raw json.RawMessage) (SagittariusSubagentConfig, error) {
	var cfg SagittariusSubagentConfig
	if len(raw) == 0 {
		return cfg, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return cfg, fmt.Errorf("decode subagent config: %w", err)
	}
	cfg.Extra = make(map[string]json.RawMessage)
	for key, val := range obj {
		if key == "model" {
			if err := json.Unmarshal(val, &cfg.Model); err != nil {
				return cfg, err
			}
			continue
		}
		if key == "provider" {
			if err := json.Unmarshal(val, &cfg.Provider); err != nil {
				return cfg, err
			}
			continue
		}
		cfg.Extra[key] = val
	}
	if len(cfg.Extra) == 0 {
		cfg.Extra = nil
	}
	return cfg, nil
}

func marshalSubagentConfig(cfg SagittariusSubagentConfig) (json.RawMessage, error) {
	obj := make(map[string]json.RawMessage)
	if cfg.Provider != "" {
		b, err := json.Marshal(cfg.Provider)
		if err != nil {
			return nil, err
		}
		obj["provider"] = b
	}
	if cfg.Model != "" {
		b, err := json.Marshal(cfg.Model)
		if err != nil {
			return nil, err
		}
		obj["model"] = b
	}
	for key, val := range cfg.Extra {
		obj[key] = val
	}
	if len(obj) == 0 {
		return json.RawMessage("{}"), nil
	}
	return json.Marshal(obj)
}

func unmarshalSubagentClass(raw json.RawMessage) (*SagittariusSubagentClass, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, fmt.Errorf("decode subagent class: %w", err)
	}
	cls := &SagittariusSubagentClass{Extra: make(map[string]json.RawMessage)}
	for key, val := range obj {
		switch key {
		case "enabled":
			var b bool
			if err := json.Unmarshal(val, &b); err != nil {
				return nil, fmt.Errorf("decode enabled: %w", err)
			}
			cls.Enabled = &b
		case "provider":
			if err := json.Unmarshal(val, &cls.Provider); err != nil {
				return nil, fmt.Errorf("decode provider: %w", err)
			}
		case "model":
			if err := json.Unmarshal(val, &cls.Model); err != nil {
				return nil, fmt.Errorf("decode model: %w", err)
			}
		case "maxFixRounds":
			var n int
			if err := json.Unmarshal(val, &n); err != nil {
				return nil, fmt.Errorf("decode maxFixRounds: %w", err)
			}
			cls.MaxFixRounds = &n
		default:
			cls.Extra[key] = val
		}
	}
	if len(cls.Extra) == 0 {
		cls.Extra = nil
	}
	return cls, nil
}

func marshalSubagentClass(cls *SagittariusSubagentClass) (json.RawMessage, error) {
	if cls == nil {
		return nil, nil
	}
	obj := make(map[string]json.RawMessage)
	if cls.Enabled != nil {
		b, err := json.Marshal(*cls.Enabled)
		if err != nil {
			return nil, err
		}
		obj["enabled"] = b
	}
	if cls.Provider != "" {
		b, err := json.Marshal(cls.Provider)
		if err != nil {
			return nil, err
		}
		obj["provider"] = b
	}
	if cls.Model != "" {
		b, err := json.Marshal(cls.Model)
		if err != nil {
			return nil, err
		}
		obj["model"] = b
	}
	if cls.MaxFixRounds != nil {
		b, err := json.Marshal(*cls.MaxFixRounds)
		if err != nil {
			return nil, err
		}
		obj["maxFixRounds"] = b
	}
	for key, val := range cls.Extra {
		obj[key] = val
	}
	if len(obj) == 0 {
		return json.RawMessage("{}"), nil
	}
	return json.Marshal(obj)
}

func unmarshalSubagents(raw json.RawMessage) (*SagittariusSubagents, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, fmt.Errorf("decode sagittarius.subagents: %w", err)
	}
	s := &SagittariusSubagents{
		Named: make(map[string]SagittariusSubagentConfig),
		Extra: make(map[string]json.RawMessage),
	}
	for key, val := range obj {
		if key == "default" {
			cfg, err := unmarshalSubagentConfig(val)
			if err != nil {
				return nil, fmt.Errorf("decode sagittarius.subagents.default: %w", err)
			}
			s.Default = cfg
			continue
		}
		if key == "enabled" {
			var b bool
			if err := json.Unmarshal(val, &b); err != nil {
				return nil, fmt.Errorf("decode sagittarius.subagents.enabled: %w", err)
			}
			s.Enabled = &b
			continue
		}
		if key == "maxAttempts" {
			var n int
			if err := json.Unmarshal(val, &n); err != nil {
				return nil, fmt.Errorf("decode sagittarius.subagents.maxAttempts: %w", err)
			}
			s.MaxAttempts = &n
			continue
		}
		if key == "maxConcurrent" {
			var n int
			if err := json.Unmarshal(val, &n); err != nil {
				return nil, fmt.Errorf("decode sagittarius.subagents.maxConcurrent: %w", err)
			}
			s.MaxConcurrent = &n
			continue
		}
		if key == "research" || key == "coding" || key == "reviewer" {
			cls, err := unmarshalSubagentClass(val)
			if err != nil {
				return nil, fmt.Errorf("decode sagittarius.subagents.%s: %w", key, err)
			}
			switch key {
			case "research":
				s.Research = cls
			case "coding":
				s.Coding = cls
			default:
				s.Reviewer = cls
			}
			continue
		}
		if _, reserved := reservedSagittariusSubagentKeys[key]; reserved {
			continue
		}
		cfg, err := unmarshalSubagentConfig(val)
		if err != nil {
			return nil, fmt.Errorf("decode sagittarius.subagents.%s: %w", key, err)
		}
		s.Named[key] = cfg
	}
	if len(s.Named) == 0 {
		s.Named = nil
	}
	if len(s.Extra) == 0 {
		s.Extra = nil
	}
	return s, nil
}

func marshalSubagents(s *SagittariusSubagents) (json.RawMessage, error) {
	if s == nil {
		return nil, nil
	}
	obj := make(map[string]json.RawMessage)
	if s.Enabled != nil {
		b, err := json.Marshal(*s.Enabled)
		if err != nil {
			return nil, err
		}
		obj["enabled"] = b
	}
	if s.MaxAttempts != nil {
		b, err := json.Marshal(*s.MaxAttempts)
		if err != nil {
			return nil, err
		}
		obj["maxAttempts"] = b
	}
	if s.MaxConcurrent != nil {
		b, err := json.Marshal(*s.MaxConcurrent)
		if err != nil {
			return nil, err
		}
		obj["maxConcurrent"] = b
	}
	for name, cls := range map[string]*SagittariusSubagentClass{"research": s.Research, "coding": s.Coding, "reviewer": s.Reviewer} {
		if cls == nil {
			continue
		}
		b, err := marshalSubagentClass(cls)
		if err != nil {
			return nil, fmt.Errorf("encode sagittarius.subagents.%s: %w", name, err)
		}
		obj[name] = b
	}
	if s.Default.Provider != "" || s.Default.Model != "" || len(s.Default.Extra) > 0 {
		b, err := marshalSubagentConfig(s.Default)
		if err != nil {
			return nil, err
		}
		obj["default"] = b
	}
	for name, cfg := range s.Named {
		b, err := marshalSubagentConfig(cfg)
		if err != nil {
			return nil, err
		}
		obj[name] = b
	}
	for key, val := range s.Extra {
		obj[key] = val
	}
	if len(obj) == 0 {
		return json.RawMessage("{}"), nil
	}
	return json.Marshal(obj)
}

func unmarshalUtilityConfig(raw json.RawMessage) (*SagittariusUtilityConfig, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, fmt.Errorf("decode utility config: %w", err)
	}
	cfg := &SagittariusUtilityConfig{Extra: make(map[string]json.RawMessage)}
	for key, val := range obj {
		if key == "model" {
			if err := json.Unmarshal(val, &cfg.Model); err != nil {
				return nil, err
			}
			continue
		}
		cfg.Extra[key] = val
	}
	if len(cfg.Extra) == 0 {
		cfg.Extra = nil
	}
	return cfg, nil
}

func marshalUtilityConfig(cfg *SagittariusUtilityConfig) (json.RawMessage, error) {
	if cfg == nil {
		return nil, nil
	}
	obj := make(map[string]json.RawMessage)
	if cfg.Model != "" {
		b, err := json.Marshal(cfg.Model)
		if err != nil {
			return nil, err
		}
		obj["model"] = b
	}
	for key, val := range cfg.Extra {
		obj[key] = val
	}
	if len(obj) == 0 {
		return json.RawMessage("{}"), nil
	}
	return json.Marshal(obj)
}

func unmarshalMCPConfig(raw json.RawMessage) (*SagittariusMCPConfig, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, fmt.Errorf("decode sagittarius.mcp: %w", err)
	}
	s := &SagittariusMCPConfig{
		Extra: make(map[string]json.RawMessage),
	}
	for key, val := range obj {
		if key == "pruneToolSchemas" {
			var b bool
			if err := json.Unmarshal(val, &b); err != nil {
				return nil, fmt.Errorf("decode sagittarius.mcp.pruneToolSchemas: %w", err)
			}
			s.PruneToolSchemas = &b
			continue
		}
		s.Extra[key] = val
	}
	if len(s.Extra) == 0 {
		s.Extra = nil
	}
	return s, nil
}

func marshalMCPConfig(cfg *SagittariusMCPConfig) (json.RawMessage, error) {
	if cfg == nil {
		return nil, nil
	}
	obj := make(map[string]json.RawMessage)
	if cfg.PruneToolSchemas != nil {
		b, err := json.Marshal(cfg.PruneToolSchemas)
		if err != nil {
			return nil, fmt.Errorf("encode sagittarius.mcp.pruneToolSchemas: %w", err)
		}
		obj["pruneToolSchemas"] = b
	}
	for k, v := range cfg.Extra {
		obj[k] = v
	}
	if len(obj) == 0 {
		return json.RawMessage("{}"), nil
	}
	return json.Marshal(obj)
}

func unmarshalSystemPromptConfig(raw json.RawMessage) (*SagittariusSystemPromptConfig, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, fmt.Errorf("decode systemPrompt config: %w", err)
	}
	cfg := &SagittariusSystemPromptConfig{Extra: make(map[string]json.RawMessage)}
	for key, val := range obj {
		switch key {
		case "custom":
			if err := json.Unmarshal(val, &cfg.Custom); err != nil {
				return nil, fmt.Errorf("decode systemPrompt.custom: %w", err)
			}
		case "personality":
			if err := json.Unmarshal(val, &cfg.Personality); err != nil {
				return nil, err
			}
		case "variant":
			if err := json.Unmarshal(val, &cfg.Variant); err != nil {
				return nil, err
			}
		default:
			cfg.Extra[key] = val
		}
	}
	if len(cfg.Extra) == 0 {
		cfg.Extra = nil
	}
	return cfg, nil
}

func marshalSystemPromptConfig(cfg *SagittariusSystemPromptConfig) (json.RawMessage, error) {
	if cfg == nil {
		return nil, nil
	}
	obj := make(map[string]json.RawMessage)
	add := func(key, v string) error {
		if v == "" {
			return nil
		}
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		obj[key] = b
		return nil
	}
	if err := add("custom", cfg.Custom); err != nil {
		return nil, err
	}
	if err := add("personality", cfg.Personality); err != nil {
		return nil, err
	}
	if err := add("variant", cfg.Variant); err != nil {
		return nil, err
	}
	for key, val := range cfg.Extra {
		obj[key] = val
	}
	if len(obj) == 0 {
		return json.RawMessage("{}"), nil
	}
	return json.Marshal(obj)
}

func unmarshalSnapshotConfig(raw json.RawMessage) (*SagittariusSnapshotConfig, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, fmt.Errorf("decode snapshots config: %w", err)
	}
	cfg := &SagittariusSnapshotConfig{Extra: make(map[string]json.RawMessage)}
	for key, val := range obj {
		switch key {
		case "enabled":
			if err := json.Unmarshal(val, &cfg.Enabled); err != nil {
				return nil, err
			}
		case "maxFileBytes":
			if err := json.Unmarshal(val, &cfg.MaxFileBytes); err != nil {
				return nil, err
			}
		default:
			cfg.Extra[key] = val
		}
	}
	if len(cfg.Extra) == 0 {
		cfg.Extra = nil
	}
	return cfg, nil
}

func marshalSnapshotConfig(cfg *SagittariusSnapshotConfig) (json.RawMessage, error) {
	if cfg == nil {
		return nil, nil
	}
	obj := make(map[string]json.RawMessage)
	add := func(key string, v any) error {
		if isEmptyValue(v) {
			return nil
		}
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		obj[key] = b
		return nil
	}
	if err := add("enabled", cfg.Enabled); err != nil {
		return nil, err
	}
	if err := add("maxFileBytes", cfg.MaxFileBytes); err != nil {
		return nil, err
	}
	for key, val := range cfg.Extra {
		obj[key] = val
	}
	if len(obj) == 0 {
		return json.RawMessage("{}"), nil
	}
	return json.Marshal(obj)
}

func unmarshalVerifyConfig(raw json.RawMessage) (*SagittariusVerifyConfig, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, fmt.Errorf("decode verify config: %w", err)
	}
	cfg := &SagittariusVerifyConfig{Extra: make(map[string]json.RawMessage)}
	for key, val := range obj {
		switch key {
		case "suggestAfterWrite":
			if err := json.Unmarshal(val, &cfg.SuggestAfterWrite); err != nil {
				return nil, err
			}
		case "allowFix":
			if err := json.Unmarshal(val, &cfg.AllowFix); err != nil {
				return nil, err
			}
		case "autoCheckAfterWrite":
			if err := json.Unmarshal(val, &cfg.AutoCheckAfterWrite); err != nil {
				return nil, err
			}
		case "autoCheckModuleWide":
			if err := json.Unmarshal(val, &cfg.AutoCheckModuleWide); err != nil {
				return nil, err
			}
		case "autoCheckTimeoutSeconds":
			if err := json.Unmarshal(val, &cfg.AutoCheckTimeoutSeconds); err != nil {
				return nil, err
			}
		case "repoLocalTools":
			if err := json.Unmarshal(val, &cfg.RepoLocalTools); err != nil {
				return nil, err
			}
		case "editLoopThreshold":
			if err := json.Unmarshal(val, &cfg.EditLoopThreshold); err != nil {
				return nil, err
			}
		default:
			cfg.Extra[key] = val
		}
	}
	if len(cfg.Extra) == 0 {
		cfg.Extra = nil
	}
	return cfg, nil
}

func marshalVerifyConfig(cfg *SagittariusVerifyConfig) (json.RawMessage, error) {
	if cfg == nil {
		return nil, nil
	}
	obj := make(map[string]json.RawMessage)
	add := func(key string, v any) error {
		if isEmptyValue(v) {
			return nil
		}
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		obj[key] = b
		return nil
	}
	if err := add("suggestAfterWrite", cfg.SuggestAfterWrite); err != nil {
		return nil, err
	}
	if err := add("allowFix", cfg.AllowFix); err != nil {
		return nil, err
	}
	if err := add("autoCheckAfterWrite", cfg.AutoCheckAfterWrite); err != nil {
		return nil, err
	}
	if err := add("autoCheckModuleWide", cfg.AutoCheckModuleWide); err != nil {
		return nil, err
	}
	if err := add("autoCheckTimeoutSeconds", cfg.AutoCheckTimeoutSeconds); err != nil {
		return nil, err
	}
	if err := add("repoLocalTools", cfg.RepoLocalTools); err != nil {
		return nil, err
	}
	if err := add("editLoopThreshold", cfg.EditLoopThreshold); err != nil {
		return nil, err
	}
	for key, val := range cfg.Extra {
		obj[key] = val
	}
	if len(obj) == 0 {
		return json.RawMessage("{}"), nil
	}
	return json.Marshal(obj)
}

func unmarshalWebConfig(raw json.RawMessage) (*SagittariusWebConfig, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, fmt.Errorf("decode web config: %w", err)
	}
	cfg := &SagittariusWebConfig{Extra: make(map[string]json.RawMessage)}
	for key, val := range obj {
		switch key {
		case "searchEnabled":
			if err := json.Unmarshal(val, &cfg.SearchEnabled); err != nil {
				return nil, err
			}
		case "fetchEnabled":
			if err := json.Unmarshal(val, &cfg.FetchEnabled); err != nil {
				return nil, err
			}
		case "directWebFetch":
			if err := json.Unmarshal(val, &cfg.DirectWebFetch); err != nil {
				return nil, err
			}
		case "utilityModel":
			if err := json.Unmarshal(val, &cfg.UtilityModel); err != nil {
				return nil, err
			}
		case "retryFetchErrors":
			if err := json.Unmarshal(val, &cfg.RetryFetchErrors); err != nil {
				return nil, err
			}
		case "maxFetchBytes":
			if err := json.Unmarshal(val, &cfg.MaxFetchBytes); err != nil {
				return nil, err
			}
		default:
			cfg.Extra[key] = val
		}
	}
	return cfg, nil
}

func marshalWebConfig(cfg *SagittariusWebConfig) (json.RawMessage, error) {
	if cfg == nil {
		return nil, nil
	}
	obj := make(map[string]json.RawMessage)
	add := func(key string, v any) error {
		if isEmptyValue(v) {
			return nil
		}
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		obj[key] = b
		return nil
	}
	if err := add("searchEnabled", cfg.SearchEnabled); err != nil {
		return nil, err
	}
	if err := add("fetchEnabled", cfg.FetchEnabled); err != nil {
		return nil, err
	}
	if err := add("directWebFetch", cfg.DirectWebFetch); err != nil {
		return nil, err
	}
	if err := add("utilityModel", cfg.UtilityModel); err != nil {
		return nil, err
	}
	if err := add("retryFetchErrors", cfg.RetryFetchErrors); err != nil {
		return nil, err
	}
	if err := add("maxFetchBytes", cfg.MaxFetchBytes); err != nil {
		return nil, err
	}
	for key, val := range cfg.Extra {
		obj[key] = val
	}
	if len(obj) == 0 {
		return json.RawMessage("{}"), nil
	}
	return json.Marshal(obj)
}

func unmarshalEditConfig(raw json.RawMessage) (*SagittariusEditConfig, error) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, err
	}
	cfg := &SagittariusEditConfig{Extra: make(map[string]json.RawMessage)}
	for key, val := range obj {
		switch key {
		case "enabled":
			if err := json.Unmarshal(val, &cfg.Enabled); err != nil {
				return nil, err
			}
		default:
			cfg.Extra[key] = val
		}
	}
	return cfg, nil
}

// unmarshalEditorLSPSettings decodes sagittarius.editorLsp, keeping unknown
// keys in Extra so a newer build's fields survive a round trip.
func unmarshalEditorLSPSettings(raw json.RawMessage) (*EditorLSPSettings, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, fmt.Errorf("decode editorLsp config: %w", err)
	}
	cfg := &EditorLSPSettings{}
	for key, val := range obj {
		if key == "enabled" {
			if err := json.Unmarshal(val, &cfg.Enabled); err != nil {
				return nil, fmt.Errorf("decode editorLsp.enabled: %w", err)
			}
			continue
		}
		if cfg.Extra == nil {
			cfg.Extra = make(map[string]json.RawMessage)
		}
		cfg.Extra[key] = val
	}
	return cfg, nil
}

// marshalEditorLSPSettings encodes sagittarius.editorLsp, returning nil when
// nothing is set so an empty object is never written.
func marshalEditorLSPSettings(cfg *EditorLSPSettings) (json.RawMessage, error) {
	if cfg == nil {
		return nil, nil
	}
	obj := make(map[string]json.RawMessage, len(cfg.Extra)+1)
	for k, v := range cfg.Extra {
		obj[k] = v
	}
	if cfg.Enabled != nil {
		b, err := json.Marshal(*cfg.Enabled)
		if err != nil {
			return nil, fmt.Errorf("encode editorLsp.enabled: %w", err)
		}
		obj["enabled"] = b
	}
	if len(obj) == 0 {
		return nil, nil
	}
	b, err := json.Marshal(obj)
	if err != nil {
		return nil, fmt.Errorf("encode editorLsp config: %w", err)
	}
	return b, nil
}

func unmarshalSymbolsConfig(raw json.RawMessage) (*SagittariusSymbolsConfig, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, fmt.Errorf("decode symbols config: %w", err)
	}
	cfg := &SagittariusSymbolsConfig{Extra: make(map[string]json.RawMessage)}
	for key, val := range obj {
		switch key {
		case "enabled":
			if err := json.Unmarshal(val, &cfg.Enabled); err != nil {
				return nil, err
			}
		case "preferGopls":
			if err := json.Unmarshal(val, &cfg.PreferGopls); err != nil {
				return nil, err
			}
		default:
			cfg.Extra[key] = val
		}
	}
	if len(cfg.Extra) == 0 {
		cfg.Extra = nil
	}
	return cfg, nil
}

func marshalEditConfig(cfg *SagittariusEditConfig) ([]byte, error) {
	if cfg == nil {
		return nil, nil
	}
	obj := make(map[string]any)
	add := func(k string, v any) {
		if !isEmptyValue(v) {
			obj[k] = v
		}
	}
	add("enabled", cfg.Enabled)
	for k, v := range cfg.Extra {
		obj[k] = v
	}
	if len(obj) == 0 {
		return nil, nil
	}
	return json.Marshal(obj)
}

func marshalSymbolsConfig(cfg *SagittariusSymbolsConfig) (json.RawMessage, error) {
	if cfg == nil {
		return nil, nil
	}
	obj := make(map[string]json.RawMessage)
	add := func(key string, v any) error {
		if isEmptyValue(v) {
			return nil
		}
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		obj[key] = b
		return nil
	}
	if err := add("enabled", cfg.Enabled); err != nil {
		return nil, err
	}
	if err := add("preferGopls", cfg.PreferGopls); err != nil {
		return nil, err
	}
	for key, val := range cfg.Extra {
		obj[key] = val
	}
	if len(obj) == 0 {
		return json.RawMessage("{}"), nil
	}
	return json.Marshal(obj)
}

func unmarshalSagittarius(raw json.RawMessage) (*SagittariusSettings, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, fmt.Errorf("decode sagittarius section: %w", err)
	}
	s := &SagittariusSettings{Extra: make(map[string]json.RawMessage)}
	for key, val := range obj {
		switch key {
		case "defaultModel":
			if err := json.Unmarshal(val, &s.DefaultModel); err != nil {
				return nil, fmt.Errorf("decode sagittarius.defaultModel: %w", err)
			}
		case "defaultModels":
			if err := json.Unmarshal(val, &s.DefaultModels); err != nil {
				return nil, fmt.Errorf("decode sagittarius.defaultModels: %w", err)
			}
		case "defaultMode":
			if err := json.Unmarshal(val, &s.DefaultMode); err != nil {
				return nil, fmt.Errorf("decode sagittarius.defaultMode: %w", err)
			}
		case "modes":
			m, err := unmarshalModes(val)
			if err != nil {
				return nil, err
			}
			s.Modes = m
		case "subagents":
			sub, err := unmarshalSubagents(val)
			if err != nil {
				return nil, err
			}
			s.Subagents = sub
		case "mcp":
			m, err := unmarshalMCPConfig(val)
			if err != nil {
				return nil, err
			}
			s.MCP = m
		case "compression":
			u, err := unmarshalUtilityConfig(val)
			if err != nil {
				return nil, fmt.Errorf("decode sagittarius.compression: %w", err)
			}
			s.Compression = u
		case "tools":
			u, err := unmarshalUtilityConfig(val)
			if err != nil {
				return nil, fmt.Errorf("decode sagittarius.tools: %w", err)
			}
			s.Tools = u
		case "systemPrompt":
			sp, err := unmarshalSystemPromptConfig(val)
			if err != nil {
				return nil, fmt.Errorf("decode sagittarius.systemPrompt: %w", err)
			}
			s.SystemPrompt = sp
		case "snapshots":
			snap, err := unmarshalSnapshotConfig(val)
			if err != nil {
				return nil, fmt.Errorf("decode sagittarius.snapshots: %w", err)
			}
			s.Snapshots = snap
		case "verify":
			v, err := unmarshalVerifyConfig(val)
			if err != nil {
				return nil, fmt.Errorf("decode sagittarius.verify: %w", err)
			}
			s.Verify = v
		case "web":
			w, err := unmarshalWebConfig(val)
			if err != nil {
				return nil, fmt.Errorf("decode sagittarius.web: %w", err)
			}
			s.Web = w
		case "edit":
			ed, err := unmarshalEditConfig(val)
			if err != nil {
				return nil, fmt.Errorf("decode sagittarius.edit: %w", err)
			}
			s.Edit = ed
		case "symbols":
			sym, err := unmarshalSymbolsConfig(val)
			if err != nil {
				return nil, fmt.Errorf("decode sagittarius.symbols: %w", err)
			}
			s.Symbols = sym
		case "editorLsp":
			el, err := unmarshalEditorLSPSettings(val)
			if err != nil {
				return nil, fmt.Errorf("decode sagittarius.editorLsp: %w", err)
			}
			s.EditorLSP = el
		case "goal":
			g, err := unmarshalGoalConfig(val)
			if err != nil {
				return nil, fmt.Errorf("decode sagittarius.goal: %w", err)
			}
			s.Goal = g
		case "grill":
			g, err := unmarshalGrillConfig(val)
			if err != nil {
				return nil, fmt.Errorf("decode sagittarius.grill: %w", err)
			}
			s.Grill = g
		case "readOnly":
			var b bool
			if err := json.Unmarshal(val, &b); err != nil {
				return nil, fmt.Errorf("decode sagittarius.readOnly: %w", err)
			}
			s.ReadOnly = &b
		case "update":
			u, err := unmarshalUpdateConfig(val)
			if err != nil {
				return nil, err
			}
			s.Update = u
		case "sessions":
			sc, err := unmarshalSessionsConfig(val)
			if err != nil {
				return nil, err
			}
			s.Sessions = sc
		case "maxToolRounds":
			var n int
			if err := json.Unmarshal(val, &n); err != nil {
				return nil, fmt.Errorf("decode sagittarius.maxToolRounds: %w", err)
			}
			s.MaxToolRounds = &n
		case "modelSwitchConfirm":
			var b bool
			if err := json.Unmarshal(val, &b); err != nil {
				return nil, fmt.Errorf("decode sagittarius.modelSwitchConfirm: %w", err)
			}
			s.ModelSwitchConfirm = &b
		case "modelSwitchConfirmTokens":
			var n int
			if err := json.Unmarshal(val, &n); err != nil {
				return nil, fmt.Errorf("decode sagittarius.modelSwitchConfirmTokens: %w", err)
			}
			s.ModelSwitchConfirmTokens = &n
		case "contextLimitPreferDiscovered":
			var b bool
			if err := json.Unmarshal(val, &b); err != nil {
				return nil, fmt.Errorf("decode sagittarius.contextLimitPreferDiscovered: %w", err)
			}
			s.ContextLimitPreferDiscovered = &b
		case "scriptToolEnabled":
			var b bool
			if err := json.Unmarshal(val, &b); err != nil {
				return nil, fmt.Errorf("decode sagittarius.scriptToolEnabled: %w", err)
			}
			s.ScriptToolEnabled = &b
		case "scratchpadEnabled":
			var b bool
			if err := json.Unmarshal(val, &b); err != nil {
				return nil, fmt.Errorf("decode sagittarius.scratchpadEnabled: %w", err)
			}
			s.ScratchpadEnabled = &b
		case "skillsEnabled":
			var b bool
			if err := json.Unmarshal(val, &b); err != nil {
				return nil, fmt.Errorf("decode sagittarius.skillsEnabled: %w", err)
			}
			s.SkillsEnabled = &b
		case "memory":
			mc, err := unmarshalMemoryConfig(val)
			if err != nil {
				return nil, err
			}
			s.Memory = mc
		case "chat":
			c, err := unmarshalChatConfig(val)
			if err != nil {
				return nil, err
			}
			s.Chat = c
		case "debug":
			dc, err := unmarshalDebugConfig(val)
			if err != nil {
				return nil, err
			}
			s.Debug = dc
		default:
			if _, reserved := reservedSagittariusKeys[key]; reserved {
				continue
			}
			s.Extra[key] = val
		}
	}
	if len(s.Extra) == 0 {
		s.Extra = nil
	}
	if err := ValidateSagittariusSettings(s); err != nil {
		return nil, err
	}
	return s, nil
}

func marshalSagittarius(s *SagittariusSettings) (json.RawMessage, error) {
	if s == nil {
		return nil, nil
	}
	obj := make(map[string]json.RawMessage)
	add := func(key string, v any) error {
		if isEmptyValue(v) {
			return nil
		}
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		obj[key] = b
		return nil
	}
	if err := add("defaultModel", s.DefaultModel); err != nil {
		return nil, err
	}
	if err := add("defaultModels", s.DefaultModels); err != nil {
		return nil, err
	}
	if err := add("defaultMode", s.DefaultMode); err != nil {
		return nil, err
	}
	if s.Modes != nil {
		b, err := marshalModes(s.Modes)
		if err != nil {
			return nil, err
		}
		obj["modes"] = b
	}
	if s.Edit != nil {
		b, err := marshalEditConfig(s.Edit)
		if err == nil {
			obj["edit"] = b
		}
	}
	if s.Subagents != nil {
		b, err := marshalSubagents(s.Subagents)
		if err != nil {
			return nil, err
		}
		obj["subagents"] = b
	}
	if s.MCP != nil {
		b, err := marshalMCPConfig(s.MCP)
		if err != nil {
			return nil, err
		}
		obj["mcp"] = b
	}
	if s.Compression != nil {
		b, err := marshalUtilityConfig(s.Compression)
		if err != nil {
			return nil, err
		}
		obj["compression"] = b
	}
	if s.Tools != nil {
		b, err := marshalUtilityConfig(s.Tools)
		if err != nil {
			return nil, err
		}
		obj["tools"] = b
	}
	if s.SystemPrompt != nil {
		b, err := marshalSystemPromptConfig(s.SystemPrompt)
		if err != nil {
			return nil, err
		}
		obj["systemPrompt"] = b
	}
	if s.Snapshots != nil {
		b, err := marshalSnapshotConfig(s.Snapshots)
		if err != nil {
			return nil, err
		}
		obj["snapshots"] = b
	}
	if s.Verify != nil {
		b, err := marshalVerifyConfig(s.Verify)
		if err != nil {
			return nil, err
		}
		obj["verify"] = b
	}
	if s.Web != nil {
		b, err := marshalWebConfig(s.Web)
		if err != nil {
			return nil, err
		}
		obj["web"] = b
	}
	if s.Symbols != nil {
		b, err := marshalSymbolsConfig(s.Symbols)
		if err != nil {
			return nil, err
		}
		obj["symbols"] = b
	}
	if s.EditorLSP != nil {
		b, err := marshalEditorLSPSettings(s.EditorLSP)
		if err != nil {
			return nil, err
		}
		if len(b) > 0 {
			obj["editorLsp"] = b
		}
	}
	if s.Goal != nil {
		b, err := marshalGoalConfig(s.Goal)
		if err != nil {
			return nil, err
		}
		obj["goal"] = b
	}
	if s.Grill != nil {
		b, err := marshalGrillConfig(s.Grill)
		if err != nil {
			return nil, err
		}
		obj["grill"] = b
	}
	if err := add("readOnly", s.ReadOnly); err != nil {
		return nil, err
	}
	if s.Update != nil {
		b, err := marshalUpdateConfig(s.Update)
		if err != nil {
			return nil, err
		}
		obj["update"] = b
	}
	if s.Sessions != nil {
		b, err := marshalSessionsConfig(s.Sessions)
		if err != nil {
			return nil, err
		}
		obj["sessions"] = b
	}
	if err := add("maxToolRounds", s.MaxToolRounds); err != nil {
		return nil, err
	}
	if err := add("modelSwitchConfirm", s.ModelSwitchConfirm); err != nil {
		return nil, err
	}
	if err := add("modelSwitchConfirmTokens", s.ModelSwitchConfirmTokens); err != nil {
		return nil, err
	}
	if err := add("contextLimitPreferDiscovered", s.ContextLimitPreferDiscovered); err != nil {
		return nil, err
	}
	if err := add("scriptToolEnabled", s.ScriptToolEnabled); err != nil {
		return nil, err
	}
	if err := add("scratchpadEnabled", s.ScratchpadEnabled); err != nil {
		return nil, err
	}
	if err := add("skillsEnabled", s.SkillsEnabled); err != nil {
		return nil, err
	}
	if s.Memory != nil {
		b, err := marshalMemoryConfig(s.Memory)
		if err != nil {
			return nil, err
		}
		obj["memory"] = b
	}
	if s.Chat != nil {
		b, err := marshalChatConfig(s.Chat)
		if err != nil {
			return nil, err
		}
		obj["chat"] = b
	}
	if s.Debug != nil {
		b, err := marshalDebugConfig(s.Debug)
		if err != nil {
			return nil, err
		}
		obj["debug"] = b
	}
	for key, val := range s.Extra {
		obj[key] = val
	}
	if len(obj) == 0 {
		return json.RawMessage("{}"), nil
	}
	return json.Marshal(obj)
}

func unmarshalGoalConfig(raw json.RawMessage) (*SagittariusGoalConfig, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, err
	}
	c := &SagittariusGoalConfig{Extra: make(map[string]json.RawMessage)}
	for key, val := range obj {
		switch key {
		case "maxTurns":
			var n int
			if err := json.Unmarshal(val, &n); err != nil {
				return nil, err
			}
			c.MaxTurns = &n
		case "evaluatorProvider":
			if err := json.Unmarshal(val, &c.EvaluatorProvider); err != nil {
				return nil, err
			}
		case "evaluatorModel":
			if err := json.Unmarshal(val, &c.EvaluatorModel); err != nil {
				return nil, err
			}
		case "evaluatorTimeout":
			var n int
			if err := json.Unmarshal(val, &n); err != nil {
				return nil, err
			}
			c.EvaluatorTimeout = &n
		case "defaultBudget":
			var n int
			if err := json.Unmarshal(val, &n); err != nil {
				return nil, err
			}
			c.DefaultBudget = &n
		default:
			c.Extra[key] = val
		}
	}
	if len(c.Extra) == 0 {
		c.Extra = nil
	}
	return c, nil
}

func marshalGoalConfig(c *SagittariusGoalConfig) (json.RawMessage, error) {
	if c == nil {
		return nil, nil
	}
	obj := make(map[string]json.RawMessage)
	if c.MaxTurns != nil {
		b, err := json.Marshal(*c.MaxTurns)
		if err != nil {
			return nil, err
		}
		obj["maxTurns"] = b
	}
	if c.EvaluatorProvider != "" {
		b, err := json.Marshal(c.EvaluatorProvider)
		if err != nil {
			return nil, err
		}
		obj["evaluatorProvider"] = b
	}
	if c.EvaluatorModel != "" {
		b, err := json.Marshal(c.EvaluatorModel)
		if err != nil {
			return nil, err
		}
		obj["evaluatorModel"] = b
	}
	if c.EvaluatorTimeout != nil {
		b, err := json.Marshal(*c.EvaluatorTimeout)
		if err != nil {
			return nil, err
		}
		obj["evaluatorTimeout"] = b
	}
	if c.DefaultBudget != nil {
		b, err := json.Marshal(*c.DefaultBudget)
		if err != nil {
			return nil, err
		}
		obj["defaultBudget"] = b
	}
	for key, val := range c.Extra {
		obj[key] = val
	}
	if len(obj) == 0 {
		return json.RawMessage("{}"), nil
	}
	return json.Marshal(obj)
}

func unmarshalGrillConfig(raw json.RawMessage) (*SagittariusGrillConfig, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, err
	}
	c := &SagittariusGrillConfig{Extra: make(map[string]json.RawMessage)}
	for key, val := range obj {
		switch key {
		case "specDir":
			if err := json.Unmarshal(val, &c.SpecDir); err != nil {
				return nil, err
			}
		case "maxQuestions":
			var n int
			if err := json.Unmarshal(val, &n); err != nil {
				return nil, err
			}
			c.MaxQuestions = &n
		case "recommend":
			var b bool
			if err := json.Unmarshal(val, &b); err != nil {
				return nil, err
			}
			c.Recommend = &b
		default:
			c.Extra[key] = val
		}
	}
	if len(c.Extra) == 0 {
		c.Extra = nil
	}
	return c, nil
}

func marshalGrillConfig(c *SagittariusGrillConfig) (json.RawMessage, error) {
	if c == nil {
		return nil, nil
	}
	obj := make(map[string]json.RawMessage)
	if c.SpecDir != "" {
		b, err := json.Marshal(c.SpecDir)
		if err != nil {
			return nil, err
		}
		obj["specDir"] = b
	}
	if c.MaxQuestions != nil {
		b, err := json.Marshal(*c.MaxQuestions)
		if err != nil {
			return nil, err
		}
		obj["maxQuestions"] = b
	}
	if c.Recommend != nil {
		b, err := json.Marshal(*c.Recommend)
		if err != nil {
			return nil, err
		}
		obj["recommend"] = b
	}
	for key, val := range c.Extra {
		obj[key] = val
	}
	if len(obj) == 0 {
		return json.RawMessage("{}"), nil
	}
	return json.Marshal(obj)
}

func unmarshalUpdateConfig(data []byte) (*SagittariusUpdateConfig, error) {
	var c SagittariusUpdateConfig
	c.Extra = make(map[string]json.RawMessage)
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("decode sagittarius.update: %w", err)
	}
	for key, val := range raw {
		switch key {
		case "autoCheck":
			var b bool
			if err := json.Unmarshal(val, &b); err != nil {
				return nil, fmt.Errorf("decode sagittarius.update.autoCheck: %w", err)
			}
			c.AutoCheck = &b
		default:
			c.Extra[key] = val
		}
	}
	if len(c.Extra) == 0 {
		c.Extra = nil
	}
	return &c, nil
}

func marshalUpdateConfig(c *SagittariusUpdateConfig) (json.RawMessage, error) {
	if c == nil {
		return nil, nil
	}
	obj := make(map[string]json.RawMessage)
	if c.AutoCheck != nil {
		b, err := json.Marshal(*c.AutoCheck)
		if err != nil {
			return nil, err
		}
		obj["autoCheck"] = b
	}
	for key, val := range c.Extra {
		obj[key] = val
	}
	if len(obj) == 0 {
		return json.RawMessage("{}"), nil
	}
	return json.Marshal(obj)
}

func unmarshalSessionsConfig(data []byte) (*SagittariusSessionsConfig, error) {
	var c SagittariusSessionsConfig
	c.Extra = make(map[string]json.RawMessage)
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("decode sagittarius.sessions: %w", err)
	}
	for key, val := range raw {
		switch key {
		case "autoTitle":
			var s string
			if err := json.Unmarshal(val, &s); err != nil {
				return nil, fmt.Errorf("decode sagittarius.sessions.autoTitle: %w", err)
			}
			c.AutoTitle = &s
		case "recordReasoning":
			var b bool
			if err := json.Unmarshal(val, &b); err != nil {
				return nil, fmt.Errorf("decode sagittarius.sessions.recordReasoning: %w", err)
			}
			c.RecordReasoning = &b
		default:
			c.Extra[key] = val
		}
	}
	if len(c.Extra) == 0 {
		c.Extra = nil
	}
	return &c, nil
}

func unmarshalMemoryConfig(data []byte) (*SagittariusMemoryConfig, error) {
	var c SagittariusMemoryConfig
	c.Extra = make(map[string]json.RawMessage)
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("decode sagittarius.memory: %w", err)
	}
	for key, val := range raw {
		switch key {
		case "maxRunes":
			var n int
			if err := json.Unmarshal(val, &n); err != nil {
				return nil, fmt.Errorf("decode sagittarius.memory.maxRunes: %w", err)
			}
			c.MaxRunes = &n
		default:
			c.Extra[key] = val
		}
	}
	if len(c.Extra) == 0 {
		c.Extra = nil
	}
	return &c, nil
}

func unmarshalDebugConfig(data []byte) (*SagittariusDebugConfig, error) {
	var c SagittariusDebugConfig
	c.Extra = make(map[string]json.RawMessage)
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("decode sagittarius.debug: %w", err)
	}
	for key, val := range raw {
		switch key {
		case "assertPromptCache":
			var b bool
			if err := json.Unmarshal(val, &b); err != nil {
				return nil, fmt.Errorf("decode sagittarius.debug.assertPromptCache: %w", err)
			}
			c.AssertPromptCache = &b
		default:
			c.Extra[key] = val
		}
	}
	if len(c.Extra) == 0 {
		c.Extra = nil
	}
	return &c, nil
}

func marshalDebugConfig(c *SagittariusDebugConfig) (json.RawMessage, error) {
	if c == nil {
		return nil, nil
	}
	obj := make(map[string]json.RawMessage)
	if c.AssertPromptCache != nil {
		b, err := json.Marshal(*c.AssertPromptCache)
		if err != nil {
			return nil, err
		}
		obj["assertPromptCache"] = b
	}
	for key, val := range c.Extra {
		obj[key] = val
	}
	if len(obj) == 0 {
		return json.RawMessage("{}"), nil
	}
	return json.Marshal(obj)
}

func marshalMemoryConfig(c *SagittariusMemoryConfig) (json.RawMessage, error) {
	if c == nil {
		return nil, nil
	}
	obj := make(map[string]json.RawMessage)
	if c.MaxRunes != nil {
		b, err := json.Marshal(*c.MaxRunes)
		if err != nil {
			return nil, err
		}
		obj["maxRunes"] = b
	}
	for key, val := range c.Extra {
		obj[key] = val
	}
	if len(obj) == 0 {
		return json.RawMessage("{}"), nil
	}
	return json.Marshal(obj)
}

func marshalSessionsConfig(c *SagittariusSessionsConfig) (json.RawMessage, error) {
	if c == nil {
		return nil, nil
	}
	obj := make(map[string]json.RawMessage)
	if c.AutoTitle != nil {
		b, err := json.Marshal(*c.AutoTitle)
		if err != nil {
			return nil, err
		}
		obj["autoTitle"] = b
	}
	if c.RecordReasoning != nil {
		b, err := json.Marshal(*c.RecordReasoning)
		if err != nil {
			return nil, err
		}
		obj["recordReasoning"] = b
	}
	for key, val := range c.Extra {
		obj[key] = val
	}
	if len(obj) == 0 {
		return json.RawMessage("{}"), nil
	}
	return json.Marshal(obj)
}

func unmarshalChatConfig(raw json.RawMessage) (*SagittariusChatConfig, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, fmt.Errorf("decode sagittarius.chat: %w", err)
	}
	c := &SagittariusChatConfig{Extra: make(map[string]json.RawMessage)}
	for key, val := range obj {
		switch key {
		case "googleChat":
			gc, err := unmarshalGoogleChatConfig(val)
			if err != nil {
				return nil, err
			}
			c.GoogleChat = gc
		default:
			c.Extra[key] = val
		}
	}
	if len(c.Extra) == 0 {
		c.Extra = nil
	}
	return c, nil
}

func marshalChatConfig(c *SagittariusChatConfig) (json.RawMessage, error) {
	if c == nil {
		return nil, nil
	}
	obj := make(map[string]json.RawMessage)
	if c.GoogleChat != nil {
		b, err := marshalGoogleChatConfig(c.GoogleChat)
		if err != nil {
			return nil, err
		}
		obj["googleChat"] = b
	}
	for key, val := range c.Extra {
		obj[key] = val
	}
	if len(obj) == 0 {
		return json.RawMessage("{}"), nil
	}
	return json.Marshal(obj)
}

func unmarshalGoogleChatConfig(raw json.RawMessage) (*SagittariusGoogleChatConfig, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, fmt.Errorf("decode sagittarius.chat.googleChat: %w", err)
	}
	c := &SagittariusGoogleChatConfig{Extra: make(map[string]json.RawMessage)}
	for key, val := range obj {
		switch key {
		case "enabled":
			var b bool
			if err := json.Unmarshal(val, &b); err != nil {
				return nil, fmt.Errorf("decode enabled: %w", err)
			}
			c.Enabled = &b
		case "spaceId":
			var s string
			if err := json.Unmarshal(val, &s); err != nil {
				return nil, fmt.Errorf("decode spaceId: %w", err)
			}
			c.SpaceID = s
		case "authorizedUsers":
			var users []string
			if err := json.Unmarshal(val, &users); err != nil {
				return nil, fmt.Errorf("decode authorizedUsers: %w", err)
			}
			c.AuthorizedUsers = users
		case "projectId":
			var s string
			if err := json.Unmarshal(val, &s); err != nil {
				return nil, fmt.Errorf("decode projectId: %w", err)
			}
			c.ProjectID = s
		case "subscriptionId":
			var s string
			if err := json.Unmarshal(val, &s); err != nil {
				return nil, fmt.Errorf("decode subscriptionId: %w", err)
			}
			c.SubscriptionID = s
		case "credentialsFile":
			var s string
			if err := json.Unmarshal(val, &s); err != nil {
				return nil, fmt.Errorf("decode credentialsFile: %w", err)
			}
			c.CredentialsFile = s
		case "maxResultRunes":
			var n int
			if err := json.Unmarshal(val, &n); err != nil {
				return nil, fmt.Errorf("decode maxResultRunes: %w", err)
			}
			c.MaxResultRunes = &n
		case "confirmTimeout":
			var n int
			if err := json.Unmarshal(val, &n); err != nil {
				return nil, fmt.Errorf("decode confirmTimeout: %w", err)
			}
			c.ConfirmTimeout = &n
		default:
			c.Extra[key] = val
		}
	}
	if len(c.Extra) == 0 {
		c.Extra = nil
	}
	return c, nil
}

func marshalGoogleChatConfig(c *SagittariusGoogleChatConfig) (json.RawMessage, error) {
	if c == nil {
		return nil, nil
	}
	obj := make(map[string]json.RawMessage)
	add := func(key string, v any) error {
		if isEmptyValue(v) {
			return nil
		}
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		obj[key] = b
		return nil
	}
	if err := add("enabled", c.Enabled); err != nil {
		return nil, err
	}
	if err := add("spaceId", c.SpaceID); err != nil {
		return nil, err
	}
	if len(c.AuthorizedUsers) > 0 {
		b, err := json.Marshal(c.AuthorizedUsers)
		if err != nil {
			return nil, err
		}
		obj["authorizedUsers"] = b
	}
	if err := add("projectId", c.ProjectID); err != nil {
		return nil, err
	}
	if err := add("subscriptionId", c.SubscriptionID); err != nil {
		return nil, err
	}
	if err := add("credentialsFile", c.CredentialsFile); err != nil {
		return nil, err
	}
	if err := add("maxResultRunes", c.MaxResultRunes); err != nil {
		return nil, err
	}
	if err := add("confirmTimeout", c.ConfirmTimeout); err != nil {
		return nil, err
	}
	for key, val := range c.Extra {
		obj[key] = val
	}
	if len(obj) == 0 {
		return json.RawMessage("{}"), nil
	}
	return json.Marshal(obj)
}
