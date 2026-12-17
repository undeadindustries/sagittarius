package client

import (
	"context"

	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

// ProjectOpenWithHost validates and registers a local or remote workspace root.
func (c *Client) ProjectOpenWithHost(ctx context.Context, hostID, root string) (*protocol.ProjectRef, error) {
	var out protocol.ProjectRef
	if err := c.conn.Call(ctx, protocol.MethodProjectOpen, protocol.ProjectOpenParams{
		Root:   root,
		HostID: hostID,
	}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ProjectCreateWithHost creates a local or remote workspace directory and registers it.
func (c *Client) ProjectCreateWithHost(ctx context.Context, hostID, path string, gitInit bool) (*protocol.ProjectRef, error) {
	var out protocol.ProjectRef
	if err := c.conn.Call(ctx, protocol.MethodProjectCreate, protocol.ProjectCreateParams{
		Path:    path,
		HostID:  hostID,
		GitInit: gitInit,
	}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ProjectForget removes a local or remote project from the daemon's project
// list. Its chats stay on disk and return when the folder is opened again.
func (c *Client) ProjectForget(ctx context.Context, p protocol.ProjectForgetParams) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.conn.Call(ctx, protocol.MethodProjectForget, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SessionDelete permanently removes a saved, non-live session by exact ID.
func (c *Client) SessionDelete(ctx context.Context, p protocol.SessionDeleteParams) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.conn.Call(ctx, protocol.MethodSessionDelete, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SessionArchive archives or unarchives a session by exact ID. Archiving a live
// idle session closes it in the daemon.
func (c *Client) SessionArchive(ctx context.Context, p protocol.SessionArchiveParams) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.conn.Call(ctx, protocol.MethodSessionArchive, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SessionListFiltered lists persisted and live sessions filtered by Root,
// HostID, and/or Scope.
func (c *Client) SessionListFiltered(ctx context.Context, p protocol.SessionListParams) (*protocol.SessionListResult, error) {
	var out protocol.SessionListResult
	if err := c.conn.Call(ctx, protocol.MethodSessionList, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SettingsGetWithHost fetches scoped setting values for a local or remote workspace.
func (c *Client) SettingsGetWithHost(ctx context.Context, scope, hostID, root string) (*protocol.SettingsGetResult, error) {
	var out protocol.SettingsGetResult
	if err := c.conn.Call(ctx, protocol.MethodSettingsGet, protocol.SettingsGetParams{
		Scope:  scope,
		Root:   root,
		HostID: hostID,
	}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// RemoteList returns configured remote host profiles and discovered ~/.ssh/config aliases.
func (c *Client) RemoteList(ctx context.Context) (*protocol.RemoteListResult, error) {
	var out protocol.RemoteListResult
	if err := c.conn.Call(ctx, protocol.MethodRemoteList, struct{}{}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// RemoteSave creates or updates a remote host profile in global settings.
func (c *Client) RemoteSave(ctx context.Context, p protocol.RemoteSaveParams) (*protocol.RemoteHostItem, error) {
	var out protocol.RemoteHostItem
	if err := c.conn.Call(ctx, protocol.MethodRemoteSave, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// RemoteRemove deletes a remote host profile by ID.
func (c *Client) RemoteRemove(ctx context.Context, id string) error {
	return c.conn.Call(ctx, protocol.MethodRemoteRemove, protocol.RemoteIDParams{ID: id}, nil)
}

// RemoteTest checks SSH connectivity, OS/arch, and remote binary status for id.
func (c *Client) RemoteTest(ctx context.Context, id string) (*protocol.RemoteTestResult, error) {
	var out protocol.RemoteTestResult
	if err := c.conn.Call(ctx, protocol.MethodRemoteTest, protocol.RemoteIDParams{ID: id}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// RemoteProvision installs or upgrades the remote sagittarius binary after user confirmation.
func (c *Client) RemoteProvision(ctx context.Context, id string, confirm bool) (*protocol.RemoteProvisionResult, error) {
	var out protocol.RemoteProvisionResult
	if err := c.conn.Call(ctx, protocol.MethodRemoteProvision, protocol.RemoteProvisionParams{
		ID:      id,
		Confirm: confirm,
	}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// RemoteBrowse lists immediate directory entries at path (empty = remote $HOME) on host id.
func (c *Client) RemoteBrowse(ctx context.Context, id, path string) (*protocol.RemoteBrowseResult, error) {
	var out protocol.RemoteBrowseResult
	if err := c.conn.Call(ctx, protocol.MethodRemoteBrowse, protocol.RemoteBrowseParams{
		ID:   id,
		Path: path,
	}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// RemoteAcceptSkew keeps host id's outdated remote binary for the daemon's
// lifetime, so the next open proceeds without the version-skew prompt.
func (c *Client) RemoteAcceptSkew(ctx context.Context, id string) error {
	return c.conn.Call(ctx, protocol.MethodRemoteAcceptSkew, protocol.RemoteIDParams{ID: id}, nil)
}

// RemoteDiscoverGCP lists GCE VM instances in a GCP project using the user's
// standard GCP credentials (ADC, gcloud config, or stored OAuth account).
func (c *Client) RemoteDiscoverGCP(ctx context.Context, p protocol.RemoteDiscoverGCPParams) (*protocol.RemoteDiscoverGCPResult, error) {
	var out protocol.RemoteDiscoverGCPResult
	if err := c.conn.Call(ctx, protocol.MethodRemoteDiscoverGCP, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ProjectSetRunAs configures or clears per-workspace `sudo -u <user>` elevation.
func (c *Client) ProjectSetRunAs(ctx context.Context, p protocol.ProjectSetRunAsParams) (*protocol.ProjectSetRunAsResult, error) {
	var out protocol.ProjectSetRunAsResult
	if err := c.conn.Call(ctx, protocol.MethodProjectSetRunAs, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// RemoteImportComputeINI imports GCP IAP host profiles from compute.ini text.
func (c *Client) RemoteImportComputeINI(ctx context.Context, p protocol.RemoteImportComputeINIParams) (*protocol.RemoteImportComputeINIResult, error) {
	var out protocol.RemoteImportComputeINIResult
	if err := c.conn.Call(ctx, protocol.MethodRemoteImportComputeINI, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
