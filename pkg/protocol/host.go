package protocol

// ToolHostChunkBytes is the maximum raw byte slice carried in one host/fs.read
// or host/fs.writeChunk call (1 MiB, keeping base64 JSON well below the 8 MiB
// NDJSON frame cap).
const ToolHostChunkBytes = 1024 * 1024

// ToolHostStreamCreditBytes is the initial per-stream byte window granted to a
// remote process before backpressure pauses host-side pipe/PTY draining.
const ToolHostStreamCreditBytes = 1024 * 1024

// ToolHost capability identifiers advertised in HostInitializeResult.
const (
	HostCapFSWalk      = "fs.walk"
	HostCapFSWatch     = "fs.watch"
	HostCapSymbolsFind = "symbols.find"
	HostCapProcPTY     = "proc.pty"
)

// HostPolicy conveys client-configured workspace boundary rules to the proxy
// server. The proxy applies these only as a ceiling and never widens its own
// --root confinement.
type HostPolicy struct {
	BoundaryEnforced bool     `json:"boundaryEnforced"`
	AllowedRoots     []string `json:"allowedRoots,omitempty"`
	ProtectedGlobs   []string `json:"protectedGlobs,omitempty"`
	// ProjectDirName propagates the workspace's configured project metadata
	// directory name (for example ".agent", defaulting to ".sagittarius") so
	// remote `sagittarius proxy` confinement and trash guards protect the
	// active project folder alongside ".sagittarius".
	ProjectDirName string `json:"projectDirName,omitempty"`
}

// HostInfoPayload describes the remote host OS, user home, and tool presence.
type HostInfoPayload struct {
	OS        string `json:"os"`
	Arch      string `json:"arch"`
	Kernel    string `json:"kernel,omitempty"`
	Hostname  string `json:"hostname,omitempty"`
	Shell     string `json:"shell,omitempty"`
	Home      string `json:"home,omitempty"`
	GlobalDir string `json:"globalDir,omitempty"`
	TempDir   string `json:"tempDir,omitempty"`
	User      string `json:"user,omitempty"`
	Root      string `json:"root,omitempty"`
	HasGit    bool   `json:"hasGit,omitempty"`
	HasRg     bool   `json:"hasRg,omitempty"`
}

// HostInitializeParams opens a ToolHost session on `sagittarius proxy`.
type HostInitializeParams struct {
	Role             string     `json:"role"`
	ProtocolVersions []int      `json:"protocolVersions"`
	ClientVersion    string     `json:"clientVersion,omitempty"`
	Policy           HostPolicy `json:"policy"`
}

// HostInitializeResult is returned by `sagittarius proxy` on host/initialize.
type HostInitializeResult struct {
	ProtocolVersion int             `json:"protocolVersion"`
	HostVersion     string          `json:"hostVersion"`
	Capabilities    []string        `json:"capabilities,omitempty"`
	Info            HostInfoPayload `json:"info"`
}

// HostEnvResult returns the remote login-shell environment snapshot.
type HostEnvResult struct {
	Env []string `json:"env"`
}

// HostLookPathParams resolves an executable name against Env on the remote host.
type HostLookPathParams struct {
	Env  []string `json:"env,omitempty"`
	Name string   `json:"name"`
}

// HostLookPathResult returns the resolved executable path.
type HostLookPathResult struct {
	Path string `json:"path"`
}

// HostPathParams names a single filesystem path on the remote host.
type HostPathParams struct {
	Path string `json:"path"`
}

// HostFileInfo serializes fs.FileInfo across JSON-RPC.
type HostFileInfo struct {
	Name    string `json:"name"`
	Size    int64  `json:"size"`
	Mode    uint32 `json:"mode"`
	ModUnix int64  `json:"modUnix"`
	ModNano int64  `json:"modNano,omitempty"`
	IsDir   bool   `json:"isDir"`
	Symlink bool   `json:"symlink,omitempty"`
}

// HostReadDirResult returns directory entries for host/fs.readDir.
type HostReadDirResult struct {
	Entries []HostFileInfo `json:"entries"`
}

// HostEvalSymlinksResult returns the symlink-resolved path.
type HostEvalSymlinksResult struct {
	Path string `json:"path"`
}

// HostReadParams reads a bounded chunk of Path starting at Offset.
type HostReadParams struct {
	Path   string `json:"path"`
	Offset int64  `json:"offset,omitempty"`
	Length int    `json:"length"`
}

// HostReadResult returns up to Length bytes and whether EOF was reached.
type HostReadResult struct {
	Data []byte `json:"data,omitempty"`
	EOF  bool   `json:"eof"`
}

// HostWriteBeginParams starts a staged atomic write to Path with Mode.
type HostWriteBeginParams struct {
	Path string `json:"path"`
	Mode uint32 `json:"mode"`
}

// HostWriteBeginResult returns the UploadID handle for subsequent chunks.
type HostWriteBeginResult struct {
	UploadID string `json:"uploadId"`
}

// HostWriteChunkParams appends Data to an open staged upload.
type HostWriteChunkParams struct {
	UploadID string `json:"uploadId"`
	Data     []byte `json:"data,omitempty"`
}

// HostUploadIDParams commits or aborts a staged upload.
type HostUploadIDParams struct {
	UploadID string `json:"uploadId"`
}

// HostMkdirAllParams creates Path and parents with Mode.
type HostMkdirAllParams struct {
	Path string `json:"path"`
	Mode uint32 `json:"mode"`
}

// HostRenameParams renames OldPath to NewPath atomically on the remote host.
type HostRenameParams struct {
	OldPath string `json:"oldPath"`
	NewPath string `json:"newPath"`
}

// HostWalkParams requests a batched workspace file walk on the remote host.
type HostWalkParams struct {
	Root       string   `json:"root"`
	SkipDirs   []string `json:"skipDirs,omitempty"`
	MaxEntries int      `json:"maxEntries,omitempty"`
}

// HostWalkResult returns forward-slashed paths relative to Root.
type HostWalkResult struct {
	Files []string `json:"files"`
}

// HostFSWatchParams configures focused workspace filesystem watching on a
// remote `sagittarius proxy` host.
type HostFSWatchParams struct {
	Dirs     []string `json:"dirs,omitempty"`
	Files    []string `json:"files,omitempty"`
	WatchGit bool     `json:"watchGit,omitempty"`
}

// HostFSWatchResult summarizes the active OS watches registered on the remote
// proxy host.
type HostFSWatchResult struct {
	WatchedDirs int  `json:"watchedDirs"`
	Partial     bool `json:"partial,omitempty"`
}

// HostSymbolTag mirrors symbols.Tag across JSON-RPC without importing internal/symbols.
type HostSymbolTag struct {
	Name     string `json:"name"`
	Kind     string `json:"kind"`
	Category string `json:"category,omitempty"`
	Language string `json:"language,omitempty"`
	Path     string `json:"path"`
	Line     int    `json:"line"`
	Column   int    `json:"column,omitempty"`
}

// HostSymbolsFindParams runs tree-sitter symbol extraction on the remote host.
type HostSymbolsFindParams struct {
	SearchPath string `json:"searchPath"`
	Symbol     string `json:"symbol,omitempty"`
	Kind       string `json:"kind,omitempty"`
	MaxResults int    `json:"maxResults,omitempty"`
}

// HostSymbolsFindResult returns extracted symbol tags.
type HostSymbolsFindResult struct {
	ScannedFiles int             `json:"scannedFiles"`
	Tags         []HostSymbolTag `json:"tags"`
	Truncated    bool            `json:"truncated,omitempty"`
}

// HostProcStartParams spawns a non-PTY or PTY child process on the remote host.
type HostProcStartParams struct {
	ProcID     string   `json:"procId,omitempty"`
	Path       string   `json:"path"`
	Args       []string `json:"args,omitempty"`
	Dir        string   `json:"dir,omitempty"`
	Env        []string `json:"env,omitempty"`
	PTY        bool     `json:"pty,omitempty"`
	Rows       uint16   `json:"rows,omitempty"`
	Cols       uint16   `json:"cols,omitempty"`
	StdinOpen  bool     `json:"stdinOpen,omitempty"`
	CaptureOut bool     `json:"captureOut,omitempty"`
	CaptureErr bool     `json:"captureErr,omitempty"`
}

// HostProcStartResult returns the proxy-assigned ProcID and OS PID.
type HostProcStartResult struct {
	ProcID string `json:"procId"`
	PID    int    `json:"pid"`
}

// HostProcWriteParams writes stdin/PTY input bytes to ProcID.
type HostProcWriteParams struct {
	ProcID string `json:"procId"`
	Data   []byte `json:"data"`
}

// HostProcIDParams targets an active remote process by ProcID.
type HostProcIDParams struct {
	ProcID string `json:"procId"`
}

// HostProcResizeParams updates the terminal dimensions of a PTY process.
type HostProcResizeParams struct {
	ProcID string `json:"procId"`
	Rows   uint16 `json:"rows"`
	Cols   uint16 `json:"cols"`
}

// HostProcSignalParams sends a signal (or signal 0 liveness probe) to a
// proxy-tracked ProcID or raw OS PID/PGID.
type HostProcSignalParams struct {
	ProcID string `json:"procId,omitempty"`
	PID    int    `json:"pid,omitempty"`
	PGID   int    `json:"pgid,omitempty"`
	Signal int    `json:"signal"`
	Group  bool   `json:"group,omitempty"`
}

// HostProcSignalResult reports liveness for signal-0 probes and general acknowledgement.
type HostProcSignalResult struct {
	OK    bool `json:"ok"`
	Alive bool `json:"alive,omitempty"`
}

// HostProcWaitResult returns the final exit status once ProcID terminates.
type HostProcWaitResult struct {
	ExitCode int    `json:"exitCode"`
	Error    string `json:"error,omitempty"`
}

// HostProcAckParams replenishes flow-control credit for Stream ("stdout",
// "stderr", or "pty") on ProcID.
type HostProcAckParams struct {
	ProcID string `json:"procId"`
	Stream string `json:"stream"`
	Bytes  int    `json:"bytes"`
}

// HostEvent is emitted by `sagittarius proxy` on NotifyEvent ("event") for
// streaming process output, exit notifications, and filesystem watch batches.
type HostEvent struct {
	Type       string   `json:"type"`
	ProcID     string   `json:"procId,omitempty"`
	Stream     string   `json:"stream,omitempty"`
	Data       []byte   `json:"data,omitempty"`
	ExitCode   int      `json:"exitCode,omitempty"`
	Paths      []string `json:"paths,omitempty"`
	GitChanged bool     `json:"gitChanged,omitempty"`
	Overflow   bool     `json:"overflow,omitempty"`
}

// GCPIAPConfig configures a native Google Cloud Identity-Aware Proxy (IAP)
// tunnel to a Compute Engine VM instance.
type GCPIAPConfig struct {
	Project         string `json:"project"`
	Zone            string `json:"zone,omitempty"`
	Instance        string `json:"instance"`
	Account         string `json:"account,omitempty"`
	SSHUser         string `json:"sshUser,omitempty"`
	NIC             string `json:"nic,omitempty"`
	CredentialsFile string `json:"credentialsFile,omitempty"`
}

// RemoteHostItem describes one configured SSH or GCP IAP host profile (plus
// optional discovered ~/.ssh/config aliases) in daemon remote/list responses.
type RemoteHostItem struct {
	ID                   string        `json:"id"`
	Transport            string        `json:"transport,omitempty"` // "ssh" | "gcp-iap"
	SSH                  string        `json:"ssh"`
	IAP                  *GCPIAPConfig `json:"iap,omitempty"`
	Port                 int           `json:"port,omitempty"`
	Label                string        `json:"label,omitempty"`
	DefaultRoot          string        `json:"defaultRoot,omitempty"`
	ProxyPath            string        `json:"proxyPath,omitempty"`
	Provisioning         string        `json:"provisioning,omitempty"`
	BrainRemoteEnabled   bool          `json:"brainRemoteEnabled,omitempty"`
	BrainRemoteConsented bool          `json:"brainRemoteConsented,omitempty"`
	State                string        `json:"state,omitempty"` // "idle" | "connecting" | "ready" | "reconnecting" | "down"
	LastError            string        `json:"lastError,omitempty"`
	RemoteOS             string        `json:"remoteOS,omitempty"`
	RemoteArch           string        `json:"remoteArch,omitempty"`
	RemoteVersion        string        `json:"remoteVersion,omitempty"`
}

// RemoteListResult returns configured remote host profiles and discovered SSH
// config aliases.
type RemoteListResult struct {
	Hosts      []RemoteHostItem `json:"hosts"`
	SSHAliases []string         `json:"sshAliases,omitempty"`
}

// RemoteSaveParams creates or updates a remote host profile in global settings.
type RemoteSaveParams struct {
	ID                 string        `json:"id"`
	Transport          string        `json:"transport,omitempty"` // "ssh" | "gcp-iap"
	SSH                string        `json:"ssh"`
	IAP                *GCPIAPConfig `json:"iap,omitempty"`
	Port               int           `json:"port,omitempty"`
	Label              string        `json:"label,omitempty"`
	DefaultRoot        string        `json:"defaultRoot,omitempty"`
	ProxyPath          string        `json:"proxyPath,omitempty"`
	Provisioning       string        `json:"provisioning,omitempty"`
	BrainRemoteEnabled *bool         `json:"brainRemoteEnabled,omitempty"`
	GrantBrainConsent  bool          `json:"grantBrainConsent,omitempty"`
	// CreateOnly makes remote/save reject the request when the target profile ID
	// (explicit or derived from SSH/instance) already exists, so "Add Host" forms
	// cannot silently overwrite an existing host configuration.
	CreateOnly bool `json:"createOnly,omitempty"`
}

// RemoteDiscoverGCPParams queries Google Compute Engine for VM instances in a
// GCP project using the user's standard GCP credentials (ADC, gcloud, or OAuth).
type RemoteDiscoverGCPParams struct {
	Project         string `json:"project,omitempty"`
	Account         string `json:"account,omitempty"`
	CredentialsFile string `json:"credentialsFile,omitempty"`
}

// RemoteGCPInstance describes one GCE VM returned by remote/discoverGCP.
type RemoteGCPInstance struct {
	Name              string `json:"name"`
	Zone              string `json:"zone"`
	Project           string `json:"project"`
	Status            string `json:"status,omitempty"`
	MachineType       string `json:"machineType,omitempty"`
	InternalIP        string `json:"internalIp,omitempty"`
	ExternalIP        string `json:"externalIp,omitempty"`
	AlreadyConfigured bool   `json:"alreadyConfigured,omitempty"`
}

// RemoteDiscoverGCPResult lists GCE instances discovered for IAP setup.
type RemoteDiscoverGCPResult struct {
	Project        string              `json:"project,omitempty"`
	DefaultProject string              `json:"defaultProject,omitempty"`
	Instances      []RemoteGCPInstance `json:"instances"`
}

// MaxComputeINIBytes bounds remote/importComputeIni payloads (256 KiB).
const MaxComputeINIBytes = 256 * 1024

// RemoteImportComputeINIParams parses and saves compute.ini host sections.
type RemoteImportComputeINIParams struct {
	Content   string `json:"content"`
	Overwrite bool   `json:"overwrite,omitempty"`
}

// RemoteImportComputeINIResult reports imported, skipped, and malformed lines.
type RemoteImportComputeINIResult struct {
	Imported []RemoteHostItem `json:"imported"`
	Skipped  []string         `json:"skipped,omitempty"`
	Warnings []string         `json:"warnings,omitempty"`
}

// RemoteIDParams identifies a remote host profile by ID.
type RemoteIDParams struct {
	ID string `json:"id"`
}

// RemoteTestResult reports connectivity, OS/arch, and remote binary probe status.
type RemoteTestResult struct {
	OK               bool   `json:"ok"`
	OS               string `json:"os,omitempty"`
	Arch             string `json:"arch,omitempty"`
	Home             string `json:"home,omitempty"`
	RemoteBinaryPath string `json:"remoteBinaryPath,omitempty"`
	RemoteVersion    string `json:"remoteVersion,omitempty"`
	ClientVersion    string `json:"clientVersion,omitempty"`
	NeedsProvision   bool   `json:"needsProvision,omitempty"`
	ProvisionSource  string `json:"provisionSource,omitempty"`
	// RemoteSHA256 is the hex SHA-256 of the remote binary, when the host has
	// sha256sum or shasum. It detects rebuilt dev binaries whose version string
	// did not change.
	RemoteSHA256 string `json:"remoteSha256,omitempty"`
	// BinaryStatus is one of the RemoteBinary* constants; empty when the probe
	// failed.
	BinaryStatus string `json:"binaryStatus,omitempty"`
	// Installable reports whether remote/provision can install a binary that
	// matches this client (release download or a local build to upload).
	Installable bool   `json:"installable,omitempty"`
	Error       string `json:"error,omitempty"`
}

// Remote binary status values reported in RemoteTestResult.BinaryStatus and
// RemoteSkewData.Reason.
const (
	RemoteBinaryMissing  = "missing"
	RemoteBinaryOutdated = "outdated"
	RemoteBinaryNewer    = "newer"
	RemoteBinaryMismatch = "mismatch"
	RemoteBinaryCurrent  = "current"
)

// RemoteSkewData is the Data payload of ErrCodeHostVersionSkew. Clients use it
// to offer Install/Update/Sync (when Installable) or, for non-missing binaries,
// to continue with the installed version via remote/acceptSkew.
type RemoteSkewData struct {
	HostID          string `json:"hostId"`
	Reason          string `json:"reason"`
	RemoteVersion   string `json:"remoteVersion,omitempty"`
	ClientVersion   string `json:"clientVersion,omitempty"`
	OS              string `json:"os,omitempty"`
	Arch            string `json:"arch,omitempty"`
	ProvisionSource string `json:"provisionSource,omitempty"`
	Installable     bool   `json:"installable"`
}

// RemoteProvisionParams installs or updates the remote sagittarius binary after
// explicit user confirmation.
type RemoteProvisionParams struct {
	ID      string `json:"id"`
	Confirm bool   `json:"confirm"`
}

// RemoteProvisionResult reports the installed binary location and version.
type RemoteProvisionResult struct {
	OK            bool   `json:"ok"`
	InstalledPath string `json:"installedPath,omitempty"`
	Version       string `json:"version,omitempty"`
	Method        string `json:"method,omitempty"`
}

// RemoteBrowseParams lists directories at Path on host ID (empty Path = remote $HOME).
type RemoteBrowseParams struct {
	ID   string `json:"id"`
	Path string `json:"path,omitempty"`
}

// RemoteDirEntry describes one entry returned by remote/browse.
type RemoteDirEntry struct {
	Name  string `json:"name"`
	Path  string `json:"path"`
	IsDir bool   `json:"isDir"`
}

// MaxBrowseEntries caps how many directory children local and remote folder
// browsers return per listing, prioritizing subdirectories over regular files
// so large directories never hide folders or ship megabytes across the wire.
const MaxBrowseEntries = 2000

// RemoteBrowseResult returns the resolved directory path and child entries.
type RemoteBrowseResult struct {
	Path    string           `json:"path"`
	Home    string           `json:"home,omitempty"`
	Entries []RemoteDirEntry `json:"entries"`
}
