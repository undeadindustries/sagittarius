package server

import (
	"context"

	"github.com/undeadindustries/sagittarius/internal/agent"
	"github.com/undeadindustries/sagittarius/internal/ui/hub"
)

// ListenAttachOnHub exposes the live TUI session on a Unix socket so
// `sagittarius attach --stdio` / `gui --attach` can join as hub children.
func ListenAttachOnHub(ctx context.Context, h *hub.Hub, app *agent.App, root, sessionID string) {
	s := &srv{
		opts: Options{ListenAttach: true, AllowOverlays: true, Root: root},
		hub:  h,
		app:  app,
	}
	s.startAttachListener(ctx, root, sessionID)
}
