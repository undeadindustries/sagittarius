//go:build windows

package toolhost

import (
	"context"
	"errors"
	"io"

	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

// LookupOwnerUsername is a no-op on Windows because POSIX sudo -u elevation is
// unavailable there.
func LookupOwnerUsername(string) string {
	return ""
}

func startLocalSudoProxy(_ context.Context, _, _ string, _ protocol.HostPolicy) (*RemoteHost, io.Closer, error) {
	return nil, nil, errors.New("sudo -u is not supported on Windows")
}
