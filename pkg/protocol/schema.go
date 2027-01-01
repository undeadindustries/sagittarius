package protocol

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
)

// GenerateSchema produces the canonical JSON Schema (Draft 2020-12) for the
// Protocol v2 wire types using only the Go standard library.
func GenerateSchema() ([]byte, error) {
	roots := []reflect.Type{
		reflect.TypeFor[InitializeParams](),
		reflect.TypeFor[InitializeResult](),
		reflect.TypeFor[PrincipalInfo](),
		reflect.TypeFor[DaemonDescriptor](),
		reflect.TypeFor[TCPListenerInfo](),
		reflect.TypeFor[DaemonShutdownParams](),
		reflect.TypeFor[DaemonShutdownResult](),
		reflect.TypeFor[DaemonTLSReloadResult](),
		reflect.TypeFor[AppCheckUpdateResult](),
		reflect.TypeFor[ProjectListResult](),
		reflect.TypeFor[ProjectOpenParams](),
		reflect.TypeFor[ProjectCreateParams](),
		reflect.TypeFor[ProjectForgetParams](),
		reflect.TypeFor[ProjectSetRunAsParams](),
		reflect.TypeFor[ProjectSetRunAsResult](),
		reflect.TypeFor[PermissionErrorData](),
		reflect.TypeFor[SessionDeleteParams](),
		reflect.TypeFor[SessionArchiveParams](),
		reflect.TypeFor[SessionListParams](),
		reflect.TypeFor[SessionListResult](),
		reflect.TypeFor[CheckpointSummary](),
		reflect.TypeFor[SessionNewParams](),
		reflect.TypeFor[SessionResumeParams](),
		reflect.TypeFor[SessionForkParams](),
		reflect.TypeFor[SessionForkResult](),
		reflect.TypeFor[SessionRewindParams](),
		reflect.TypeFor[SessionRewindResult](),
		reflect.TypeFor[TurnAnchor](),
		reflect.TypeFor[SessionPromoteParams](),
		reflect.TypeFor[SessionPromoteResult](),
		reflect.TypeFor[SessionHandle](),
		reflect.TypeFor[SessionAttachParams](),
		reflect.TypeFor[SessionAttachResult](),
		reflect.TypeFor[SessionIDParams](),
		reflect.TypeFor[SessionSnapshotResult](),
		reflect.TypeFor[SessionSnapshotParams](),
		reflect.TypeFor[SessionHistoryParams](),
		reflect.TypeFor[SessionHistoryResult](),
		reflect.TypeFor[TranscriptTool](),
		reflect.TypeFor[ContentBlock](),
		reflect.TypeFor[PromptParams](),
		reflect.TypeFor[PromptResult](),
		reflect.TypeFor[CancelParams](),
		reflect.TypeFor[PauseParams](),
		reflect.TypeFor[PauseResult](),
		reflect.TypeFor[ResumePausedParams](),
		reflect.TypeFor[InteractionPayload](),
		reflect.TypeFor[InteractionRespondParams](),
		reflect.TypeFor[InteractionRespondResult](),
		reflect.TypeFor[OpsListResult](),
		reflect.TypeFor[OpsInvokeParams](),
		reflect.TypeFor[OpsInvokeResult](),
		reflect.TypeFor[UpdateSudoInfo](),
		reflect.TypeFor[CompleteParams](),
		reflect.TypeFor[CompleteResult](),
		reflect.TypeFor[SettingsSchemaResult](),
		reflect.TypeFor[SettingsGetParams](),
		reflect.TypeFor[SettingsGetResult](),
		reflect.TypeFor[SettingsSetParams](),
		reflect.TypeFor[SettingsClearParams](),
		reflect.TypeFor[SettingsWriteResult](),
		reflect.TypeFor[OKResult](),
		reflect.TypeFor[SessionYoloResult](),
		reflect.TypeFor[ShellInputParams](),
		reflect.TypeFor[SubagentCancelParams](),
		reflect.TypeFor[ProvidersListResult](),
		reflect.TypeFor[ProvidersSwitchParams](),
		reflect.TypeFor[ProvidersSaveCustomParams](),
		reflect.TypeFor[ProvidersSaveCustomResult](),
		reflect.TypeFor[ProvidersRemoveCustomParams](),
		reflect.TypeFor[ProvidersSecretParams](),
		reflect.TypeFor[ProvidersSettingParams](),
		reflect.TypeFor[ProvidersIDParams](),
		reflect.TypeFor[ProvidersDiscoverResult](),
		reflect.TypeFor[ProvidersCurateParams](),
		reflect.TypeFor[ProvidersCurateResult](),
		reflect.TypeFor[ProvidersTestResult](),
		reflect.TypeFor[OnboardingPrepareParams](),
		reflect.TypeFor[OnboardingPrepareResult](),
		reflect.TypeFor[OnboardingCompleteParams](),
		reflect.TypeFor[ModelsListResult](),
		reflect.TypeFor[ModelsSelectParams](),
		reflect.TypeFor[ModelsSelectResult](),
		reflect.TypeFor[ModelsSettingParams](),
		reflect.TypeFor[ReasoningCycleResult](),
		reflect.TypeFor[ModesGetResult](),
		reflect.TypeFor[ModesSetParams](),
		reflect.TypeFor[PlanCard](),
		reflect.TypeFor[PlanGetParams](),
		reflect.TypeFor[PlanGetResult](),
		reflect.TypeFor[PlanSaveParams](),
		reflect.TypeFor[PlanSaveResult](),
		reflect.TypeFor[PlanComment](),
		reflect.TypeFor[PlanRespondParams](),
		reflect.TypeFor[PlanRespondResult](),
		reflect.TypeFor[TeamConfigureParams](),
		reflect.TypeFor[TeamConfigureResult](),
		reflect.TypeFor[TeamTakeOverParams](),
		reflect.TypeFor[TeamTakeOverResult](),
		reflect.TypeFor[GoogleChatSetParams](),
		reflect.TypeFor[GoogleChatStatusResult](),
		reflect.TypeFor[MCPListResult](),
		reflect.TypeFor[MCPSaveParams](),
		reflect.TypeFor[MCPNameParams](),
		reflect.TypeFor[MCPToggleParams](),
		reflect.TypeFor[MCPOAuthStartParams](),
		reflect.TypeFor[MCPOAuthStartResult](),
		reflect.TypeFor[MCPOAuthWaitParams](),
		reflect.TypeFor[MCPOAuthCompleteParams](),
		reflect.TypeFor[MCPOAuthCancelParams](),
		reflect.TypeFor[MCPOAuthLogoutParams](),
		reflect.TypeFor[ToolsListResult](),
		reflect.TypeFor[ToolsToggleParams](),
		reflect.TypeFor[PromptsListResult](),
		reflect.TypeFor[PromptsGetParams](),
		reflect.TypeFor[PromptsGetResult](),
		reflect.TypeFor[PromptsSelectParams](),
		reflect.TypeFor[PromptsSelectResult](),
		reflect.TypeFor[PromptsSaveParams](),
		reflect.TypeFor[PromptsDeleteParams](),
		reflect.TypeFor[MemoryGetResult](),
		reflect.TypeFor[MemoryMutateParams](),
		reflect.TypeFor[HooksListResult](),
		reflect.TypeFor[HooksMutateParams](),
		reflect.TypeFor[CatalogGetResult](),
		reflect.TypeFor[CatalogReloadParams](),
		reflect.TypeFor[BgProcListResult](),
		reflect.TypeFor[BgProcPIDParams](),
		reflect.TypeFor[BgProcOutputResult](),
		reflect.TypeFor[HostInitializeParams](),
		reflect.TypeFor[HostInitializeResult](),
		reflect.TypeFor[HostEnvResult](),
		reflect.TypeFor[HostLookPathParams](),
		reflect.TypeFor[HostLookPathResult](),
		reflect.TypeFor[HostPathParams](),
		reflect.TypeFor[HostFileInfo](),
		reflect.TypeFor[HostReadDirResult](),
		reflect.TypeFor[HostEvalSymlinksResult](),
		reflect.TypeFor[HostReadParams](),
		reflect.TypeFor[HostReadResult](),
		reflect.TypeFor[HostWriteBeginParams](),
		reflect.TypeFor[HostWriteBeginResult](),
		reflect.TypeFor[HostWriteChunkParams](),
		reflect.TypeFor[HostUploadIDParams](),
		reflect.TypeFor[HostMkdirAllParams](),
		reflect.TypeFor[HostRenameParams](),
		reflect.TypeFor[HostWalkParams](),
		reflect.TypeFor[HostWalkResult](),
		reflect.TypeFor[HostFSWatchParams](),
		reflect.TypeFor[HostFSWatchResult](),
		reflect.TypeFor[HostSymbolTag](),
		reflect.TypeFor[HostSymbolsFindParams](),
		reflect.TypeFor[HostSymbolsFindResult](),
		reflect.TypeFor[HostProcStartParams](),
		reflect.TypeFor[HostProcStartResult](),
		reflect.TypeFor[HostProcWriteParams](),
		reflect.TypeFor[HostProcIDParams](),
		reflect.TypeFor[HostProcResizeParams](),
		reflect.TypeFor[HostProcSignalParams](),
		reflect.TypeFor[HostProcSignalResult](),
		reflect.TypeFor[HostProcWaitResult](),
		reflect.TypeFor[HostProcAckParams](),
		reflect.TypeFor[HostEvent](),
		reflect.TypeFor[RemoteListResult](),
		reflect.TypeFor[RemoteSaveParams](),
		reflect.TypeFor[RemoteDiscoverGCPParams](),
		reflect.TypeFor[RemoteDiscoverGCPResult](),
		reflect.TypeFor[RemoteImportComputeINIParams](),
		reflect.TypeFor[RemoteImportComputeINIResult](),
		reflect.TypeFor[RemoteIDParams](),
		reflect.TypeFor[RemoteTestResult](),
		reflect.TypeFor[RemoteProvisionParams](),
		reflect.TypeFor[RemoteProvisionResult](),
		reflect.TypeFor[RemoteSkewData](),
		reflect.TypeFor[RemoteBrowseParams](),
		reflect.TypeFor[RemoteBrowseResult](),
		reflect.TypeFor[FSRef](),
		reflect.TypeFor[FSEntry](),
		reflect.TypeFor[FSListParams](),
		reflect.TypeFor[FSListResult](),
		reflect.TypeFor[FSStatParams](),
		reflect.TypeFor[FSStatResult](),
		reflect.TypeFor[FSStatBatchParams](),
		reflect.TypeFor[FSStatBatchResult](),
		reflect.TypeFor[FSReadParams](),
		reflect.TypeFor[FSReadResult](),
		reflect.TypeFor[FSIndexParams](),
		reflect.TypeFor[FSIndexResult](),
		reflect.TypeFor[FSGitStatusParams](),
		reflect.TypeFor[FSGitStatusEntry](),
		reflect.TypeFor[FSGitStatusResult](),
		reflect.TypeFor[FSGitDiffParams](),
		reflect.TypeFor[FSGitDiffFile](),
		reflect.TypeFor[FSGitDiffResult](),
		reflect.TypeFor[FSGitBranchesParams](),
		reflect.TypeFor[FSGitBranch](),
		reflect.TypeFor[FSGitBranchesResult](),
		reflect.TypeFor[FSGitCheckoutParams](),
		reflect.TypeFor[FSGitCheckoutResult](),
		reflect.TypeFor[FSCreateParams](),
		reflect.TypeFor[FSCreateResult](),
		reflect.TypeFor[FSWriteParams](),
		reflect.TypeFor[FSConflictData](),
		reflect.TypeFor[FSWriteResult](),
		reflect.TypeFor[FSRenameParams](),
		reflect.TypeFor[FSRenameResult](),
		reflect.TypeFor[FSCopyParams](),
		reflect.TypeFor[FSCopyResult](),
		reflect.TypeFor[FSCopyAcrossTrashedItem](),
		reflect.TypeFor[FSCopyAcrossParams](),
		reflect.TypeFor[FSCopyAcrossResult](),
		reflect.TypeFor[FSTrashParams](),
		reflect.TypeFor[FSTrashedItem](),
		reflect.TypeFor[FSTrashResult](),
		reflect.TypeFor[FSRestoreParams](),
		reflect.TypeFor[FSRestoredItem](),
		reflect.TypeFor[FSRestoreResult](),
		reflect.TypeFor[FSTrashListParams](),
		reflect.TypeFor[FSTrashEntry](),
		reflect.TypeFor[FSTrashListResult](),
		reflect.TypeFor[FSTrashPurgeParams](),
		reflect.TypeFor[FSTrashPurgeResult](),
		reflect.TypeFor[FSWriteBeginParams](),
		reflect.TypeFor[FSWriteBeginResult](),
		reflect.TypeFor[FSWriteChunkParams](),
		reflect.TypeFor[FSWriteCommitParams](),
		reflect.TypeFor[FSWriteCommitResult](),
		reflect.TypeFor[FSWriteAbortParams](),
		reflect.TypeFor[FSWatchParams](),
		reflect.TypeFor[FSWatchResult](),
		reflect.TypeFor[FSUnwatchParams](),
		reflect.TypeFor[DiffLine](),
		reflect.TypeFor[DiffHunk](),
		reflect.TypeFor[ChangeFile](),
		reflect.TypeFor[ChangeTurn](),
		reflect.TypeFor[ChangesListParams](),
		reflect.TypeFor[ChangesListResult](),
		reflect.TypeFor[ChangesDiffParams](),
		reflect.TypeFor[ChangesDiffResult](),
		reflect.TypeFor[ChangesRejectParams](),
		reflect.TypeFor[ChangesRejectResult](),
		reflect.TypeFor[ChangesRejectTurnParams](),
		reflect.TypeFor[ChangesRejectTurnResult](),
		reflect.TypeFor[ChangesAcceptParams](),
		reflect.TypeFor[ChangesAcceptResult](),
		reflect.TypeFor[ChangesUndoParams](),
		reflect.TypeFor[ChangesUndoResult](),
		reflect.TypeFor[TerminalInfo](),
		reflect.TypeFor[TerminalCreateParams](),
		reflect.TypeFor[TerminalCreateResult](),
		reflect.TypeFor[TerminalListParams](),
		reflect.TypeFor[TerminalListResult](),
		reflect.TypeFor[TerminalAttachParams](),
		reflect.TypeFor[TerminalAttachResult](),
		reflect.TypeFor[TerminalIDParams](),
		reflect.TypeFor[TerminalWriteParams](),
		reflect.TypeFor[TerminalResizeParams](),
		reflect.TypeFor[TerminalRenameParams](),
		reflect.TypeFor[TerminalAckParams](),
		reflect.TypeFor[LSPStartParams](),
		reflect.TypeFor[LSPStartResult](),
		reflect.TypeFor[LSPSendParams](),
		reflect.TypeFor[LSPStopParams](),
		reflect.TypeFor[Event](),
	}

	defs := make(map[string]any)
	visited := make(map[reflect.Type]bool)
	for _, r := range roots {
		buildStructDefs(r, defs, visited)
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

	for f := range t.Fields() {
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
	slices.Sort(required)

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
	name, opts, hasOpts := strings.Cut(tag, ",")
	if name == "" {
		name = f.Name
	}
	if hasOpts {
		for opt := range strings.SplitSeq(opts, ",") {
			if opt == "omitempty" || opt == "omitzero" {
				omitEmpty = true
			}
		}
	}
	return name, omitEmpty, false
}
