package googlechat

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

// ChatBotScope is the OAuth2 scope needed for Google Chat bot operations.
const ChatBotScope = "https://www.googleapis.com/auth/chat.bot"

const oauthHTTPTimeout = 30 * time.Second

// ExpandPath expands a leading "~/" or bare "~" to the user's home directory.
// Other paths are returned unchanged.
func ExpandPath(p string) string {
	if p == "~" {
		if home, err := os.UserHomeDir(); err == nil {
			return home
		}
		return p
	}
	if strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, p[2:])
		}
	}
	return p
}

// NewOAuthHTTPClient returns an *http.Client authenticated as a Google Chat service account.
// It detaches from caller cancellation (using context.WithoutCancel) with a bounded
// HTTP transport timeout so long-lived clients continue refreshing 60-minute OAuth
// tokens even when constructed inside a short-lived RPC handler.
func NewOAuthHTTPClient(ctx context.Context, credentialsFile string) (*http.Client, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	baseHTTP := &http.Client{Timeout: oauthHTTPTimeout}
	tokenCtx := context.WithValue(context.WithoutCancel(ctx), oauth2.HTTPClient, baseHTTP)

	if credentialsFile != "" {
		filePath := ExpandPath(credentialsFile)
		data, err := os.ReadFile(filePath)
		if err != nil {
			return nil, fmt.Errorf("read google credentials file: %w", err)
		}
		// CredentialsFromJSONWithType validates the file is actually a service
		// account key before loading it; plain CredentialsFromJSON is
		// deprecated because it accepts any credential type unvalidated.
		creds, err := google.CredentialsFromJSONWithType(tokenCtx, data, google.ServiceAccount, ChatBotScope)
		if err != nil {
			return nil, fmt.Errorf("parse google credentials from file: %w", err)
		}
		cli := oauth2.NewClient(tokenCtx, creds.TokenSource)
		cli.Timeout = oauthHTTPTimeout
		return cli, nil
	}

	creds, err := google.FindDefaultCredentials(tokenCtx, ChatBotScope)
	if err != nil {
		return nil, fmt.Errorf("find google default credentials: %w", err)
	}
	cli := oauth2.NewClient(tokenCtx, creds.TokenSource)
	cli.Timeout = oauthHTTPTimeout
	return cli, nil
}
