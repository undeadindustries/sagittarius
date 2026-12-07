//go:build darwin

package fsservice

import (
	"context"
	"os"
	"os/exec"
	"time"
)

const macTrashBin = "/usr/bin/trash"

func moveLocalPathToOSTrash(ctx context.Context, absPath string) error {
	if _, err := os.Stat(macTrashBin); err != nil {
		return os.RemoveAll(absPath)
	}
	tctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(tctx, macTrashBin, "--", absPath)
	if err := cmd.Run(); err != nil {
		return os.RemoveAll(absPath)
	}
	return nil
}
