package client

import (
	"context"

	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

// SessionYolo toggles session yolo mode (Alt+Y) and returns the new approval
// state and status snapshot.
func (c *Client) SessionYolo(ctx context.Context, sessionID string) (*protocol.SessionYoloResult, error) {
	var out protocol.SessionYoloResult
	if err := c.conn.Call(ctx, protocol.MethodSessionYolo, protocol.SessionIDParams{SessionID: sessionID}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ShellInput writes interactive keystrokes and/or focus changes into an active
// shell PTY tool call.
func (c *Client) ShellInput(ctx context.Context, p protocol.ShellInputParams) error {
	return c.conn.Call(ctx, protocol.MethodShellInput, p, nil)
}

// SubagentCancel cancels a running subagent tool call.
func (c *Client) SubagentCancel(ctx context.Context, sessionID, toolCallID string) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.conn.Call(ctx, protocol.MethodSubagentCancel, protocol.SubagentCancelParams{
		SessionID:  sessionID,
		ToolCallID: toolCallID,
	}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ProvidersList returns all configured providers, scoped settings, and vendor
// presets.
func (c *Client) ProvidersList(ctx context.Context, sessionID string) (*protocol.ProvidersListResult, error) {
	var out protocol.ProvidersListResult
	if err := c.conn.Call(ctx, protocol.MethodProvidersList, protocol.SessionIDParams{SessionID: sessionID}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ProvidersSwitch sets the active provider in Scope and returns refreshed
// status.
func (c *Client) ProvidersSwitch(ctx context.Context, p protocol.ProvidersSwitchParams) (*protocol.StatusSnapshot, error) {
	var out protocol.StatusSnapshot
	if err := c.conn.Call(ctx, protocol.MethodProvidersSwitch, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ProvidersSaveCustom creates or updates a custom provider definition.
func (c *Client) ProvidersSaveCustom(ctx context.Context, p protocol.ProvidersSaveCustomParams) (*protocol.ProvidersSaveCustomResult, error) {
	var out protocol.ProvidersSaveCustomResult
	if err := c.conn.Call(ctx, protocol.MethodProvidersSaveCustom, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ProvidersRemoveCustom deletes a custom provider definition.
func (c *Client) ProvidersRemoveCustom(ctx context.Context, sessionID, providerID string) error {
	return c.conn.Call(ctx, protocol.MethodProvidersRemoveCustom, protocol.ProvidersRemoveCustomParams{
		SessionID:  sessionID,
		ProviderID: providerID,
	}, nil)
}

// ProvidersSecret stores or clears a write-only provider credential.
func (c *Client) ProvidersSecret(ctx context.Context, p protocol.ProvidersSecretParams) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.conn.Call(ctx, protocol.MethodProvidersSecret, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ProvidersSetting mutates or clears a provider setting, model, or system
// prompt preset.
func (c *Client) ProvidersSetting(ctx context.Context, p protocol.ProvidersSettingParams) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.conn.Call(ctx, protocol.MethodProvidersSetting, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ProvidersDiscover queries live chat models from a provider endpoint.
func (c *Client) ProvidersDiscover(ctx context.Context, sessionID, providerID string) (*protocol.ProvidersDiscoverResult, error) {
	var out protocol.ProvidersDiscoverResult
	if err := c.conn.Call(ctx, protocol.MethodProvidersDiscover, protocol.ProvidersIDParams{
		SessionID:  sessionID,
		ProviderID: providerID,
	}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ProvidersCurate persists the curated active-model set for a provider and
// returns any coerced live model and refreshed session status.
func (c *Client) ProvidersCurate(ctx context.Context, p protocol.ProvidersCurateParams) (*protocol.ProvidersCurateResult, error) {
	var out protocol.ProvidersCurateResult
	if err := c.conn.Call(ctx, protocol.MethodProvidersCurate, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ProvidersTest executes a live connection check against providerID.
func (c *Client) ProvidersTest(ctx context.Context, sessionID, providerID string) (*protocol.ProvidersTestResult, error) {
	var out protocol.ProvidersTestResult
	if err := c.conn.Call(ctx, protocol.MethodProvidersTest, protocol.ProvidersIDParams{
		SessionID:  sessionID,
		ProviderID: providerID,
	}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// OnboardingPrepare provisions a provider during first-run setup.
func (c *Client) OnboardingPrepare(ctx context.Context, p protocol.OnboardingPrepareParams) (*protocol.OnboardingPrepareResult, error) {
	var out protocol.OnboardingPrepareResult
	if err := c.conn.Call(ctx, protocol.MethodOnboardingPrepare, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// OnboardingComplete finishes first-run setup with the selected provider and
// model.
func (c *Client) OnboardingComplete(ctx context.Context, p protocol.OnboardingCompleteParams) (*protocol.SessionHandle, error) {
	var out protocol.SessionHandle
	if err := c.conn.Call(ctx, protocol.MethodOnboardingComplete, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ModelsList returns all activated (provider, model) pairs and their settings.
func (c *Client) ModelsList(ctx context.Context, sessionID string) (*protocol.ModelsListResult, error) {
	var out protocol.ModelsListResult
	if err := c.conn.Call(ctx, protocol.MethodModelsList, protocol.SessionIDParams{SessionID: sessionID}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ModelsSelect switches the live provider and model in Scope.
func (c *Client) ModelsSelect(ctx context.Context, p protocol.ModelsSelectParams) (*protocol.ModelsSelectResult, error) {
	var out protocol.ModelsSelectResult
	if err := c.conn.Call(ctx, protocol.MethodModelsSelect, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ModelsSetting sets or clears a per-model override in Scope.
func (c *Client) ModelsSetting(ctx context.Context, p protocol.ModelsSettingParams) error {
	return c.conn.Call(ctx, protocol.MethodModelsSetting, p, nil)
}

// ReasoningCycle steps the active model's reasoning effort (Alt+R).
func (c *Client) ReasoningCycle(ctx context.Context, sessionID string) (*protocol.ReasoningCycleResult, error) {
	var out protocol.ReasoningCycleResult
	if err := c.conn.Call(ctx, protocol.MethodReasoningCycle, protocol.SessionIDParams{SessionID: sessionID}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ModesGet returns current mode and subagent routing overrides.
func (c *Client) ModesGet(ctx context.Context, sessionID string) (*protocol.ModesGetResult, error) {
	var out protocol.ModesGetResult
	if err := c.conn.Call(ctx, protocol.MethodModesGet, protocol.SessionIDParams{SessionID: sessionID}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// PlanGet reads a plan file from the session's active plans directory (or
// legacy/team plan paths) via the owning Host.
func (c *Client) PlanGet(ctx context.Context, sessionID, planPath string) (*protocol.PlanGetResult, error) {
	var out protocol.PlanGetResult
	if err := c.conn.Call(ctx, protocol.MethodPlanGet, protocol.PlanGetParams{
		SessionID: sessionID,
		Path:      planPath,
	}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// PlanSave writes updated Markdown content to a validated plan file.
func (c *Client) PlanSave(ctx context.Context, params protocol.PlanSaveParams) (*protocol.PlanSaveResult, error) {
	var out protocol.PlanSaveResult
	if err := c.conn.Call(ctx, protocol.MethodPlanSave, params, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// PlanRespond submits a "proceed" or "feedback" response to a presented plan.
func (c *Client) PlanRespond(ctx context.Context, params protocol.PlanRespondParams) (*protocol.PlanRespondResult, error) {
	var out protocol.PlanRespondResult
	if err := c.conn.Call(ctx, protocol.MethodPlanRespond, params, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// TeamConfigure updates Team Lead workspace grants, attached chats, released
// members, or plan-before-edits settings.
func (c *Client) TeamConfigure(ctx context.Context, params protocol.TeamConfigureParams) (*protocol.TeamConfigureResult, error) {
	var out protocol.TeamConfigureResult
	if err := c.conn.Call(ctx, protocol.MethodTeamConfigure, params, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// TeamTakeOver revokes Team Lead control over a leased member session or
// unlocks a project workspace.
func (c *Client) TeamTakeOver(ctx context.Context, params protocol.TeamTakeOverParams) (*protocol.TeamTakeOverResult, error) {
	var out protocol.TeamTakeOverResult
	if err := c.conn.Call(ctx, protocol.MethodTeamTakeOver, params, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GoogleChatStatus returns the daemon's Google Chat bridge status and active
// bridged session.
func (c *Client) GoogleChatStatus(ctx context.Context) (*protocol.GoogleChatStatusResult, error) {
	var out protocol.GoogleChatStatusResult
	if err := c.conn.Call(ctx, protocol.MethodGoogleChatStatus, struct{}{}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GoogleChatSet enables or disables the daemon's 1:1 Google Chat DM bridge on
// params.SessionID.
func (c *Client) GoogleChatSet(ctx context.Context, params protocol.GoogleChatSetParams) (*protocol.GoogleChatStatusResult, error) {
	var out protocol.GoogleChatStatusResult
	if err := c.conn.Call(ctx, protocol.MethodGoogleChatSet, params, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ModesSet sets, clears, or resets a mode or subagent routing override.
func (c *Client) ModesSet(ctx context.Context, p protocol.ModesSetParams) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.conn.Call(ctx, protocol.MethodModesSet, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// MCPList returns all configured MCP servers and their editable forms.
func (c *Client) MCPList(ctx context.Context, sessionID string) (*protocol.MCPListResult, error) {
	var out protocol.MCPListResult
	if err := c.conn.Call(ctx, protocol.MethodMCPList, protocol.SessionIDParams{SessionID: sessionID}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// MCPSave adds or updates an MCP server.
func (c *Client) MCPSave(ctx context.Context, p protocol.MCPSaveParams) error {
	return c.conn.Call(ctx, protocol.MethodMCPSave, p, nil)
}

// MCPRemove deletes an MCP server from settings.
func (c *Client) MCPRemove(ctx context.Context, sessionID, name string) error {
	return c.conn.Call(ctx, protocol.MethodMCPRemove, protocol.MCPNameParams{
		SessionID: sessionID,
		Name:      name,
	}, nil)
}

// MCPToggle enables or disables an MCP server.
func (c *Client) MCPToggle(ctx context.Context, p protocol.MCPToggleParams) error {
	return c.conn.Call(ctx, protocol.MethodMCPToggle, p, nil)
}

// MCPReload reconnects MCP servers and rediscovers their tools.
func (c *Client) MCPReload(ctx context.Context, sessionID string) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.conn.Call(ctx, protocol.MethodMCPReload, protocol.SessionIDParams{SessionID: sessionID}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// MCPOAuthStart initiates an interactive OAuth 2.1 flow for an HTTP/SSE MCP server.
func (c *Client) MCPOAuthStart(ctx context.Context, sessionID, name string) (*protocol.MCPOAuthStartResult, error) {
	var out protocol.MCPOAuthStartResult
	if err := c.conn.Call(ctx, protocol.MethodMCPOAuthStart, protocol.MCPOAuthStartParams{
		SessionID: sessionID,
		Name:      name,
	}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// MCPOAuthWait awaits completion of an initiated MCP OAuth 2.1 flow.
func (c *Client) MCPOAuthWait(ctx context.Context, sessionID, flowID string) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.conn.Call(ctx, protocol.MethodMCPOAuthWait, protocol.MCPOAuthWaitParams{
		SessionID: sessionID,
		FlowID:    flowID,
	}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// MCPOAuthComplete completes a pending MCP OAuth 2.1 flow with a pasted callback URL.
func (c *Client) MCPOAuthComplete(ctx context.Context, sessionID, flowID, callbackURL string) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.conn.Call(ctx, protocol.MethodMCPOAuthComplete, protocol.MCPOAuthCompleteParams{
		SessionID:   sessionID,
		FlowID:      flowID,
		CallbackURL: callbackURL,
	}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// MCPOAuthCancel cancels an in-flight MCP OAuth 2.1 flow.
func (c *Client) MCPOAuthCancel(ctx context.Context, sessionID, flowID string) error {
	return c.conn.Call(ctx, protocol.MethodMCPOAuthCancel, protocol.MCPOAuthCancelParams{
		SessionID: sessionID,
		FlowID:    flowID,
	}, nil)
}

// MCPOAuthLogout clears stored OAuth tokens for name and reloads MCP servers.
func (c *Client) MCPOAuthLogout(ctx context.Context, sessionID, name string) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.conn.Call(ctx, protocol.MethodMCPOAuthLogout, protocol.MCPOAuthLogoutParams{
		SessionID: sessionID,
		Name:      name,
	}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ToolsList returns built-in tools and per-server MCP tools.
func (c *Client) ToolsList(ctx context.Context, sessionID string) (*protocol.ToolsListResult, error) {
	var out protocol.ToolsListResult
	if err := c.conn.Call(ctx, protocol.MethodToolsList, protocol.SessionIDParams{SessionID: sessionID}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ToolsToggle updates enabled and/or readOnly filters for one MCP tool.
func (c *Client) ToolsToggle(ctx context.Context, p protocol.ToolsToggleParams) error {
	return c.conn.Call(ctx, protocol.MethodToolsToggle, p, nil)
}

// ToolsReload refreshes MCP tool discovery and the runner registry.
func (c *Client) ToolsReload(ctx context.Context, sessionID string) error {
	return c.conn.Call(ctx, protocol.MethodToolsReload, protocol.SessionIDParams{SessionID: sessionID}, nil)
}

// PromptsList returns built-in presets, custom prompt names, and the active ID.
func (c *Client) PromptsList(ctx context.Context, sessionID string) (*protocol.PromptsListResult, error) {
	var out protocol.PromptsListResult
	if err := c.conn.Call(ctx, protocol.MethodPromptsList, protocol.SessionIDParams{SessionID: sessionID}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// PromptsGet loads a saved custom prompt body for editing.
func (c *Client) PromptsGet(ctx context.Context, sessionID, name string) (*protocol.PromptsGetResult, error) {
	var out protocol.PromptsGetResult
	if err := c.conn.Call(ctx, protocol.MethodPromptsGet, protocol.PromptsGetParams{
		SessionID: sessionID,
		Name:      name,
	}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// PromptsSelect selects or clears a built-in preset or custom prompt in Scope.
func (c *Client) PromptsSelect(ctx context.Context, p protocol.PromptsSelectParams) (*protocol.PromptsSelectResult, error) {
	var out protocol.PromptsSelectResult
	if err := c.conn.Call(ctx, protocol.MethodPromptsSelect, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// PromptsSave creates, updates, imports, or renames a custom system prompt.
func (c *Client) PromptsSave(ctx context.Context, p protocol.PromptsSaveParams) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.conn.Call(ctx, protocol.MethodPromptsSave, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// PromptsDelete deletes a custom system prompt.
func (c *Client) PromptsDelete(ctx context.Context, sessionID, name string) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.conn.Call(ctx, protocol.MethodPromptsDelete, protocol.PromptsDeleteParams{
		SessionID: sessionID,
		Name:      name,
	}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// MemoryGet returns MEMORY.md entries, per-file rune usage, standing session
// constraints, and the session read-only posture.
func (c *Client) MemoryGet(ctx context.Context, sessionID string) (*protocol.MemoryGetResult, error) {
	var out protocol.MemoryGetResult
	if err := c.conn.Call(ctx, protocol.MethodMemoryGet, protocol.SessionIDParams{SessionID: sessionID}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// MemoryMutate performs a MEMORY.md, standing constraint, or read-only action.
func (c *Client) MemoryMutate(ctx context.Context, p protocol.MemoryMutateParams) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.conn.Call(ctx, protocol.MethodMemoryMutate, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// HooksList returns global hooks enablement and all loaded lifecycle hooks.
func (c *Client) HooksList(ctx context.Context, sessionID string) (*protocol.HooksListResult, error) {
	var out protocol.HooksListResult
	if err := c.conn.Call(ctx, protocol.MethodHooksList, protocol.SessionIDParams{SessionID: sessionID}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// HooksMutate performs a lifecycle hooks toggle, trust, reload, or test action.
func (c *Client) HooksMutate(ctx context.Context, p protocol.HooksMutateParams) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.conn.Call(ctx, protocol.MethodHooksMutate, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CatalogGet returns discovered skills and local agents for sessionID.
func (c *Client) CatalogGet(ctx context.Context, sessionID string) (*protocol.CatalogGetResult, error) {
	var out protocol.CatalogGetResult
	if err := c.conn.Call(ctx, protocol.MethodCatalogGet, protocol.SessionIDParams{SessionID: sessionID}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CatalogReload reloads discovered skills, local agents, or both.
func (c *Client) CatalogReload(ctx context.Context, sessionID, target string) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.conn.Call(ctx, protocol.MethodCatalogReload, protocol.CatalogReloadParams{
		SessionID: sessionID,
		Target:    target,
	}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// BgProcList returns background shell processes tracked by sessionID.
func (c *Client) BgProcList(ctx context.Context, sessionID string) (*protocol.BgProcListResult, error) {
	var out protocol.BgProcListResult
	if err := c.conn.Call(ctx, protocol.MethodBgProcList, protocol.SessionIDParams{SessionID: sessionID}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// BgProcOutput returns the tail log output of PID.
func (c *Client) BgProcOutput(ctx context.Context, sessionID string, pid int) (*protocol.BgProcOutputResult, error) {
	var out protocol.BgProcOutputResult
	if err := c.conn.Call(ctx, protocol.MethodBgProcOutput, protocol.BgProcPIDParams{
		SessionID: sessionID,
		PID:       pid,
	}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// BgProcKill terminates PID's process group.
func (c *Client) BgProcKill(ctx context.Context, sessionID string, pid int) error {
	return c.conn.Call(ctx, protocol.MethodBgProcKill, protocol.BgProcPIDParams{
		SessionID: sessionID,
		PID:       pid,
	}, nil)
}
