package host

import (
	"github.com/undeadindustries/sagittarius/internal/protocol"
	"github.com/undeadindustries/sagittarius/internal/session"
	"github.com/undeadindustries/sagittarius/internal/storage"
)

// ListSessionRefs lists sessions for root, or every known project when root is empty.
// Session ids are namespaced by project slug so a GUI can group them.
func ListSessionRefs(root string) ([]protocol.SessionRef, error) {
	projects := map[string]string{}
	if root != "" {
		slug, err := storage.ProjectSlug(root)
		if err != nil {
			return nil, err
		}
		projects[root] = slug
	} else {
		var err error
		projects, err = storage.ListProjects()
		if err != nil {
			return nil, err
		}
	}
	var out []protocol.SessionRef
	for projRoot, slug := range projects {
		chatsDir, err := session.ChatsDir(projRoot)
		if err != nil {
			continue
		}
		infos, err := session.ListSessions(chatsDir, "")
		if err != nil {
			continue
		}
		tmpDir, _ := storage.ProjectTmpDir(projRoot)
		for _, info := range infos {
			live := false
			if tmpDir != "" {
				st, _ := session.Probe(tmpDir, info.ID)
				live = st == session.ProbeLive
			}
			out = append(out, protocol.SessionRef{
				SessionID: info.ID,
				Slug:      slug,
				Root:      projRoot,
				Title:     info.DisplayName,
				Branch:    info.Branch,
				Live:      live,
				Updated:   info.LastUpdated,
			})
		}
	}
	return out, nil
}
