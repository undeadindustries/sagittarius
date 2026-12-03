package credentials

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"strings"

	"github.com/zalando/go-keyring"

	"github.com/undeadindustries/sagittarius/internal/config"
)

// serviceAccountType is the only Google credential type accepted for pasted or
// file-based Vertex AI credentials. Other types (external_account, authorized_user)
// can point token exchange at arbitrary URLs, so they are rejected outright.
const serviceAccountType = "service_account"

// ErrInvalidServiceAccount marks service-account JSON that failed validation.
var ErrInvalidServiceAccount = errors.New("invalid service account JSON")

// ServiceAccount is a validated Google Cloud service-account key. JSON holds a
// compact copy with only the fields token minting needs.
type ServiceAccount struct {
	ProjectID   string
	ClientEmail string
	JSON        []byte
}

// compactServiceAccount is the stored form. The full key file carries URLs and
// ids that token minting never reads; dropping them keeps the entry under the
// roughly 3000-byte macOS keychain limit.
type compactServiceAccount struct {
	Type         string `json:"type"`
	ProjectID    string `json:"project_id"`
	PrivateKeyID string `json:"private_key_id,omitempty"`
	PrivateKey   string `json:"private_key"`
	ClientEmail  string `json:"client_email"`
	TokenURI     string `json:"token_uri,omitempty"`
}

// ParseServiceAccountJSON validates raw as a Google service-account key and
// returns its compact form. Validation happens before anything is stored so a
// mistyped paste fails in the dialog instead of on the first model request.
func ParseServiceAccountJSON(raw []byte) (ServiceAccount, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return ServiceAccount{}, fmt.Errorf("%w: empty input", ErrInvalidServiceAccount)
	}
	var sa compactServiceAccount
	if err := json.Unmarshal(trimmed, &sa); err != nil {
		return ServiceAccount{}, fmt.Errorf("%w: not a JSON object: %v", ErrInvalidServiceAccount, err)
	}
	if sa.Type != serviceAccountType {
		return ServiceAccount{}, fmt.Errorf("%w: type is %q, want %q (create a key under IAM > Service Accounts > Keys)",
			ErrInvalidServiceAccount, sa.Type, serviceAccountType)
	}
	sa.ClientEmail = strings.TrimSpace(sa.ClientEmail)
	sa.ProjectID = strings.TrimSpace(sa.ProjectID)
	if sa.ClientEmail == "" {
		return ServiceAccount{}, fmt.Errorf("%w: client_email is missing", ErrInvalidServiceAccount)
	}
	if sa.ProjectID == "" {
		return ServiceAccount{}, fmt.Errorf("%w: project_id is missing", ErrInvalidServiceAccount)
	}
	if block, _ := pem.Decode([]byte(sa.PrivateKey)); block == nil || !strings.Contains(block.Type, "PRIVATE KEY") {
		return ServiceAccount{}, fmt.Errorf("%w: private_key is not a PEM private key", ErrInvalidServiceAccount)
	}
	compact, err := json.Marshal(sa)
	if err != nil {
		return ServiceAccount{}, fmt.Errorf("encode service account: %w", err)
	}
	return ServiceAccount{ProjectID: sa.ProjectID, ClientEmail: sa.ClientEmail, JSON: compact}, nil
}

// SetVertexServiceAccountJSON validates raw and stores its compact form for the
// Vertex AI provider in the OS keychain. If the keychain rejects the entry as
// too large, it goes to the encrypted file store instead.
func SetVertexServiceAccountJSON(ctx context.Context, raw string) (ServiceAccount, error) {
	sa, err := ParseServiceAccountJSON([]byte(raw))
	if err != nil {
		return ServiceAccount{}, err
	}
	id := string(config.BuiltInGeminiVertex)
	err = providerStore(id).Set(ctx, id, string(sa.JSON))
	if errors.Is(err, keyring.ErrSetDataTooBig) {
		file, fErr := sharedEncryptedFileStore(ProviderServiceName(id))
		if fErr != nil {
			return ServiceAccount{}, fmt.Errorf("store service account: keychain entry too large and file store unavailable: %w", fErr)
		}
		err = file.Set(ctx, id, string(sa.JSON))
	}
	if err != nil {
		return ServiceAccount{}, saveAPIKeyError(id, err)
	}
	return sa, nil
}

// ResolveVertexServiceAccountJSON returns the stored Vertex AI service-account
// JSON, or nil when none is stored. It checks the active backend first and then
// the encrypted file store, where oversized keychain entries are written.
func ResolveVertexServiceAccountJSON(ctx context.Context) ([]byte, error) {
	id := string(config.BuiltInGeminiVertex)
	raw, err := providerStore(id).Get(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("read vertex service account: %w", err)
	}
	if strings.TrimSpace(raw) == "" {
		if file, fErr := sharedEncryptedFileStore(ProviderServiceName(id)); fErr == nil {
			if fromFile, gErr := file.Get(ctx, id); gErr == nil {
				raw = fromFile
			}
		}
	}
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	return []byte(raw), nil
}

// DeleteVertexServiceAccountJSON removes the stored service account from both
// the active backend and the file store fallback.
func DeleteVertexServiceAccountJSON(ctx context.Context) error {
	id := string(config.BuiltInGeminiVertex)
	if err := providerStore(id).Delete(ctx, id); err != nil {
		return fmt.Errorf("delete vertex service account: %w", err)
	}
	if file, err := sharedEncryptedFileStore(ProviderServiceName(id)); err == nil {
		if err := file.Delete(ctx, id); err != nil {
			return fmt.Errorf("delete vertex service account from file store: %w", err)
		}
	}
	return nil
}
