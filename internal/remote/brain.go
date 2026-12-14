package remote

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/version"
	"github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

// ErrBrainConsentRequired is returned when attempting a brain-remote daemon
// attach on a host profile lacking valid user consent for
// config.CurrentBrainRemoteConsentVersion.
var ErrBrainConsentRequired = errors.New("brain-remote mode requires explicit per-host user consent")

// BrainDialOptions configures an SSH connection to a remote host's
// `sagittarius daemon bridge`.
type BrainDialOptions struct {
	HostID        string
	Profile       config.RemoteHostProfile
	ClientName    string
	ClientVersion string
	BatchMode     bool
	ControlDir    string
	SSHBinary     string
	BaseEnv       []string
	// ExtraRemoteArgs optionally appends flags (such as `--socket <path>` in
	// isolated unit tests) to `sagittarius daemon bridge`.
	ExtraRemoteArgs []string
}

// DialBrainRemote verifies per-host consent, spawns `ssh <host> sagittarius
// daemon bridge` with a scrubbed environment (never transmitting client API
// keys), and completes the Protocol v2 client handshake against the remote
// daemon.
func DialBrainRemote(ctx context.Context, opts BrainDialOptions) (*client.Client, *protocol.InitializeResult, *SSHStream, error) {
	if !opts.Profile.BrainRemote.HasValidConsent() {
		return nil, nil, nil, fmt.Errorf(
			"%w for host %q (consent version %d required)",
			ErrBrainConsentRequired,
			opts.HostID,
			config.CurrentBrainRemoteConsentVersion,
		)
	}

	remoteCmd, err := BuildRemoteBridgeCommand(opts.Profile.ProxyPath, opts.ExtraRemoteArgs...)
	if err != nil {
		return nil, nil, nil, err
	}

	controlMaster := true
	if opts.Profile.ControlMaster != nil {
		controlMaster = *opts.Profile.ControlMaster
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, nil, err
	}
	startCtx := context.Background()
	if opts.Profile.IAP != nil {
		startCtx = ctx
	}
	stream, err := StartSSH(startCtx, SSHDialOptions{
		Destination:   opts.Profile.SSH,
		IAP:           opts.Profile.IAP,
		Port:          opts.Profile.Port,
		RemoteCommand: remoteCmd,
		BatchMode:     opts.BatchMode,
		ControlMaster: controlMaster,
		ControlDir:    opts.ControlDir,
		SSHBinary:     opts.SSHBinary,
		BaseEnv:       opts.BaseEnv,
	})
	if err != nil {
		return nil, nil, nil, err
	}

	cv := strings.TrimSpace(opts.ClientVersion)
	if cv == "" {
		cv = version.String()
	}
	cn := strings.TrimSpace(opts.ClientName)
	if cn == "" {
		cn = "sagittarius-brain-remote"
	}
	cli, initRes, err := client.DialStream(ctx, stream, protocol.PeerInfo{
		Name:    cn,
		Version: cv,
	})
	if err != nil {
		_ = stream.Close()
		return nil, nil, nil, stream.FormatError(err)
	}
	return cli, initRes, stream, nil
}
