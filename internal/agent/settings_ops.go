package agent

import (
	"context"
	"fmt"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/credentials"
	"github.com/undeadindustries/sagittarius/internal/ui/settingsdialog"
)

// ListScopedSettings returns the curated settings rows for scope on docs,
// populating secret status synchronously when ctx allows.
func ListScopedSettings(ctx context.Context, docs *config.Documents, scope config.SettingScope) []settingsdialog.SettingEntry {
	rows := listSettings(docs, scope)
	for i := range rows {
		if rows[i].Kind == settingsdialog.KindSecret && rows[i].Key == braveAPIKeySetting {
			st, err := credentials.BraveAPIKeyStatus(ctx)
			rows[i].StatusText = describeBraveKey(st, err)
		}
	}
	return rows
}

// ApplyScopedSetting writes a single setting (or write-only secret) to scope on
// docs with optional optimistic version check ifVersion (0 skips check),
// returning the updated scope version.
func ApplyScopedSetting(ctx context.Context, docs *config.Documents, scope config.SettingScope, ifVersion uint64, key, value string) (uint64, error) {
	if key == braveAPIKeySetting {
		if err := credentials.SetBraveAPIKey(ctx, value); err != nil {
			return 0, err
		}
		if docs != nil {
			return docs.GlobalVersion(), nil
		}
		return 0, nil
	}
	if docs == nil {
		return 0, fmt.Errorf("settings not loaded")
	}
	switch scope {
	case config.ScopeGlobal:
		if err := docs.MutateGlobalIfVersion(ifVersion, func(target *config.Settings) error {
			return applySettingValue(target, key, value)
		}); err != nil {
			return 0, err
		}
		return docs.GlobalVersion(), nil
	case config.ScopeProject:
		if config.IsGlobalOnlySettingKey(key) {
			return 0, fmt.Errorf("setting %q is global-only and cannot be set in project settings", key)
		}
		if err := docs.MutateProjectIfVersion(ifVersion, func(project, _ *config.Settings) error {
			return applySettingValue(project, key, value)
		}); err != nil {
			return 0, err
		}
		return docs.ProjectVersion(), nil
	default:
		return 0, fmt.Errorf("unknown setting scope %d", scope)
	}
}

// ClearScopedSetting clears a single setting from scope on docs (or deletes a
// write-only secret) with optional optimistic version check ifVersion.
func ClearScopedSetting(ctx context.Context, docs *config.Documents, scope config.SettingScope, ifVersion uint64, key string) (uint64, error) {
	if key == braveAPIKeySetting {
		if err := credentials.DeleteBraveAPIKey(ctx); err != nil {
			return 0, err
		}
		if docs != nil {
			return docs.GlobalVersion(), nil
		}
		return 0, nil
	}
	if docs == nil {
		return 0, fmt.Errorf("settings not loaded")
	}
	switch scope {
	case config.ScopeGlobal:
		if err := docs.MutateGlobalIfVersion(ifVersion, func(target *config.Settings) error {
			return clearSettingValue(target, key)
		}); err != nil {
			return 0, err
		}
		return docs.GlobalVersion(), nil
	case config.ScopeProject:
		if config.IsGlobalOnlySettingKey(key) {
			return 0, fmt.Errorf("setting %q is global-only and cannot be cleared in project settings", key)
		}
		if err := docs.MutateProjectIfVersion(ifVersion, func(project, _ *config.Settings) error {
			return clearSettingValue(project, key)
		}); err != nil {
			return 0, err
		}
		return docs.ProjectVersion(), nil
	default:
		return 0, fmt.Errorf("unknown setting scope %d", scope)
	}
}
