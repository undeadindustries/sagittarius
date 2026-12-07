package remote

import (
	"testing"

	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

func TestClassifySkewDirection(t *testing.T) {
	tests := []struct {
		name      string
		remoteVer string
		clientVer string
		want      string
	}{
		{"remote older release", "v0.29.7", "v0.30.0", protocol.RemoteBinaryOutdated},
		{"remote newer release", "v0.30.0", "v0.29.7", protocol.RemoteBinaryNewer},
		{"remote newer major", "v1.0.0", "v0.99.9", protocol.RemoteBinaryNewer},
		{"remote newer git-describe distance", "v0.29.7-110-g01abe46", "v0.29.7-106-ge2a0b61", protocol.RemoteBinaryNewer},
		{"remote older git-describe distance", "v0.29.7-106-ge2a0b61", "v0.29.7-110-g01abe46", protocol.RemoteBinaryOutdated},
		{"remote git-describe ahead of release", "v0.29.7-10-gabcdef0", "v0.29.7", protocol.RemoteBinaryNewer},
		{"remote release behind git-describe", "v0.29.7", "v0.29.7-10-gabcdef0", protocol.RemoteBinaryOutdated},
		{"same git-describe distance different hash", "v0.29.7-10-g1111111", "v0.29.7-10-g2222222", protocol.RemoteBinaryMismatch},
		{"same version rebuilt sha mismatch", "v0.29.7-10-g1111111", "v0.29.7-10-g1111111", protocol.RemoteBinaryMismatch},
		{"dirty suffix same distance", "v0.29.7-10-g1111111-dirty", "v0.29.7-10-g1111111", protocol.RemoteBinaryMismatch},
		{"bare dirty release vs clean release", "v0.29.7-dirty", "v0.29.7", protocol.RemoteBinaryMismatch},
		{"clean release vs bare dirty release", "v0.29.7", "v0.29.7-dirty", protocol.RemoteBinaryMismatch},
		{"newer dirty release vs older clean", "v0.29.8-dirty", "v0.29.7", protocol.RemoteBinaryNewer},
		{"older clean vs newer dirty release", "v0.29.7", "v0.29.8-dirty", protocol.RemoteBinaryOutdated},
		{"prerelease older than release", "v0.30.0-rc1", "v0.30.0", protocol.RemoteBinaryOutdated},
		{"release newer than prerelease", "v0.30.0", "v0.30.0-rc1", protocol.RemoteBinaryNewer},
		{"prerelease of newer base is newer", "v0.30.0-dev", "v0.29.7", protocol.RemoteBinaryNewer},
		{"two prereleases same base incomparable", "v0.30.0-alpha", "v0.30.0-beta", protocol.RemoteBinaryMismatch},
		{"unstamped dev client", "v0.29.7", "dev", protocol.RemoteBinaryMismatch},
		{"unparseable remote", "unknown", "v0.29.7", protocol.RemoteBinaryMismatch},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifySkewDirection(tc.remoteVer, tc.clientVer); got != tc.want {
				t.Fatalf("classifySkewDirection(%q, %q) = %q, want %q", tc.remoteVer, tc.clientVer, got, tc.want)
			}
		})
	}
}
