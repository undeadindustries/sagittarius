//go:build !darwin && !linux && !windows

package fsservice

import (
	"context"
	"os"
)

func moveLocalPathToOSTrash(_ context.Context, absPath string) error {
	return os.RemoveAll(absPath)
}
