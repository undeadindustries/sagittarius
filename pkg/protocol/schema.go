package protocol

import (
	"encoding/json"
	"reflect"
	"sort"
	"strings"
)

// GenerateSchema produces the canonical JSON Schema (Draft 2020-12) for the
// Protocol v2 wire types using only the Go standard library.
func GenerateSchema() ([]byte, error) {
	roots := []any{
		InitializeParams{},
		InitializeResult{},
		PrincipalInfo{},
		DaemonDescriptor{},
		TCPListenerInfo{},
		DaemonShutdownParams{},
		DaemonShutdownResult{},
		DaemonTLSReloadResult{},
		AppCheckUpdateResult{},
		ProjectListResult{},
		ProjectOpenParams{},
		ProjectCreateParams{},
		ProjectForgetParams{},
		ProjectSetRunAsParams{},
		ProjectSetRunAsResult{},
		PermissionErrorData{},
		SessionDeleteParams{},
		SessionArchiveParams{},
		SessionListParams{},
		SessionListResult{},
		CheckpointSummary{},
		SessionNewParams{},
		SessionResumeParams{},
		SessionForkParams{},
		SessionForkResult{},
		SessionPromoteParams{},
		SessionPromoteResult{},
		SessionHandle{},
		SessionAttachParams{},
		SessionAttachResult{},
		SessionIDParams{},
		SessionSnapshotResult{},
		SessionSnapshotParams{},
		SessionHistoryParams{},
		SessionHistoryResult{},
		TranscriptTool{},
		ContentBlock{},
		PromptParams{},
		PromptResult{},
		CancelParams{},
		InteractionPayload{},
		InteractionRespondParams{},
		InteractionRespondResult{},
		OpsListResult{},
		OpsInvokeParams{},
		OpsInvokeResult{},
		UpdateSudoInfo{},
		CompleteParams{},
		CompleteResult{},
		SettingsSchemaResult{},
		SettingsGetParams{},
		SettingsGetResult{},
		SettingsSetParams{},
		SettingsClearParams{},
		SettingsWriteResult{},
		OKResult{},
		SessionYoloResult{},
		ShellInputParams{},
		SubagentCancelParams{},
		ProvidersListResult{},
		ProvidersSwitchParams{},
		ProvidersSaveCustomParams{},
		ProvidersSaveCustomResult{},
		ProvidersRemoveCustomParams{},
		ProvidersSecretParams{},
		ProvidersSettingParams{},
		ProvidersIDParams{},
		ProvidersDiscoverResult{},
		ProvidersCurateParams{},
		ProvidersCurateResult{},
		ProvidersTestResult{},
		OnboardingPrepareParams{},
		OnboardingPrepareResult{},
		OnboardingCompleteParams{},
		ModelsListResult{},
		ModelsSelectParams{},
		ModelsSelectResult{},
		ModelsSettingParams{},
		ReasoningCycleResult{},
		ModesGetResult{},
		ModesSetParams{},
		PlanCard{},
		PlanGetParams{},
		PlanGetResult{},
		PlanComment{},
		PlanRespondParams{},
		PlanRespondResult{},
		MCPListResult{},
		MCPSaveParams{},
		MCPNameParams{},
		MCPToggleParams{},
		MCPOAuthStartParams{},
		MCPOAuthStartResult{},
		MCPOAuthWaitParams{},
		MCPOAuthCompleteParams{},
		MCPOAuthCancelParams{},
		MCPOAuthLogoutParams{},
		ToolsListResult{},
		ToolsToggleParams{},
		PromptsListResult{},
		PromptsGetParams{},
		PromptsGetResult{},
		PromptsSelectParams{},
		PromptsSelectResult{},
		PromptsSaveParams{},
		PromptsDeleteParams{},
		MemoryGetResult{},
		MemoryMutateParams{},
		HooksListResult{},
		HooksMutateParams{},
		CatalogGetResult{},
		CatalogReloadParams{},
		BgProcListResult{},
		BgProcPIDParams{},
		BgProcOutputResult{},
		HostInitializeParams{},
		HostInitializeResult{},
		HostEnvResult{},
		HostLookPathParams{},
		HostLookPathResult{},
		HostPathParams{},
		HostFileInfo{},
		HostReadDirResult{},
		HostEvalSymlinksResult{},
		HostReadParams{},
		HostReadResult{},
		HostWriteBeginParams{},
		HostWriteBeginResult{},
		HostWriteChunkParams{},
		HostUploadIDParams{},
		HostMkdirAllParams{},
		HostRenameParams{},
		HostWalkParams{},
		HostWalkResult{},
		HostFSWatchParams{},
		HostFSWatchResult{},
		HostSymbolTag{},
		HostSymbolsFindParams{},
		HostSymbolsFindResult{},
		HostProcStartParams{},
		HostProcStartResult{},
		HostProcWriteParams{},
		HostProcIDParams{},
		HostProcResizeParams{},
		HostProcSignalParams{},
		HostProcSignalResult{},
		HostProcWaitResult{},
		HostProcAckParams{},
		HostEvent{},
		RemoteListResult{},
		RemoteSaveParams{},
		RemoteDiscoverGCPParams{},
		RemoteDiscoverGCPResult{},
		RemoteImportComputeINIParams{},
		RemoteImportComputeINIResult{},
		RemoteIDParams{},
		RemoteTestResult{},
		RemoteProvisionParams{},
		RemoteProvisionResult{},
		RemoteSkewData{},
		RemoteBrowseParams{},
		RemoteBrowseResult{},
		FSRef{},
		FSEntry{},
		FSListParams{},
		FSListResult{},
		FSStatParams{},
		FSStatResult{},
		FSStatBatchParams{},
		FSStatBatchResult{},
		FSReadParams{},
		FSReadResult{},
		FSIndexParams{},
		FSIndexResult{},
		FSGitStatusParams{},
		FSGitStatusEntry{},
		FSGitStatusResult{},
		FSGitDiffParams{},
		FSGitDiffFile{},
		FSGitDiffResult{},
		FSGitBranchesParams{},
		FSGitBranch{},
		FSGitBranchesResult{},
		FSGitCheckoutParams{},
		FSGitCheckoutResult{},
		FSCreateParams{},
		FSCreateResult{},
		FSWriteParams{},
		FSConflictData{},
		FSWriteResult{},
		FSRenameParams{},
		FSRenameResult{},
		FSCopyParams{},
		FSCopyResult{},
		FSCopyAcrossTrashedItem{},
		FSCopyAcrossParams{},
		FSCopyAcrossResult{},
		FSTrashParams{},
		FSTrashedItem{},
		FSTrashResult{},
		FSRestoreParams{},
		FSRestoredItem{},
		FSRestoreResult{},
		FSTrashListParams{},
		FSTrashEntry{},
		FSTrashListResult{},
		FSTrashPurgeParams{},
		FSTrashPurgeResult{},
		FSWriteBeginParams{},
		FSWriteBeginResult{},
		FSWriteChunkParams{},
		FSWriteCommitParams{},
		FSWriteCommitResult{},
		FSWriteAbortParams{},
		FSWatchParams{},
		FSWatchResult{},
		FSUnwatchParams{},
		DiffLine{},
		DiffHunk{},
		ChangeFile{},
		ChangeTurn{},
		ChangesListParams{},
		ChangesListResult{},
		ChangesDiffParams{},
		ChangesDiffResult{},
		ChangesRejectParams{},
		ChangesRejectResult{},
		ChangesRejectTurnParams{},
		ChangesRejectTurnResult{},
		ChangesAcceptParams{},
		ChangesAcceptResult{},
		ChangesUndoParams{},
		ChangesUndoResult{},
		TerminalInfo{},
		TerminalCreateParams{},
		TerminalCreateResult{},
		TerminalListParams{},
		TerminalListResult{},
		TerminalAttachParams{},
		TerminalAttachResult{},
		TerminalIDParams{},
		TerminalWriteParams{},
		TerminalResizeParams{},
		TerminalRenameParams{},
		TerminalAckParams{},
		LSPStartParams{},
		LSPStartResult{},
		LSPSendParams{},
		LSPStopParams{},
		Event{},
	}

	defs := make(map[string]any)
	visited := make(map[reflect.Type]bool)
	for _, r := range roots {
		buildStructDefs(reflect.TypeOf(r), defs, visited)
	}

	doc := map[string]any{
		"$schema":         "https://json-schema.org/draft/2020-12/schema",
		"$id":             "https://undeadindustries.com/sagittarius/protocol/v2.json",
		"title":           "Sagittarius Session and ToolHost Protocol v2",
		"protocolVersion": ProtocolVersion,
		"$defs":           defs,
	}
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

func buildStructDefs(t reflect.Type, defs map[string]any, visited map[reflect.Type]bool) {
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct || t.Name() == "" || visited[t] {
		return
	}
	visited[t] = true

	props := make(map[string]any)
	var required []string

	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		jsonName, omitEmpty, skip := parseJSONTag(f)
		if skip {
			continue
		}
		props[jsonName] = schemaForType(f.Type, defs, visited)
		if !omitEmpty && f.Type.Kind() != reflect.Pointer {
			required = append(required, jsonName)
		}
	}
	sort.Strings(required)

	obj := map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"properties":           props,
	}
	if len(required) > 0 {
		obj["required"] = required
	}
	defs[t.Name()] = obj
}

func schemaForType(t reflect.Type, defs map[string]any, visited map[reflect.Type]bool) map[string]any {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.String:
		return map[string]any{"type": "string"}
	case reflect.Bool:
		return map[string]any{"type": "boolean"}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return map[string]any{"type": "integer"}
	case reflect.Float32, reflect.Float64:
		return map[string]any{"type": "number"}
	case reflect.Slice:
		if t.Elem().Kind() == reflect.Uint8 {
			return map[string]any{
				"type":            "string",
				"contentEncoding": "base64",
			}
		}
		return map[string]any{
			"type":  "array",
			"items": schemaForType(t.Elem(), defs, visited),
		}
	case reflect.Map:
		return map[string]any{
			"type":                 "object",
			"additionalProperties": schemaForType(t.Elem(), defs, visited),
		}
	case reflect.Struct:
		if t.Name() != "" {
			buildStructDefs(t, defs, visited)
			return map[string]any{"$ref": "#/$defs/" + t.Name()}
		}
		return map[string]any{"type": "object"}
	default:
		return map[string]any{}
	}
}

func parseJSONTag(f reflect.StructField) (name string, omitEmpty, skip bool) {
	tag := f.Tag.Get("json")
	if tag == "-" {
		return "", false, true
	}
	parts := strings.Split(tag, ",")
	name = parts[0]
	if name == "" {
		name = f.Name
	}
	for _, opt := range parts[1:] {
		if opt == "omitempty" {
			omitEmpty = true
		}
	}
	return name, omitEmpty, false
}
