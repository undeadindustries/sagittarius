package remote

import (
	"testing"

	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

func TestVersionDiffersNormalizesLeadingV(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		clientVer string
		remoteVer string
		wantDiff  bool
		wantState string
	}{
		{
			name:      "v-prefixed client matches bare remote",
			clientVer: "v2.0.0",
			remoteVer: "2.0.0",
			wantDiff:  false,
			wantState: protocol.RemoteBinaryCurrent,
		},
		{
			name:      "bare client matches v-prefixed remote",
			clientVer: "2.0.0",
			remoteVer: "v2.0.0",
			wantDiff:  false,
			wantState: protocol.RemoteBinaryCurrent,
		},
		{
			name:      "client version with build metadata suffix matches v-prefixed remote",
			clientVer: "2.0.0 (commit abc1234, built 2026-12-15T00:00:00Z)",
			remoteVer: "v2.0.0",
			wantDiff:  false,
			wantState: protocol.RemoteBinaryCurrent,
		},
		{
			name:      "matching prerelease with mixed v prefix",
			clientVer: "v2.0.0-rc.1",
			remoteVer: "2.0.0-rc.1",
			wantDiff:  false,
			wantState: protocol.RemoteBinaryCurrent,
		},
		{
			name:      "genuinely older remote is outdated",
			clientVer: "2.0.0",
			remoteVer: "v1.9.0",
			wantDiff:  true,
			wantState: protocol.RemoteBinaryOutdated,
		},
		{
			name:      "genuinely newer remote is newer",
			clientVer: "v2.0.0",
			remoteVer: "2.0.1",
			wantDiff:  true,
			wantState: protocol.RemoteBinaryNewer,
		},
		{
			name:      "dev client ignores remote version",
			clientVer: "dev",
			remoteVer: "2.0.0",
			wantDiff:  false,
			wantState: protocol.RemoteBinaryCurrent,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			res := protocol.RemoteTestResult{
				OK:               true,
				RemoteBinaryPath: "/home/dev/.sagittarius/bin/sagittarius",
				ClientVersion:    tc.clientVer,
				RemoteVersion:    tc.remoteVer,
			}
			if got := versionDiffers(&res); got != tc.wantDiff {
				t.Fatalf("versionDiffers(%q vs %q) = %v, want %v", tc.clientVer, tc.remoteVer, got, tc.wantDiff)
			}
			classifyBinaryStatus(&res, "")
			if res.BinaryStatus != tc.wantState {
				t.Fatalf("BinaryStatus = %q, want %q", res.BinaryStatus, tc.wantState)
			}
			if res.NeedsProvision != tc.wantDiff {
				t.Fatalf("NeedsProvision = %v, want %v", res.NeedsProvision, tc.wantDiff)
			}
		})
	}
}
