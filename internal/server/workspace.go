package server

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/host"
	"github.com/undeadindustries/sagittarius/internal/protocol"
	"github.com/undeadindustries/sagittarius/internal/protocol/jsonrpc"
	"github.com/undeadindustries/sagittarius/internal/session"
	"github.com/undeadindustries/sagittarius/internal/storage"
)

func (s *srv) handleWorkspaceList(_ context.Context, _ json.RawMessage) (any, error) {
	projects, err := storage.ListProjects()
	if err != nil {
		return nil, err
	}
	out := make([]protocol.WorkspaceRef, 0, len(projects))
	for root, slug := range projects {
		n := 0
		if chatsDir, err := session.ChatsDir(root); err == nil {
			if infos, err := session.ListSessions(chatsDir, ""); err == nil {
				n = len(infos)
			}
		}
		out = append(out, protocol.WorkspaceRef{Root: root, Slug: slug, Sessions: n})
	}
	return protocol.WorkspaceListResult{Projects: out}, nil
}

func (s *srv) handleWorkspaceOpen(ctx context.Context, params json.RawMessage) (any, error) {
	var in protocol.WorkspaceOpenParams
	if err := json.Unmarshal(params, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	path, err := s.boundAbs(in.Path)
	if err != nil {
		return nil, err
	}
	st, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !st.IsDir() {
		return nil, fmt.Errorf("workspace/open: %s is not a directory", path)
	}
	return s.openSession(ctx, host.Options{
		Root:         path,
		Interactive:  true,
		ApprovalMode: approval(s.opts.Yolo),
	})
}

func (s *srv) handleWorkspaceCreate(ctx context.Context, params json.RawMessage) (any, error) {
	var in protocol.WorkspaceCreateParams
	if err := json.Unmarshal(params, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	path, err := s.boundAbs(in.Path)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(path, 0o755); err != nil {
		return nil, fmt.Errorf("workspace/create: %w", err)
	}
	if in.GitInit {
		cmd := exec.CommandContext(ctx, "git", "init")
		cmd.Dir = path
		if out, err := cmd.CombinedOutput(); err != nil {
			return nil, fmt.Errorf("git init: %w: %s", err, strings.TrimSpace(string(out)))
		}
	}
	return s.openSession(ctx, host.Options{
		Root:         path,
		Interactive:  true,
		ApprovalMode: approval(s.opts.Yolo),
	})
}

func (s *srv) handleFSListDir(_ context.Context, params json.RawMessage) (any, error) {
	var in protocol.FSListDirParams
	if err := json.Unmarshal(params, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	path, err := s.boundAbs(in.Path)
	if err != nil {
		return nil, err
	}
	ents, err := os.ReadDir(path)
	if err != nil {
		return nil, err
	}
	out := make([]protocol.FSDirEntry, 0, len(ents))
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), ".") {
			continue
		}
		out = append(out, protocol.FSDirEntry{Name: e.Name(), IsDir: e.IsDir()})
	}
	return protocol.FSListDirResult{Path: path, Entries: out}, nil
}

func (s *srv) boundAbs(p string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "path is required"}
	}
	if strings.HasPrefix(p, "~") {
		u, err := user.Current()
		if err != nil {
			return "", err
		}
		p = filepath.Join(u.HomeDir, strings.TrimPrefix(p, "~/"))
		p = strings.TrimPrefix(p, "~")
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	abs = filepath.Clean(abs)
	if s.opts.AllowAnyPath {
		return abs, nil
	}
	home := os.Getenv("HOME")
	if home == "" {
		if u, err := user.Current(); err == nil {
			home = u.HomeDir
		}
	}
	if home == "" {
		return abs, nil
	}
	home = filepath.Clean(home)
	rel, err := filepath.Rel(home, abs)
	if err != nil || strings.HasPrefix(rel, "..") {
		return "", fmt.Errorf("path %s is outside the home directory (pass --allow-any-path to override)", abs)
	}
	return abs, nil
}
