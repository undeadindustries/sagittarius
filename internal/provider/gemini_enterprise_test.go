package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"cloud.google.com/go/auth"
	"cloud.google.com/go/auth/credentials"
	"google.golang.org/genai"

	"github.com/undeadindustries/sagittarius/internal/config"
	creds "github.com/undeadindustries/sagittarius/internal/credentials"
)

func startFakeOAuthTokenServer(t *testing.T, issuedToken string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"access_token":%q,"token_type":"Bearer","expires_in":3600}`, issuedToken)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func writeAuthorizedUserFile(t *testing.T, quotaProject string) string {
	t.Helper()
	payload := map[string]string{
		"type":          "authorized_user",
		"client_id":     "synthetic-client-id.apps.googleusercontent.com",
		"client_secret": "synthetic-client-secret", // #nosec G101 -- synthetic unit-test fixture
		"refresh_token": "1//synthetic-refresh-token",
	}
	if quotaProject != "" {
		payload["quota_project_id"] = quotaProject
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal authorized_user: %v", err)
	}
	p := filepath.Join(t.TempDir(), "adc.json")
	if err := os.WriteFile(p, raw, 0o600); err != nil {
		t.Fatalf("write authorized_user: %v", err)
	}
	return p
}

func clearEnterpriseEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{
		envGeminiEnterpriseProject,
		envGoogleCloudProject,
		envCloudSDKCoreProject,
		envGeminiEnterpriseLocation,
		envGeminiEnterpriseEngine,
		envGeminiEnterpriseAppID,
		envGeminiEnterpriseAssistant,
		envGeminiEnterpriseCollection,
		envGoogleAppCredentials,
		envGoogleCloudQuotaProject,
	} {
		t.Setenv(k, "")
	}
	t.Setenv(envCloudSDKConfig, t.TempDir())
}

func stubEnterpriseTokenServer(t *testing.T, issuedToken string) {
	t.Helper()
	tokenSrv := startFakeOAuthTokenServer(t, issuedToken)
	prevURL, prevClient := enterpriseTokenURL, enterpriseTokenHTTPClient
	enterpriseTokenURL = tokenSrv.URL
	enterpriseTokenHTTPClient = tokenSrv.Client()
	t.Cleanup(func() {
		enterpriseTokenURL = prevURL
		enterpriseTokenHTTPClient = prevClient
	})
}

func TestStreamAssistURLConstructionAndValidation(t *testing.T) {
	t.Parallel()

	validCases := []struct {
		name       string
		baseURL    string
		project    string
		location   string
		collection string
		engine     string
		assistant  string
		wantURL    string
	}{
		{
			name:       "global discoveryengine host",
			project:    "corp-agentspace",
			location:   "global",
			collection: "default_collection",
			engine:     "search-app_123",
			assistant:  "default_assistant",
			wantURL:    "https://discoveryengine.googleapis.com/v1/projects/corp-agentspace/locations/global/collections/default_collection/engines/search-app_123/assistants/default_assistant:streamAssist",
		},
		{
			name:       "us multi-region host",
			project:    "123456789012",
			location:   "us",
			collection: "default_collection",
			engine:     "us-app",
			assistant:  "default_assistant",
			wantURL:    "https://us-discoveryengine.googleapis.com/v1/projects/123456789012/locations/us/collections/default_collection/engines/us-app/assistants/default_assistant:streamAssist",
		},
		{
			name:       "eu multi-region host",
			project:    "eu-corp-proj",
			location:   "eu",
			collection: "custom_col",
			engine:     "eu-app.v1",
			assistant:  "coding_assistant",
			wantURL:    "https://eu-discoveryengine.googleapis.com/v1/projects/eu-corp-proj/locations/eu/collections/custom_col/engines/eu-app.v1/assistants/coding_assistant:streamAssist",
		},
		{
			name:       "custom base URL override",
			baseURL:    "http://127.0.0.1:9090/",
			project:    "local-proj",
			location:   "global",
			collection: "default_collection",
			engine:     "test-engine",
			assistant:  "default_assistant",
			wantURL:    "http://127.0.0.1:9090/v1/projects/local-proj/locations/global/collections/default_collection/engines/test-engine/assistants/default_assistant:streamAssist",
		},
	}

	for _, tc := range validCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := StreamAssistURL(tc.baseURL, tc.project, tc.location, tc.collection, tc.engine, tc.assistant)
			if err != nil {
				t.Fatalf("StreamAssistURL unexpected error: %v", err)
			}
			if got != tc.wantURL {
				t.Fatalf("StreamAssistURL = %q, want %q", got, tc.wantURL)
			}
		})
	}

	invalidCases := []struct {
		name       string
		project    string
		location   string
		collection string
		engine     string
		assistant  string
	}{
		{name: "traversal in project", project: "../evil", location: "global", collection: "default_collection", engine: "app", assistant: "default_assistant"},
		{name: "slash in engine", project: "proj", location: "global", collection: "default_collection", engine: "app/other", assistant: "default_assistant"},
		{name: "query injection in engine", project: "proj", location: "global", collection: "default_collection", engine: "app?alt=media", assistant: "default_assistant"},
		{name: "fragment in assistant", project: "proj", location: "global", collection: "default_collection", engine: "app", assistant: "asst#frag"},
		{name: "percent encoding in collection", project: "proj", location: "global", collection: "col%2f..", engine: "app", assistant: "default_assistant"},
		{name: "dot-dot inside engine", project: "proj", location: "global", collection: "default_collection", engine: "a..b", assistant: "default_assistant"},
		{name: "uppercase location", project: "proj", location: "US", collection: "default_collection", engine: "app", assistant: "default_assistant"},
		{name: "leading hyphen location", project: "proj", location: "-us", collection: "default_collection", engine: "app", assistant: "default_assistant"},
		{name: "empty engine", project: "proj", location: "global", collection: "default_collection", engine: "", assistant: "default_assistant"},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got, err := StreamAssistURL("", tc.project, tc.location, tc.collection, tc.engine, tc.assistant); err == nil {
				t.Fatalf("expected error for invalid segments, got URL %q", got)
			}
		})
	}
}

func TestGeminiEnterpriseCredentialsAndAuthHeaders(t *testing.T) {
	clearEnterpriseEnv(t)
	stubEnterpriseTokenServer(t, "ya29.human-seat-token")

	saPath := filepath.Join(t.TempDir(), "sa.json")
	if err := os.WriteFile(saPath, testServiceAccountJSON(t, "corp-proj", "bot@corp-proj.iam.gserviceaccount.com"), 0o600); err != nil {
		t.Fatal(err)
	}
	userWithQuotaPath := writeAuthorizedUserFile(t, "quota-proj-override")
	userNoQuotaPath := writeAuthorizedUserFile(t, "")

	t.Run("rejects service_account credentialsFile with license guidance", func(t *testing.T) {
		_, err := ResolveGeminiEnterpriseConnection(context.Background(), &GeminiEnterpriseEndpoint{
			Project:         "corp-proj",
			Engine:          "app-1",
			CredentialsFile: saPath,
		})
		if err == nil || !strings.Contains(err.Error(), "service accounts cannot consume a per-user Gemini Enterprise license") ||
			!strings.Contains(err.Error(), "gcloud auth application-default login") {
			t.Fatalf("unexpected error for service account file: %v", err)
		}
	})

	t.Run("rejects service_account from local ADC and injectable hook", func(t *testing.T) {
		adcDir := t.TempDir()
		t.Setenv(envCloudSDKConfig, adcDir)
		saRaw := testServiceAccountJSON(t, "corp-proj", "bot@corp-proj.iam.gserviceaccount.com")
		if err := os.WriteFile(filepath.Join(adcDir, gcloudADCFileName), saRaw, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ResolveGeminiEnterpriseConnection(context.Background(), &GeminiEnterpriseEndpoint{
			Project: "corp-proj",
			Engine:  "app-1",
		}); err == nil || !strings.Contains(err.Error(), "service accounts cannot consume a per-user Gemini Enterprise license") {
			t.Fatalf("unexpected error for local ADC service account: %v", err)
		}

		prevDetect := detectEnterpriseCredentials
		detectEnterpriseCredentials = func(*credentials.DetectOptions) (*auth.Credentials, error) {
			return credentials.NewCredentialsFromJSON(credentials.ServiceAccount, saRaw, &credentials.DetectOptions{
				Scopes: []string{enterpriseScope},
			})
		}
		t.Cleanup(func() { detectEnterpriseCredentials = prevDetect })

		if _, err := ResolveGeminiEnterpriseConnection(context.Background(), &GeminiEnterpriseEndpoint{
			Project: "corp-proj",
			Engine:  "app-1",
		}); err == nil || !strings.Contains(err.Error(), "service accounts cannot consume a per-user Gemini Enterprise license") {
			t.Fatalf("unexpected error for hooked ADC service account: %v", err)
		}
	})

	t.Run("rejects external_account with service_account_impersonation_url", func(t *testing.T) {
		impersonatedExt := []byte(`{
			"type": "external_account",
			"audience": "//iam.googleapis.com/projects/123456/locations/global/workloadIdentityPools/pool/providers/oidc",
			"subject_token_type": "urn:ietf:params:oauth:token-type:jwt",
			"token_url": "https://sts.googleapis.com/v1/token",
			"service_account_impersonation_url": "https://iamcredentials.googleapis.com/v1/projects/-/serviceAccounts/bot@corp-proj.iam.gserviceaccount.com:generateAccessToken",
			"credential_source": {"file": "/tmp/oidc-token"}
		}`)
		extPath := filepath.Join(t.TempDir(), "ext-impersonated.json")
		if err := os.WriteFile(extPath, impersonatedExt, 0o600); err != nil {
			t.Fatal(err)
		}

		if _, err := ResolveGeminiEnterpriseConnection(context.Background(), &GeminiEnterpriseEndpoint{
			Project:         "corp-proj",
			Engine:          "app-1",
			CredentialsFile: extPath,
		}); err == nil || !strings.Contains(err.Error(), "service accounts cannot consume a per-user Gemini Enterprise license") ||
			errors.Is(err, creds.ErrAPIKeyMissing) {
			t.Fatalf("unexpected error for impersonated external_account credentialsFile: %v", err)
		}

		adcDir := t.TempDir()
		t.Setenv(envCloudSDKConfig, adcDir)
		if err := os.WriteFile(filepath.Join(adcDir, gcloudADCFileName), impersonatedExt, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ResolveGeminiEnterpriseConnection(context.Background(), &GeminiEnterpriseEndpoint{
			Project: "corp-proj",
			Engine:  "app-1",
		}); err == nil || !strings.Contains(err.Error(), "service accounts cannot consume a per-user Gemini Enterprise license") ||
			errors.Is(err, creds.ErrAPIKeyMissing) {
			t.Fatalf("unexpected error for impersonated external_account in gcloud ADC: %v", err)
		}
	})

	t.Run("missing ADC or credentialsFile wraps ErrAPIKeyMissing without probing metadata server", func(t *testing.T) {
		t.Setenv(envCloudSDKConfig, t.TempDir())
		t.Setenv(envGoogleAppCredentials, "")

		_, err := ResolveGeminiEnterpriseConnection(context.Background(), &GeminiEnterpriseEndpoint{
			Project: "corp-proj",
			Engine:  "app-1",
		})
		if !errors.Is(err, creds.ErrAPIKeyMissing) {
			t.Fatalf("missing ADC error = %v, want errors.Is(ErrAPIKeyMissing)", err)
		}

		_, err = ResolveGeminiEnterpriseConnection(context.Background(), &GeminiEnterpriseEndpoint{
			Project:         "corp-proj",
			Engine:          "app-1",
			CredentialsFile: filepath.Join(t.TempDir(), "nonexistent.json"),
		})
		if !errors.Is(err, creds.ErrAPIKeyMissing) {
			t.Fatalf("missing credentialsFile error = %v, want errors.Is(ErrAPIKeyMissing)", err)
		}

		_, err = NewGeminiEnterpriseGenerator(context.Background(), GeminiEnterpriseConfig{
			Connection: GeminiEnterpriseConnection{
				Project:    "corp-proj",
				Location:   "global",
				Collection: "default_collection",
				Engine:     "app-1",
				Assistant:  "default_assistant",
			},
		})
		if !errors.Is(err, creds.ErrAPIKeyMissing) {
			t.Fatalf("NewGeminiEnterpriseGenerator without credentials error = %v, want errors.Is(ErrAPIKeyMissing)", err)
		}
	})

	t.Run("resolves local human ADC from CLOUDSDK_CONFIG without metadata probe", func(t *testing.T) {
		adcDir := t.TempDir()
		t.Setenv(envCloudSDKConfig, adcDir)
		rawADC, err := os.ReadFile(userWithQuotaPath)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(adcDir, gcloudADCFileName), rawADC, 0o600); err != nil {
			t.Fatal(err)
		}

		conn, err := ResolveGeminiEnterpriseConnection(context.Background(), &GeminiEnterpriseEndpoint{
			Project: "corp-proj",
			Engine:  "app-1",
		})
		if err != nil {
			t.Fatalf("ResolveGeminiEnterpriseConnection from local gcloud ADC: %v", err)
		}
		if conn.Source != EnterpriseSourceADC || conn.QuotaProject != "quota-proj-override" {
			t.Fatalf("unexpected ADC connection: %+v", conn)
		}
	})

	t.Run("authorized_user sends Bearer token and X-Goog-User-Project", func(t *testing.T) {
		cases := []struct {
			name            string
			credFile        string
			wantQuotaHeader string
		}{
			{
				name:            "uses quota_project_id from authorized_user JSON",
				credFile:        userWithQuotaPath,
				wantQuotaHeader: "quota-proj-override",
			},
			{
				name:            "falls back to conn.Project when quota_project_id is absent",
				credFile:        userNoQuotaPath,
				wantQuotaHeader: "corp-proj",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var gotAuth, gotQuota, gotPath string
				apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					gotAuth = r.Header.Get("Authorization")
					gotQuota = r.Header.Get("X-Goog-User-Project")
					gotPath = r.URL.Path
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`[{"answer":{"state":"SUCCEEDED","replies":[{"groundedContent":{"content":{"text":"pong"}}}]}}]`))
				}))
				t.Cleanup(apiSrv.Close)

				conn, err := ResolveGeminiEnterpriseConnection(context.Background(), &GeminiEnterpriseEndpoint{
					Project:         "corp-proj",
					Location:        "global",
					Engine:          "eng-42",
					CredentialsFile: tc.credFile,
					BaseURL:         apiSrv.URL,
				})
				if err != nil {
					t.Fatalf("ResolveGeminiEnterpriseConnection: %v", err)
				}

				res, err := conn.Test(context.Background(), "default")
				if err != nil {
					t.Fatalf("conn.Test: %v", err)
				}
				if gotAuth != "Bearer ya29.human-seat-token" {
					t.Fatalf("Authorization = %q, want Bearer ya29.human-seat-token", gotAuth)
				}
				if gotQuota != tc.wantQuotaHeader {
					t.Fatalf("X-Goog-User-Project = %q, want %q", gotQuota, tc.wantQuotaHeader)
				}
				wantPath := "/v1/projects/corp-proj/locations/global/collections/default_collection/engines/eng-42/assistants/default_assistant:streamAssist"
				if gotPath != wantPath {
					t.Fatalf("URL path = %q, want %q", gotPath, wantPath)
				}
				if !strings.Contains(res.Summary(), "eng-42") {
					t.Fatalf("Summary() = %q, missing engine name", res.Summary())
				}
			})
		}
	})

	t.Run("env var fallback chain resolves project, location, engine, assistant, collection", func(t *testing.T) {
		t.Setenv(envCloudSDKCoreProject, "sdk-fallback-proj")
		t.Setenv(envGeminiEnterpriseLocation, "eu")
		t.Setenv(envGeminiEnterpriseAppID, "app-from-env")
		t.Setenv(envGeminiEnterpriseAssistant, "custom-asst")
		t.Setenv(envGeminiEnterpriseCollection, "custom-col")

		conn, err := ResolveGeminiEnterpriseConnection(context.Background(), &GeminiEnterpriseEndpoint{
			CredentialsFile: userNoQuotaPath,
		})
		if err != nil {
			t.Fatalf("ResolveGeminiEnterpriseConnection: %v", err)
		}
		if conn.Project != "sdk-fallback-proj" || conn.Location != "eu" || conn.Engine != "app-from-env" ||
			conn.Assistant != "custom-asst" || conn.Collection != "custom-col" {
			t.Fatalf("unexpected resolved connection: %+v", conn)
		}
	})
}

func TestGeminiEnterpriseStreamsJSONArrayIncrementally(t *testing.T) {
	t.Parallel()

	firstChunkReceived := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "streaming unsupported", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)

		_, _ = w.Write([]byte("[\n" +
			`{"answer":{"state":"IN_PROGRESS","replies":[{"groundedContent":{"content":{"text":"plan step 1","thought":true,"role":"model"}}}]}}`))
		flusher.Flush()

		// Wait until the client consumer receives the first ReasoningDelta
		// BEFORE sending the rest of the JSON array, proving incremental decode.
		select {
		case <-firstChunkReceived:
		case <-r.Context().Done():
			return
		}

		_, _ = w.Write([]byte(",\n" +
			`{"answer":{"state":"IN_PROGRESS","replies":[{"groundedContent":{"content":{"text":"Hello ","thought":false,"role":"model"}}}]}}` + ",\n" +
			`{"answer":{"state":"SUCCEEDED","replies":[{"groundedContent":{"content":{"text":"Enterprise!","thought":false,"role":"model"}}}]},"sessionInfo":{"session":"projects/p/locations/global/collections/default_collection/engines/e/sessions/sess-99"}}` +
			"\n]"))
		flusher.Flush()
	}))
	t.Cleanup(srv.Close)

	gen, err := NewGeminiEnterpriseGenerator(context.Background(), GeminiEnterpriseConfig{
		Connection: GeminiEnterpriseConnection{
			Project:    "p",
			Location:   "global",
			Collection: "default_collection",
			Engine:     "e",
			Assistant:  "default_assistant",
			BaseURL:    srv.URL,
		},
		HTTPClient: srv.Client(),
		Model:      "default",
	})
	if err != nil {
		t.Fatalf("NewGeminiEnterpriseGenerator: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	ch, err := gen.GenerateContentStream(ctx, &GenerateRequest{
		Messages: []Message{{Role: RoleUser, Parts: []Part{{Text: "hi"}}}},
	})
	if err != nil {
		t.Fatalf("GenerateContentStream: %v", err)
	}

	var reasoning, text strings.Builder
	var sawDone bool
	closedGate := false
	for sr := range ch {
		if sr.Error != nil {
			t.Fatalf("stream error: %v", sr.Error)
		}
		if sr.ReasoningDelta != "" {
			reasoning.WriteString(sr.ReasoningDelta)
			if !closedGate {
				closedGate = true
				close(firstChunkReceived)
			}
		}
		if sr.TextDelta != "" {
			text.WriteString(sr.TextDelta)
		}
		if sr.Done {
			sawDone = true
		}
	}

	if reasoning.String() != "plan step 1" {
		t.Fatalf("reasoning = %q, want %q", reasoning.String(), "plan step 1")
	}
	if text.String() != "Hello Enterprise!" {
		t.Fatalf("text = %q, want %q", text.String(), "Hello Enterprise!")
	}
	if !sawDone {
		t.Fatal("missing Done=true chunk")
	}
	state, _ := gen.snapshotChain()
	if state.sessionName != "projects/p/locations/global/collections/default_collection/engines/e/sessions/sess-99" {
		t.Fatalf("captured session = %q", state.sessionName)
	}
}

func TestGeminiEnterpriseSSEAndErrorHandling(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name         string
		httpStatus   int
		contentType  string
		body         string
		wantText     string
		wantReason   string
		wantErrSub   string
		wantSentinel error
	}{
		{
			name:        "SSE stream with thought and answer",
			httpStatus:  http.StatusOK,
			contentType: "text/event-stream",
			body: "data: {\"answer\":{\"replies\":[{\"groundedContent\":{\"content\":{\"text\":\"thinking...\",\"thought\":true}}}]}}\n\n" +
				"data: {\"answer\":{\"state\":\"SUCCEEDED\",\"replies\":[{\"groundedContent\":{\"content\":{\"text\":\"SSE answer\",\"thought\":false}}}]},\"sessionInfo\":{\"session\":\"s-sse\"}}\n\n" +
				"data: [DONE]\n\n",
			wantReason: "thinking...",
			wantText:   "SSE answer",
		},
		{
			name:        "403 USER_PROJECT_DENIED actionable quota hint",
			httpStatus:  http.StatusForbidden,
			contentType: "application/json",
			body:        `{"error":{"code":403,"message":"Caller does not have required permission to use project p.","status":"PERMISSION_DENIED","details":[{"reason":"USER_PROJECT_DENIED"}]}}`,
			wantErrSub:  "set-quota-project p",
		},
		{
			name:        "403 PERMISSION_DENIED seat license and role hint",
			httpStatus:  http.StatusForbidden,
			contentType: "application/json",
			body:        `{"error":{"code":403,"message":"Permission 'discoveryengine.assistants.assist' denied.","status":"PERMISSION_DENIED"}}`,
			wantErrSub:  "roles/discoveryengine.agentspaceUser",
		},
		{
			name:         "404 NOT_FOUND array-wrapped error names engine and location",
			httpStatus:   http.StatusNotFound,
			contentType:  "application/json",
			body:         `[{"error":{"code":404,"message":"Engine projects/p/locations/us/collections/default_collection/engines/missing not found.","status":"NOT_FOUND"}}]`,
			wantErrSub:   `engine "missing"`,
			wantSentinel: ErrModelNotFound,
		},
		{
			name:        "stream answer state FAILED surfaces skipped reasons",
			httpStatus:  http.StatusOK,
			contentType: "application/json",
			body:        `[{"answer":{"state":"FAILED","assistSkippedReasons":["NON_ASSIST_SEEKING_QUERY_IGNORED"]}}]`,
			wantErrSub:  "state=FAILED",
		},
		{
			name:        "Model Armor customerPolicyEnforcementResult BLOCK",
			httpStatus:  http.StatusOK,
			contentType: "application/json",
			body:        `[{"answer":{"state":"SUCCEEDED","customerPolicyEnforcementResult":{"verdict":"BLOCK"}}}]`,
			wantErrSub:  "Model Armor verdict: BLOCK",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", tc.contentType)
				w.WriteHeader(tc.httpStatus)
				_, _ = w.Write([]byte(tc.body))
			}))
			t.Cleanup(srv.Close)

			gen, err := NewGeminiEnterpriseGenerator(context.Background(), GeminiEnterpriseConfig{
				Connection: GeminiEnterpriseConnection{
					Project:      "p",
					Location:     "us",
					Collection:   "default_collection",
					Engine:       "missing",
					Assistant:    "default_assistant",
					QuotaProject: "p",
					BaseURL:      srv.URL,
				},
				HTTPClient: srv.Client(),
			})
			if err != nil {
				t.Fatalf("NewGeminiEnterpriseGenerator: %v", err)
			}

			ch, err := gen.GenerateContentStream(context.Background(), &GenerateRequest{
				Messages: []Message{{Role: RoleUser, Parts: []Part{{Text: "hello"}}}},
			})
			if err != nil {
				t.Fatalf("GenerateContentStream: %v", err)
			}

			var text, reason strings.Builder
			var streamErr error
			for sr := range ch {
				if sr.Error != nil {
					streamErr = sr.Error
				}
				text.WriteString(sr.TextDelta)
				reason.WriteString(sr.ReasoningDelta)
			}

			if tc.wantErrSub != "" {
				if streamErr == nil || !strings.Contains(streamErr.Error(), tc.wantErrSub) {
					t.Fatalf("streamErr = %v, want containing %q", streamErr, tc.wantErrSub)
				}
				if tc.wantSentinel != nil && !errors.Is(streamErr, tc.wantSentinel) {
					t.Fatalf("streamErr = %v, want errors.Is(%v)", streamErr, tc.wantSentinel)
				}
				return
			}
			if streamErr != nil {
				t.Fatalf("unexpected stream error: %v", streamErr)
			}
			if text.String() != tc.wantText || reason.String() != tc.wantReason {
				t.Fatalf("got text=%q reason=%q; want text=%q reason=%q", text.String(), reason.String(), tc.wantText, tc.wantReason)
			}
		})
	}
}

func TestGeminiEnterpriseAssistChainStateAndInvariants(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	var captured []streamAssistRequest
	sessionSeq := 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req streamAssistRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		captured = append(captured, req)
		sess := req.Session
		if sess == "" {
			sessionSeq++
			sess = fmt.Sprintf("projects/p/locations/global/collections/default_collection/engines/e/sessions/s-%d", sessionSeq)
		}
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `[{"answer":{"state":"SUCCEEDED","replies":[{"groundedContent":{"content":{"text":"ok"}}}]},"sessionInfo":{"session":%q}}]`, sess)
	}))
	t.Cleanup(srv.Close)

	gen, err := NewGeminiEnterpriseGenerator(context.Background(), GeminiEnterpriseConfig{
		Connection: GeminiEnterpriseConnection{
			Project:    "p",
			Location:   "global",
			Collection: "default_collection",
			Engine:     "e",
			Assistant:  "default_assistant",
			BaseURL:    srv.URL,
		},
		HTTPClient: srv.Client(),
		Model:      "default",
	})
	if err != nil {
		t.Fatalf("NewGeminiEnterpriseGenerator: %v", err)
	}

	drain := func(req *GenerateRequest) {
		t.Helper()
		ch, err := gen.GenerateContentStream(context.Background(), req)
		if err != nil {
			t.Fatalf("GenerateContentStream: %v", err)
		}
		for sr := range ch {
			if sr.Error != nil {
				t.Fatalf("stream error: %v", sr.Error)
			}
		}
	}

	const sysV1 = "You are Sagittarius."
	m0 := Message{Role: RoleUser, Parts: []Part{{Text: "first question"}}}
	m1 := Message{Role: RoleModel, Provider: string(config.BuiltInGeminiEnterprise), Parts: []Part{{Text: "ok"}}}
	m2 := Message{Role: RoleUser, Parts: []Part{{Text: "second question"}}}
	m3 := Message{Role: RoleModel, Provider: string(config.BuiltInGeminiEnterprise), Parts: []Part{{Text: "ok"}}}
	m4 := Message{Role: RoleUser, Parts: []Part{{Text: "third question"}}}

	// 1. Turn 1 bootstraps fresh session with <system_instructions> and <user_request>, omitting modelId for "default".
	drain(&GenerateRequest{
		SystemInstruction: sysV1,
		Messages:          []Message{m0},
	})
	if got := captured[0]; got.Session != "" || got.GenerationSpec != nil ||
		!strings.Contains(got.Query.Text, "<system_instructions>") ||
		!strings.Contains(got.Query.Text, "first question") {
		t.Fatalf("Turn 1 wire = %+v", got)
	}

	// 2. OneShot request mid-conversation bypasses chain and does NOT overwrite s-1.
	drain(&GenerateRequest{
		SystemInstruction: "Summarize title",
		Messages:          []Message{{Role: RoleUser, Parts: []Part{{Text: "generate a short title"}}}},
		OneShot:           true,
	})
	if got := captured[1]; got.Session != "" || !strings.Contains(got.Query.Text, "generate a short title") {
		t.Fatalf("OneShot wire = %+v", got)
	}

	// 3. Turn 2 continues s-1 with ONLY m2 (no <system_instructions> or <conversation_history>).
	drain(&GenerateRequest{
		SystemInstruction: sysV1,
		Messages:          []Message{m0, m1, m2},
	})
	if got := captured[2]; !strings.HasSuffix(got.Session, "/s-1") || got.Query.Text != "second question" {
		t.Fatalf("Turn 2 wire = %+v, want session s-1 and delta-only query.text", got)
	}

	// 4. DebugWireRequest inspects Turn 3 continuation without mutating chain state.
	rawDebug, err := gen.DebugWireRequest(&GenerateRequest{
		SystemInstruction: sysV1,
		Messages:          []Message{m0, m1, m2, m3, m4},
	})
	if err != nil {
		t.Fatalf("DebugWireRequest: %v", err)
	}
	if !strings.Contains(string(rawDebug), "/s-1") || !strings.Contains(string(rawDebug), "third question") {
		t.Fatalf("DebugWireRequest = %s", rawDebug)
	}

	// 5. sysHash change forces a fresh session (s-3) with <conversation_history>.
	drain(&GenerateRequest{
		SystemInstruction: "Updated system prompt.",
		Messages:          []Message{m0, m1, m2, m3, m4},
	})
	if got := captured[3]; got.Session != "" ||
		!strings.Contains(got.Query.Text, "<conversation_history>") ||
		!strings.Contains(got.Query.Text, "<user_request>\nthird question\n</user_request>") {
		t.Fatalf("sysHash change wire = %+v", got)
	}

	// 6. Mid-session /model switch to gemini-2.5-pro sets generationSpec.modelId and starts fresh.
	m5 := Message{Role: RoleModel, Provider: string(config.BuiltInGeminiEnterprise), Parts: []Part{{Text: "ok"}}}
	m6 := Message{Role: RoleUser, Parts: []Part{{Text: "fourth question"}}}
	drain(&GenerateRequest{
		Model:             "gemini-2.5-pro",
		SystemInstruction: "Updated system prompt.",
		Messages:          []Message{m0, m1, m2, m3, m4, m5, m6},
	})
	if got := captured[4]; got.Session != "" || got.GenerationSpec == nil || got.GenerationSpec.ModelID != "gemini-2.5-pro" {
		t.Fatalf("model switch wire = %+v", got)
	}

	// 7. ResetResponseChain forces fresh bootstrap even when prefix and model match.
	gen.ResetResponseChain()
	m7 := Message{Role: RoleModel, Provider: string(config.BuiltInGeminiEnterprise), Parts: []Part{{Text: "ok"}}}
	m8 := Message{Role: RoleUser, Parts: []Part{{Text: "after reset"}}}
	drain(&GenerateRequest{
		Model:             "gemini-2.5-pro",
		SystemInstruction: "Updated system prompt.",
		Messages:          []Message{m0, m1, m2, m3, m4, m5, m6, m7, m8},
	})
	if got := captured[5]; got.Session != "" || !strings.Contains(got.Query.Text, "<conversation_history>") {
		t.Fatalf("after ResetResponseChain wire = %+v", got)
	}

	// 8. Foreign provider provenance (--resume / provider switch) rejects continuation.
	foreignReply := Message{Role: RoleModel, Provider: "anthropic", Parts: []Part{{Text: "from claude"}}}
	m9 := Message{Role: RoleUser, Parts: []Part{{Text: "after foreign reply"}}}
	drain(&GenerateRequest{
		Model:             "gemini-2.5-pro",
		SystemInstruction: "Updated system prompt.",
		Messages:          []Message{m0, m1, m2, m3, m4, m5, m6, m7, m8, foreignReply, m9},
	})
	if got := captured[6]; got.Session != "" {
		t.Fatalf("foreign provider reply reused session: %+v", got)
	}
}

func TestGeminiEnterpriseOptInToolCallShim(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	var requests []streamAssistRequest
	turn := 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req streamAssistRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		turn++
		curTurn := turn
		requests = append(requests, req)
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		if curTurn == 1 {
			// Split <sagittarius_tool_call> across multiple chunks AND include an
			// ordinary '<' in prose to verify holdback never mangles normal code/math.
			_, _ = w.Write([]byte("[\n" +
				`{"answer":{"state":"IN_PROGRESS","replies":[{"groundedContent":{"content":{"text":"Checking a < b in main.go.\n<sagittarius_tool","thought":false}}}]}}` + ",\n" +
				`{"answer":{"state":"IN_PROGRESS","replies":[{"groundedContent":{"content":{"text":"_call>{\"name\":\"read_file\",\"arguments\":{\"path\":\"main.go\"}}</sagittarius_","thought":false}}}]}}` + ",\n" +
				`{"answer":{"state":"SUCCEEDED","replies":[{"groundedContent":{"content":{"text":"tool_call>","thought":false}}}]},"sessionInfo":{"session":"sess-tools-1"}}` +
				"\n]"))
			return
		}
		if curTurn == 2 {
			// Round 2 emits a second read_file tool call whose argument contains a
			// literal "</sagittarius_tool_call>" inside a JSON string value.
			_, _ = w.Write([]byte("[\n" +
				`{"answer":{"state":"IN_PROGRESS","replies":[{"groundedContent":{"content":{"text":"<sagittarius_tool_call>{\"name\":\"read_file\",\"arguments\":{\"path\":\"sub.go\",\"note\":\"literal \\\"</sagittarius_tool_call>\\\" inside string\"","thought":false}}}]}}` + ",\n" +
				`{"answer":{"state":"SUCCEEDED","replies":[{"groundedContent":{"content":{"text":"}}</sagittarius_tool_call>","thought":false}}}]},"sessionInfo":{"session":"sess-tools-1"}}` +
				"\n]"))
			return
		}
		_, _ = w.Write([]byte(`[{"answer":{"state":"SUCCEEDED","replies":[{"groundedContent":{"content":{"text":"main.go looks clean.","thought":false}}}]},"sessionInfo":{"session":"sess-tools-1"}}]`))
	}))
	t.Cleanup(srv.Close)

	gen, err := NewGeminiEnterpriseGenerator(context.Background(), GeminiEnterpriseConfig{
		Connection: GeminiEnterpriseConnection{
			Project:    "p",
			Location:   "global",
			Collection: "default_collection",
			Engine:     "e",
			Assistant:  "default_assistant",
			BaseURL:    srv.URL,
		},
		HTTPClient:   srv.Client(),
		ToolsEnabled: true,
	})
	if err != nil {
		t.Fatalf("NewGeminiEnterpriseGenerator: %v", err)
	}

	tools := []ToolDeclaration{{
		Name:        "read_file",
		Description: "Read a workspace file",
		Parameters: map[string]any{
			"type":       "object",
			"properties": map[string]any{"path": map[string]any{"type": "string"}},
		},
	}}

	// Turn 1: model emits prose + split <sagittarius_tool_call>.
	ch1, err := gen.GenerateContentStream(context.Background(), &GenerateRequest{
		SystemInstruction: "Be concise.",
		Tools:             tools,
		Messages:          []Message{{Role: RoleUser, Parts: []Part{{Text: "inspect main.go"}}}},
	})
	if err != nil {
		t.Fatalf("Turn 1 GenerateContentStream: %v", err)
	}

	var prose1 strings.Builder
	var calls1 []ToolCall
	for sr := range ch1 {
		if sr.Error != nil {
			t.Fatalf("Turn 1 stream error: %v", sr.Error)
		}
		if strings.Contains(sr.TextDelta, "<sagittarius_tool_call") || strings.Contains(sr.TextDelta, "</sagittarius_tool_call>") {
			t.Fatalf("raw tool XML leaked into TextDelta: %q", sr.TextDelta)
		}
		prose1.WriteString(sr.TextDelta)
		calls1 = append(calls1, sr.ToolCalls...)
	}

	validToolIDRE := regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)
	readFileIDRE := regexp.MustCompile(`^call_read_file_[0-9a-f]{8}_[0-9]+$`)

	if prose1.String() != "Checking a < b in main.go.\n" {
		t.Fatalf("Turn 1 prose = %q", prose1.String())
	}
	if len(calls1) != 1 || !validToolIDRE.MatchString(calls1[0].ID) || !readFileIDRE.MatchString(calls1[0].ID) ||
		calls1[0].Name != "read_file" || calls1[0].Args["path"] != "main.go" {
		t.Fatalf("Turn 1 ToolCalls = %+v", calls1)
	}
	if !strings.Contains(requests[0].Query.Text, "<sagittarius_tools>") {
		t.Fatalf("Turn 1 missing <sagittarius_tools> declaration block: %s", requests[0].Query.Text)
	}

	// Round 2: FunctionResponse sent back over chained session; model emits a second
	// read_file call whose string argument contains literal "</sagittarius_tool_call>".
	ch2, err := gen.GenerateContentStream(context.Background(), &GenerateRequest{
		SystemInstruction: "Be concise.",
		Tools:             tools,
		Messages: []Message{
			{Role: RoleUser, Parts: []Part{{Text: "inspect main.go"}}},
			{
				Role:     RoleModel,
				Provider: string(config.BuiltInGeminiEnterprise),
				Parts:    []Part{{Text: prose1.String()}, {FunctionCall: &calls1[0]}},
			},
			{
				Role: RoleUser,
				Parts: []Part{{
					FunctionResponse: &FunctionResponse{
						Name:     "read_file",
						CallID:   calls1[0].ID,
						Response: map[string]any{"content": "package main\n"},
					},
				}},
			},
		},
	})
	if err != nil {
		t.Fatalf("Round 2 GenerateContentStream: %v", err)
	}

	var prose2 strings.Builder
	var calls2 []ToolCall
	for sr := range ch2 {
		if sr.Error != nil {
			t.Fatalf("Round 2 stream error: %v", sr.Error)
		}
		if sr.TextDelta != "" {
			t.Fatalf("Round 2 leaked fragment into TextDelta: %q", sr.TextDelta)
		}
		prose2.WriteString(sr.TextDelta)
		calls2 = append(calls2, sr.ToolCalls...)
	}
	if len(calls2) != 1 || !validToolIDRE.MatchString(calls2[0].ID) || !readFileIDRE.MatchString(calls2[0].ID) {
		t.Fatalf("Round 2 ToolCalls = %+v", calls2)
	}
	if calls2[0].ID == calls1[0].ID {
		t.Fatalf("Round 1 and Round 2 tool call IDs collided: %q", calls1[0].ID)
	}
	if wantNote := `literal "</sagittarius_tool_call>" inside string`; calls2[0].Args["note"] != wantNote {
		t.Fatalf("Round 2 note arg = %q, want %q", calls2[0].Args["note"], wantNote)
	}
	if requests[1].Session != "sess-tools-1" {
		t.Fatalf("Round 2 session = %q, want sess-tools-1", requests[1].Session)
	}
	wantResult := fmt.Sprintf(`<sagittarius_tool_result id=%q name="read_file">{"content":"package main\n"}</sagittarius_tool_result>`, calls1[0].ID)
	if requests[1].Query.Text != wantResult {
		t.Fatalf("Round 2 query.text = %q, want %q", requests[1].Query.Text, wantResult)
	}

	// Round 3: final assistant text after second tool response.
	ch3, err := gen.GenerateContentStream(context.Background(), &GenerateRequest{
		SystemInstruction: "Be concise.",
		Tools:             tools,
		Messages: []Message{
			{Role: RoleUser, Parts: []Part{{Text: "inspect main.go"}}},
			{
				Role:     RoleModel,
				Provider: string(config.BuiltInGeminiEnterprise),
				Parts:    []Part{{Text: prose1.String()}, {FunctionCall: &calls1[0]}},
			},
			{
				Role: RoleUser,
				Parts: []Part{{
					FunctionResponse: &FunctionResponse{
						Name:     "read_file",
						CallID:   calls1[0].ID,
						Response: map[string]any{"content": "package main\n"},
					},
				}},
			},
			{
				Role:     RoleModel,
				Provider: string(config.BuiltInGeminiEnterprise),
				Parts:    []Part{{FunctionCall: &calls2[0]}},
			},
			{
				Role: RoleUser,
				Parts: []Part{{
					FunctionResponse: &FunctionResponse{
						Name:     "read_file",
						CallID:   calls2[0].ID,
						Response: map[string]any{"content": "package sub\n"},
					},
				}},
			},
		},
	})
	if err != nil {
		t.Fatalf("Round 3 GenerateContentStream: %v", err)
	}
	var prose3 strings.Builder
	for sr := range ch3 {
		if sr.Error != nil {
			t.Fatalf("Round 3 stream error: %v", sr.Error)
		}
		prose3.WriteString(sr.TextDelta)
	}
	if prose3.String() != "main.go looks clean." {
		t.Fatalf("Round 3 prose = %q", prose3.String())
	}

	// Sanitization of MCP/punctuation/overlong tool names stays Anthropic-safe.
	for _, rawName := range []string{
		"mcp.server/search:files_with_a_very_long_identifier_exceeding_limit",
		"...",
	} {
		id := mintEnterpriseToolCallID(rawName)
		if !validToolIDRE.MatchString(id) {
			t.Fatalf("mintEnterpriseToolCallID(%q) = %q, invalid pattern", rawName, id)
		}
	}
}

func TestGeminiEnterpriseFailedTurnClearsChainAndHTML200Rejected(t *testing.T) {
	t.Parallel()

	t.Run("failed main turn clears stale session while failed OneShot preserves chain", func(t *testing.T) {
		t.Parallel()

		var mu sync.Mutex
		var captured []streamAssistRequest
		mode := "ok"
		sessSeq := 0

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req streamAssistRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			mu.Lock()
			captured = append(captured, req)
			curMode := mode
			sess := req.Session
			if sess == "" && curMode == "ok" {
				sessSeq++
				sess = fmt.Sprintf("sess-%d", sessSeq)
			}
			mu.Unlock()

			switch curMode {
			case "404":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":{"code":404,"message":"Session sess-1 expired.","status":"NOT_FOUND"}}`))
			case "html200":
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("<html>Sign in</html>"))
			default:
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `[{"answer":{"state":"SUCCEEDED","replies":[{"groundedContent":{"content":{"text":"ok"}}}]},"sessionInfo":{"session":%q}}]`, sess)
			}
		}))
		t.Cleanup(srv.Close)

		gen, err := NewGeminiEnterpriseGenerator(context.Background(), GeminiEnterpriseConfig{
			Connection: GeminiEnterpriseConnection{
				Project:    "p",
				Location:   "global",
				Collection: "default_collection",
				Engine:     "e",
				Assistant:  "default_assistant",
				BaseURL:    srv.URL,
			},
			HTTPClient: srv.Client(),
		})
		if err != nil {
			t.Fatalf("NewGeminiEnterpriseGenerator: %v", err)
		}

		runStream := func(req *GenerateRequest) error {
			ch, sErr := gen.GenerateContentStream(context.Background(), req)
			if sErr != nil {
				return sErr
			}
			var streamErr error
			for sr := range ch {
				if sr.Error != nil {
					streamErr = sr.Error
				}
			}
			return streamErr
		}

		m0 := Message{Role: RoleUser, Parts: []Part{{Text: "turn 1"}}}
		m1 := Message{Role: RoleModel, Provider: string(config.BuiltInGeminiEnterprise), Parts: []Part{{Text: "ok"}}}
		m2 := Message{Role: RoleUser, Parts: []Part{{Text: "turn 2"}}}
		m3 := Message{Role: RoleUser, Parts: []Part{{Text: "turn 3 retry"}}}

		// Turn 1 succeeds and establishes sess-1.
		if err := runStream(&GenerateRequest{SystemInstruction: "sys", Messages: []Message{m0}}); err != nil {
			t.Fatalf("Turn 1 error: %v", err)
		}
		if state, _ := gen.snapshotChain(); state.sessionName != "sess-1" {
			t.Fatalf("Turn 1 session = %q, want sess-1", state.sessionName)
		}

		// Failed OneShot (HTTP 200 HTML SSO page) surfaces error and preserves sess-1!
		mu.Lock()
		mode = "html200"
		mu.Unlock()
		oneShotErr := runStream(&GenerateRequest{
			Messages: []Message{{Role: RoleUser, Parts: []Part{{Text: "autotitle"}}}},
			OneShot:  true,
		})
		if oneShotErr == nil || !strings.Contains(oneShotErr.Error(), "<html>Sign in</html>") {
			t.Fatalf("OneShot HTML 200 error = %v, want preview containing <html>Sign in</html>", oneShotErr)
		}
		if state, _ := gen.snapshotChain(); state.sessionName != "sess-1" {
			t.Fatalf("failed OneShot clobbered main chain: %+v", state)
		}

		// Turn 2 main turn receives HTTP 200 <html>Sign in</html>: surfaces error and does NOT advance chain (clears stale chain).
		htmlTurnErr := runStream(&GenerateRequest{
			SystemInstruction: "sys",
			Messages:          []Message{m0, m1, m2},
		})
		if htmlTurnErr == nil || !strings.Contains(htmlTurnErr.Error(), "<html>Sign in</html>") {
			t.Fatalf("Turn 2 HTML 200 error = %v, want preview containing <html>Sign in</html>", htmlTurnErr)
		}
		if state, _ := gen.snapshotChain(); state.sessionName != "" || state.syncedCount != 0 {
			t.Fatalf("Turn 2 HTML 200 left non-empty chain state: %+v", state)
		}

		// Re-establish sess-2, then fail next main turn with HTTP 404 expired session,
		// and assert Turn 3 bootstraps cleanly with session == "".
		mu.Lock()
		mode = "ok"
		mu.Unlock()
		if err := runStream(&GenerateRequest{SystemInstruction: "sys", Messages: []Message{m0}}); err != nil {
			t.Fatalf("re-bootstrap error: %v", err)
		}
		if state, _ := gen.snapshotChain(); state.sessionName != "sess-2" {
			t.Fatalf("re-bootstrap session = %q, want sess-2", state.sessionName)
		}

		mu.Lock()
		mode = "404"
		mu.Unlock()
		if err := runStream(&GenerateRequest{SystemInstruction: "sys", Messages: []Message{m0, m1, m2}}); err == nil {
			t.Fatal("expected HTTP 404 on Turn 2 to return error")
		}
		if state, _ := gen.snapshotChain(); state.sessionName != "" {
			t.Fatalf("Turn 2 404 retained stale session %q", state.sessionName)
		}

		mu.Lock()
		mode = "ok"
		mu.Unlock()
		if err := runStream(&GenerateRequest{SystemInstruction: "sys", Messages: []Message{m0, m1, m3}}); err != nil {
			t.Fatalf("Turn 3 recovery error: %v", err)
		}
		lastReq := captured[len(captured)-1]
		if lastReq.Session != "" || !strings.Contains(lastReq.Query.Text, "<conversation_history>") {
			t.Fatalf("Turn 3 wire reused stale session instead of clean bootstrap: %+v", lastReq)
		}
	})
}

func TestGeminiEnterpriseEndpointSettingsDiscoveryAndGuides(t *testing.T) {
	clearEnterpriseEnv(t)

	s := &config.Settings{Providers: &config.ProvidersSettings{}}

	// Unconfigured gemini-enterprise stays hidden in ActiveModelsFor.
	if models := ActiveModelsFor(s, "enterprise"); len(models) != 0 {
		t.Fatalf("unconfigured ActiveModelsFor(enterprise) = %v, want empty", models)
	}

	// Default ToolsEnabled for gemini-enterprise is false.
	epDefault, err := ResolveEndpointForProvider(s, "enterprise")
	if err != nil {
		t.Fatalf("ResolveEndpointForProvider(enterprise): %v", err)
	}
	if epDefault.ToolsEnabled {
		t.Fatal("gemini-enterprise ToolsEnabled defaulted to true, want false")
	}

	// ApplyProviderSetting + InstanceSettingValues + ClearProviderSetting.
	for k, v := range map[string]string{
		"project":     "123456789012",
		"location":    "us",
		"engine":      "corp-app-1",
		"assistant":   "default_assistant",
		"collection":  "default_collection",
		"enableTools": "true",
	} {
		if err := ApplyProviderSetting(s, "agentspace", k, v); err != nil {
			t.Fatalf("ApplyProviderSetting(%s=%s): %v", k, v, err)
		}
	}

	vals := InstanceSettingValues(s, string(config.BuiltInGeminiEnterprise))
	if vals["engine"] != "corp-app-1" || vals["assistant"] != "default_assistant" ||
		vals["collection"] != "default_collection" || vals["enableTools"] != "true" {
		t.Fatalf("InstanceSettingValues = %v", vals)
	}

	// Configured gemini-enterprise appears in ActiveModelsFor with "default".
	if models := ActiveModelsFor(s, "enterprise"); len(models) != 1 || models[0] != "default" {
		t.Fatalf("configured ActiveModelsFor(enterprise) = %v, want [default]", models)
	}

	epConfigured, err := ResolveEndpointForProvider(s, "enterprise")
	if err != nil {
		t.Fatalf("ResolveEndpointForProvider configured: %v", err)
	}
	if !epConfigured.ToolsEnabled || epConfigured.Enterprise == nil || epConfigured.Enterprise.Engine != "corp-app-1" {
		t.Fatalf("epConfigured = %+v, enterprise = %+v", epConfigured, epConfigured.Enterprise)
	}

	// Invalid path traversal segment rejected by ApplyProviderSetting.
	if err := ApplyProviderSetting(s, "enterprise", "engine", "../bad"); err == nil {
		t.Fatal("expected path traversal in engine setting to fail")
	}

	if err := ClearProviderSetting(s, "enterprise", "assistant"); err != nil {
		t.Fatalf("ClearProviderSetting(assistant): %v", err)
	}
	if got := InstanceSettingValues(s, "enterprise")["assistant"]; got != "" {
		t.Fatalf("assistant after clear = %q, want empty", got)
	}

	// DiscoverGeminiEnterpriseModels falls back to ["default", "gemini-2.5-pro", "gemini-2.5-flash"] when no ADC is configured.
	discovered, err := DiscoverGeminiEnterpriseModels(context.Background(), epConfigured.Enterprise)
	if err != nil {
		t.Fatalf("DiscoverGeminiEnterpriseModels: %v", err)
	}
	if len(discovered) != 3 || discovered[0].ID != "default" || discovered[1].ID != "gemini-2.5-pro" || discovered[2].ID != "gemini-2.5-flash" {
		t.Fatalf("DiscoverGeminiEnterpriseModels = %+v", discovered)
	}

	// Cache identity changes when engine, CLOUDSDK_CONFIG, or default ADC file ModTime/Size changes.
	id1 := enterpriseCacheIdentity(epConfigured.Enterprise)
	id2 := enterpriseCacheIdentity(&GeminiEnterpriseEndpoint{Project: "123456789012", Location: "us", Engine: "other-app"})
	if id1 == id2 {
		t.Fatalf("enterpriseCacheIdentity did not change across engines: %q", id1)
	}
	cfgDirA := t.TempDir()
	cfgDirB := t.TempDir()
	t.Setenv(envCloudSDKConfig, cfgDirA)
	idCfgA := enterpriseCacheIdentity(epConfigured.Enterprise)
	t.Setenv(envCloudSDKConfig, cfgDirB)
	idCfgB := enterpriseCacheIdentity(epConfigured.Enterprise)
	if idCfgA == idCfgB {
		t.Fatalf("enterpriseCacheIdentity did not change across CLOUDSDK_CONFIG: %q", idCfgA)
	}
	adcPathB := filepath.Join(cfgDirB, gcloudADCFileName)
	if err := os.WriteFile(adcPathB, []byte(`{"type":"authorized_user","refresh_token":"v1"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	idWithADC1 := enterpriseCacheIdentity(epConfigured.Enterprise)
	if idWithADC1 == idCfgB {
		t.Fatalf("enterpriseCacheIdentity did not change after creating gcloud ADC file: %q", idWithADC1)
	}
	if err := os.WriteFile(adcPathB, []byte(`{"type":"authorized_user","refresh_token":"v1","quota_project_id":"new-qp"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	idWithADC2 := enterpriseCacheIdentity(epConfigured.Enterprise)
	if idWithADC2 == idWithADC1 {
		t.Fatalf("enterpriseCacheIdentity did not change after updating gcloud ADC quota_project_id: %q", idWithADC2)
	}

	// Setup guides clarify licensing distinction.
	vGuide := VertexSetupGuide("proj-1")
	if !strings.Contains(vGuide, "Gemini Enterprise (enterprise)") || !strings.Contains(vGuide, "aiplatform.googleapis.com") {
		t.Fatalf("VertexSetupGuide missing enterprise redirect note:\n%s", vGuide)
	}
	eGuide := GeminiEnterpriseSetupGuide("proj-1", "eng-1")
	for _, want := range []string{
		"gcloud auth application-default login",
		"gcloud auth application-default set-quota-project proj-1",
		"roles/discoveryengine.agentspaceUser",
		"roles/serviceusage.serviceUsageConsumer",
		"discoveryengine.googleapis.com",
		"eng-1",
	} {
		if !strings.Contains(eGuide, want) {
			t.Fatalf("GeminiEnterpriseSetupGuide missing %q:\n%s", want, eGuide)
		}
	}
}

type captureConfigStreamer struct {
	gotCfg *genai.GenerateContentConfig
}

func (c *captureConfigStreamer) GenerateContentStream(
	_ context.Context,
	_ string,
	_ []*genai.Content,
	cfg *genai.GenerateContentConfig,
) iter.Seq2[*genai.GenerateContentResponse, error] {
	c.gotCfg = cfg
	return func(yield func(*genai.GenerateContentResponse, error) bool) {
		yield(&genai.GenerateContentResponse{
			Candidates: []*genai.Candidate{{
				Content: &genai.Content{Parts: []*genai.Part{{Text: "ok"}}},
			}},
		}, nil)
	}
}

func TestOpenAIChatAndGeminiToolsDisabled(t *testing.T) {
	t.Parallel()

	sampleTools := []ToolDeclaration{{
		Name:        "read_file",
		Description: "read file",
		Parameters:  map[string]any{"type": "object"},
	}}
	sampleReq := &GenerateRequest{
		Messages: []Message{{Role: RoleUser, Parts: []Part{{Text: "hi"}}}},
		Tools:    sampleTools,
	}

	// OpenAIChatConfig{} zero-value keeps tools enabled; ToolsDisabled=true omits tools.
	chatEnabled, err := NewOpenAIChatGenerator(OpenAIChatConfig{
		BaseURL: "http://127.0.0.1:8000/v1",
		Model:   "qwen",
	})
	if err != nil {
		t.Fatalf("NewOpenAIChatGenerator enabled: %v", err)
	}
	rawEnabled, err := chatEnabled.DebugWireRequest(sampleReq)
	if err != nil || !strings.Contains(string(rawEnabled), `"tools"`) {
		t.Fatalf("default OpenAIChatGenerator omitted tools: %s, err=%v", rawEnabled, err)
	}

	chatDisabled, err := NewOpenAIChatGenerator(OpenAIChatConfig{
		BaseURL:       "http://127.0.0.1:8000/v1",
		Model:         "qwen",
		ToolsDisabled: true,
	})
	if err != nil {
		t.Fatalf("NewOpenAIChatGenerator disabled: %v", err)
	}
	rawDisabled, err := chatDisabled.DebugWireRequest(sampleReq)
	if err != nil || strings.Contains(string(rawDisabled), `"tools"`) {
		t.Fatalf("ToolsDisabled OpenAIChatGenerator still sent tools: %s, err=%v", rawDisabled, err)
	}
	if len(sampleReq.Tools) != 1 {
		t.Fatal("OpenAIChatGenerator mutated caller GenerateRequest.Tools")
	}

	// GeminiGenerator with ToolsDisabled=true omits Tools from GenerateContentConfig.
	capEnabled := &captureConfigStreamer{}
	gemEnabled, err := NewGeminiGenerator(context.Background(), GeminiConfig{
		Model:    "gemini-2.5-flash",
		Streamer: capEnabled,
	})
	if err != nil {
		t.Fatalf("NewGeminiGenerator enabled: %v", err)
	}
	chE, err := gemEnabled.GenerateContentStream(context.Background(), sampleReq)
	if err != nil {
		t.Fatalf("gemEnabled stream: %v", err)
	}
	for range chE {
	}
	if capEnabled.gotCfg == nil || len(capEnabled.gotCfg.Tools) == 0 {
		t.Fatal("default GeminiGenerator omitted Tools")
	}

	capDisabled := &captureConfigStreamer{}
	gemDisabled, err := NewGeminiGenerator(context.Background(), GeminiConfig{
		Model:         "gemini-2.5-flash",
		Streamer:      capDisabled,
		ToolsDisabled: true,
	})
	if err != nil {
		t.Fatalf("NewGeminiGenerator disabled: %v", err)
	}
	chD, err := gemDisabled.GenerateContentStream(context.Background(), sampleReq)
	if err != nil {
		t.Fatalf("gemDisabled stream: %v", err)
	}
	for range chD {
	}
	if capDisabled.gotCfg == nil || len(capDisabled.gotCfg.Tools) != 0 {
		t.Fatalf("ToolsDisabled GeminiGenerator sent Tools: %+v", capDisabled.gotCfg.Tools)
	}
}

func TestDiscoverGeminiEnterpriseModelsQueriesEngineModelConfigs(t *testing.T) {
	clearEnterpriseEnv(t)
	stubEnterpriseTokenServer(t, "ent-discover-token")

	credPath := filepath.Join(t.TempDir(), "user-adc.json")
	if err := os.WriteFile(credPath, []byte(`{"type":"authorized_user","client_id":"cid","client_secret":"sec","refresh_token":"rt","quota_project_id":"qp-1"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	var mode string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("method = %s, want GET", r.Method)
		}
		if r.URL.Path != "/v1/projects/proj-1/locations/global/collections/default_collection/engines/app-1" {
			t.Errorf("path = %s", r.URL.Path)
		}
		if got := r.Header.Get("X-Goog-User-Project"); got != "qp-1" {
			t.Errorf("X-Goog-User-Project = %q, want qp-1", got)
		}
		w.Header().Set("Content-Type", "application/json")
		switch mode {
		case "empty":
			_, _ = w.Write([]byte(`{"name":"projects/1/locations/global/collections/default_collection/engines/app-1"}`))
		case "disable-only":
			_, _ = w.Write([]byte(`{
				"modelConfigs": {
					"gemini-2.0-flash": "MODEL_DISABLED"
				}
			}`))
		case "forbidden":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"code":403,"status":"PERMISSION_DENIED","message":"denied"}}`))
		default:
			_, _ = w.Write([]byte(`{
				"modelConfigs": {
					"gemini-4-neon": "MODEL_ENABLED",
					"gemini-2.5-pro": "MODEL_DISABLED",
					"claude-opus-5-5": "MODEL_ENABLED",
					"gemini-4-hydrogen": "MODEL_ENABLED"
				}
			}`))
		}
	}))
	defer srv.Close()

	ep := &GeminiEnterpriseEndpoint{
		Project:         "proj-1",
		Location:        "global",
		Engine:          "app-1",
		CredentialsFile: credPath,
		BaseURL:         srv.URL,
	}

	got, err := DiscoverGeminiEnterpriseModels(context.Background(), ep)
	if err != nil {
		t.Fatalf("DiscoverGeminiEnterpriseModels: %v", err)
	}
	wantIDs := []string{"default", "gemini-2.5-flash", "claude-opus-5-5", "gemini-4-hydrogen", "gemini-4-neon"}
	if len(got) != len(wantIDs) {
		t.Fatalf("got %+v, want %v", got, wantIDs)
	}
	for i, w := range wantIDs {
		if got[i].ID != w {
			t.Fatalf("got[%d].ID = %q, want %q", i, got[i].ID, w)
		}
	}
	if got[2].ContextLimit != 1_000_000 {
		t.Fatalf("claude-opus-5-5 ContextLimit = %d, want 1000000", got[2].ContextLimit)
	}

	mode = "disable-only"
	disableOnly, err := DiscoverGeminiEnterpriseModels(context.Background(), ep)
	if err != nil {
		t.Fatalf("DiscoverGeminiEnterpriseModels disable-only modelConfigs: %v", err)
	}
	wantDisableOnly := []string{"default", "gemini-2.5-pro", "gemini-2.5-flash"}
	if len(disableOnly) != len(wantDisableOnly) {
		t.Fatalf("disable-only got %+v, want %v", disableOnly, wantDisableOnly)
	}
	for i, w := range wantDisableOnly {
		if disableOnly[i].ID != w {
			t.Fatalf("disable-only[%d].ID = %q, want %q", i, disableOnly[i].ID, w)
		}
	}
	for _, m := range disableOnly {
		if m.ID == "gemini-2.0-flash" {
			t.Fatalf("disable-only unexpectedly included disabled model %q", m.ID)
		}
	}

	mode = "empty"
	fallback, err := DiscoverGeminiEnterpriseModels(context.Background(), ep)
	if err != nil {
		t.Fatalf("DiscoverGeminiEnterpriseModels empty modelConfigs: %v", err)
	}
	if len(fallback) != 3 || fallback[0].ID != "default" {
		t.Fatalf("empty modelConfigs fallback = %+v", fallback)
	}

	mode = "forbidden"
	if _, err := DiscoverGeminiEnterpriseModels(context.Background(), ep); err == nil {
		t.Fatal("expected HTTP 403 error to be surfaced")
	}
}

func TestDecodeEnterpriseToolCallPayloadEscapeRepair(t *testing.T) {
	t.Parallel()

	t.Run("repairs shell dollar and single-quote escapes in run_shell_command", func(t *testing.T) {
		t.Parallel()
		raw := `{"name":"run_shell_command","arguments":{"command":"python3 - <<'EOF'\nprint(f\"price: \${val:.6f} it\'s ok\")\nEOF"}}`
		var filter enterpriseToolStreamFilter
		safe, stopped := filter.push(openSagittariusToolCallTag + raw + closeSagittariusToolCallTag)
		trailing, calls, hallucinated, toolErr := filter.finish()
		if stopped || hallucinated || toolErr != nil {
			t.Fatalf("unexpected stop/hallucination/err: stopped=%v hallucinated=%v err=%v", stopped, hallucinated, toolErr)
		}
		if safe != "" || trailing != "" {
			t.Fatalf("unexpected leaked text: safe=%q trailing=%q", safe, trailing)
		}
		if len(calls) != 1 || calls[0].Name != "run_shell_command" {
			t.Fatalf("calls = %+v, want 1 run_shell_command", calls)
		}
		cmd, _ := calls[0].Args["command"].(string)
		if !strings.Contains(cmd, `\${val:.6f}`) || !strings.Contains(cmd, `it\'s ok`) {
			t.Fatalf("command = %q, want repaired escapes preserved", cmd)
		}
	})

	t.Run("repairs regex escapes, incomplete unicode escape, and raw newlines while keeping valid \\uXXXX", func(t *testing.T) {
		t.Parallel()
		raw := "{\"name\":\"grep_search\",\"arguments\":{\"pattern\":\"\\d+\\s+\\u0041\",\"path\":\"C:\\users\\app\nnext\"}}"
		name, args, ok := decodeEnterpriseToolCallPayload(raw)
		if !ok || name != "grep_search" {
			t.Fatalf("decode = (%q, %+v, %v), want grep_search", name, args, ok)
		}
		if got := args["pattern"]; got != `\d+\s+A` {
			t.Fatalf("pattern = %q, want %q", got, `\d+\s+A`)
		}
		if got := args["path"]; got != "C:\\users\\app\nnext" {
			t.Fatalf("path = %q, want %q", got, "C:\\users\\app\nnext")
		}
	})

	t.Run("genuinely malformed JSON still fails closed", func(t *testing.T) {
		t.Parallel()
		if _, _, ok := decodeEnterpriseToolCallPayload(`{"name":"run_shell_command","arguments":{not valid json}`); ok {
			t.Fatal("expected malformed JSON to fail")
		}
	})
}

func TestGeminiEnterpriseGroundingCitationsAndContextFiles(t *testing.T) {
	t.Parallel()

	var (
		mu             sync.Mutex
		engineProbes   int
		uploadPaths    []string
		uploadRequests []addContextFileRequest
		assistPaths    []string
		assistRequests []streamAssistRequest
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/engines/corp-app"):
			engineProbes++
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"name":"projects/987654321098/locations/global/collections/default_collection/engines/corp-app"}`))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, ":addContextFile"):
			uploadPaths = append(uploadPaths, r.URL.Path)
			var upReq addContextFileRequest
			if err := json.NewDecoder(r.Body).Decode(&upReq); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			uploadRequests = append(uploadRequests, upReq)
			w.Header().Set("Content-Type", "application/json")
			fileID := fmt.Sprintf("file-%d", len(uploadRequests))
			_, _ = fmt.Fprintf(w,
				`{"session":"projects/987654321098/locations/global/collections/default_collection/engines/corp-app/sessions/sess-upload","fileId":%q,"byteCount":"12"}`,
				fileID,
			)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, ":streamAssist"):
			assistPaths = append(assistPaths, r.URL.Path)
			var req streamAssistRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			assistRequests = append(assistRequests, req)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[{
				"sessionInfo":{"session":"projects/987654321098/locations/global/collections/default_collection/engines/corp-app/sessions/sess-upload"},
				"answer":{
					"state":"SUCCEEDED",
					"replies":[{
						"groundedContent":{
							"content":{"text":"Grounded answer."},
							"textGroundingMetadata":{
								"references":[
									{"documentMetadata":{"title":"Cloud Docs","uri":"https://cloud.google.com/docs"}},
									{"documentMetadata":{"title":"Duplicate Link","uri":"https://cloud.google.com/docs"}},
									{"documentMetadata":{"title":"Unsafe","uri":"javascript:alert(1)"}},
									{"documentMetadata":{"title":"Internal Handbook"}}
								]
							}
						}
					}]
				}
			}]`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	dataStores, err := ParseEnterpriseDataStores("drive-ds, projects/111222333444/locations/global/collections/default_collection/dataStores/explicit-ds")
	if err != nil {
		t.Fatalf("ParseEnterpriseDataStores: %v", err)
	}

	gen, err := NewGeminiEnterpriseGenerator(context.Background(), GeminiEnterpriseConfig{
		Connection: GeminiEnterpriseConnection{
			Project:    "corp-proj",
			Location:   "global",
			Collection: "default_collection",
			Engine:     "corp-app",
			Assistant:  "default_assistant",
			BaseURL:    srv.URL,
		},
		HTTPClient:   srv.Client(),
		Model:        "gemini-2.5-pro",
		WebGrounding: true,
		DataStores:   dataStores,
	})
	if err != nil {
		t.Fatalf("NewGeminiEnterpriseGenerator: %v", err)
	}

	// Turn 1: attach a PNG + PDF; verify :addContextFile uses "-" then reuses returned session,
	// and :streamAssist includes toolsSpec (webGroundingSpec + vertexAiSearchSpec with resolved project number) and fileIds.
	ch, err := gen.GenerateContentStream(context.Background(), &GenerateRequest{
		Messages: []Message{{
			Role: RoleUser,
			Parts: []Part{
				{Text: "Inspect these attachments"},
				{InlineData: &InlineData{MIMEType: "image/png", Data: []byte{0x89, 'P', 'N', 'G'}}},
				{InlineData: &InlineData{MIMEType: "application/pdf", Data: []byte("%PDF-1.7")}},
			},
		}},
	})
	if err != nil {
		t.Fatalf("GenerateContentStream(turn 1): %v", err)
	}
	var text strings.Builder
	for sr := range ch {
		if sr.Error != nil {
			t.Fatalf("stream error: %v", sr.Error)
		}
		text.WriteString(sr.TextDelta)
	}

	gotText := text.String()
	if !strings.Contains(gotText, "Grounded answer.") ||
		!strings.Contains(gotText, "**Sources:**") ||
		!strings.Contains(gotText, "- [Cloud Docs](https://cloud.google.com/docs)") ||
		!strings.Contains(gotText, "- Internal Handbook") ||
		strings.Contains(gotText, "javascript:") ||
		strings.Contains(gotText, "Duplicate Link") {
		t.Fatalf("unexpected grounded output:\n%s", gotText)
	}

	mu.Lock()
	defer mu.Unlock()
	if engineProbes != 1 {
		t.Fatalf("engineProbes = %d, want 1", engineProbes)
	}
	if len(uploadPaths) != 2 {
		t.Fatalf("uploadPaths = %v, want 2 uploads", uploadPaths)
	}
	if !strings.HasPrefix(uploadPaths[0], "/v1alpha/") || !strings.HasSuffix(uploadPaths[0], "/sessions/-:addContextFile") {
		t.Fatalf("uploadPaths[0] = %q, want /v1alpha/.../sessions/-:addContextFile", uploadPaths[0])
	}
	if !strings.HasPrefix(uploadPaths[1], "/v1alpha/") || !strings.HasSuffix(uploadPaths[1], "/sessions/sess-upload:addContextFile") {
		t.Fatalf("uploadPaths[1] = %q, want /v1alpha/.../sessions/sess-upload:addContextFile", uploadPaths[1])
	}
	if len(assistPaths) != 1 || !strings.HasPrefix(assistPaths[0], "/v1alpha/") {
		t.Fatalf("assistPaths = %v, want 1 /v1alpha/ :streamAssist call when fileIds present", assistPaths)
	}
	if uploadRequests[0].MimeType != "image/png" || uploadRequests[1].MimeType != "application/pdf" {
		t.Fatalf("uploadRequests = %+v", uploadRequests)
	}
	if len(assistRequests) != 1 {
		t.Fatalf("assistRequests = %d, want 1", len(assistRequests))
	}
	req := assistRequests[0]
	if req.Session != "projects/987654321098/locations/global/collections/default_collection/engines/corp-app/sessions/sess-upload" {
		t.Fatalf("Session = %q", req.Session)
	}
	if !slices.Equal(req.FileIDs, []string{"file-1", "file-2"}) {
		t.Fatalf("FileIDs = %v, want [file-1 file-2]", req.FileIDs)
	}
	if req.ToolsSpec == nil || req.ToolsSpec.WebGroundingSpec == nil || req.ToolsSpec.VertexAISearchSpec == nil {
		t.Fatalf("ToolsSpec = %+v, want both webGroundingSpec and vertexAiSearchSpec", req.ToolsSpec)
	}
	gotDS := req.ToolsSpec.VertexAISearchSpec.DataStoreSpecs
	if len(gotDS) != 2 ||
		gotDS[0].DataStore != "projects/987654321098/locations/global/collections/default_collection/dataStores/drive-ds" ||
		gotDS[1].DataStore != "projects/111222333444/locations/global/collections/default_collection/dataStores/explicit-ds" {
		t.Fatalf("DataStoreSpecs = %+v", gotDS)
	}
}

func TestExplainEnterpriseHTTPErrorMethodNotFound(t *testing.T) {
	t.Parallel()
	conn := GeminiEnterpriseConnection{
		Project:   "team-gemini-enterprise",
		Location:  "global",
		Engine:    "rob-harness-app",
		Assistant: "default_assistant",
	}

	methodErr := explainEnterpriseHTTPError(
		http.StatusNotFound,
		[]byte(`{"error":{"code":404,"message":"Method not found.","status":"NOT_FOUND"}}`),
		conn,
	)
	if errors.Is(methodErr, ErrModelNotFound) {
		t.Fatalf("Method not found error should not wrap ErrModelNotFound: %v", methodErr)
	}
	if strings.Contains(methodErr.Error(), "was not found in project") {
		t.Fatalf("Method not found error should not blame Engine ID: %v", methodErr)
	}
	if !strings.Contains(methodErr.Error(), "API method not found") {
		t.Fatalf("unexpected error text: %v", methodErr)
	}

	engineErr := explainEnterpriseHTTPError(
		http.StatusNotFound,
		[]byte(`{"error":{"code":404,"message":"Engine not found","status":"NOT_FOUND"}}`),
		conn,
	)
	if !errors.Is(engineErr, ErrModelNotFound) {
		t.Fatalf("missing engine 404 should wrap ErrModelNotFound: %v", engineErr)
	}
}

func TestEnterpriseWebUtilityClientSearchAndSummarize(t *testing.T) {
	t.Parallel()

	var sawWebGrounding bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req streamAssistRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if req.ToolsSpec != nil && req.ToolsSpec.WebGroundingSpec != nil {
			sawWebGrounding = true
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{
			"answer":{
				"state":"SUCCEEDED",
				"replies":[{
					"groundedContent":{
						"content":{"text":"Latest release is v1.27."},
						"textGroundingMetadata":{
							"references":[{"documentMetadata":{"title":"Go Releases","uri":"https://go.dev/doc/devel/release"}}]
						}
					}
				}]
			}
		}]`))
	}))
	t.Cleanup(srv.Close)

	gen, err := NewGeminiEnterpriseGenerator(context.Background(), GeminiEnterpriseConfig{
		Connection: GeminiEnterpriseConnection{
			Project:    "corp-proj",
			Location:   "global",
			Collection: "default_collection",
			Engine:     "corp-app",
			Assistant:  "default_assistant",
			BaseURL:    srv.URL,
		},
		HTTPClient:   srv.Client(),
		WebGrounding: true,
	})
	if err != nil {
		t.Fatalf("NewGeminiEnterpriseGenerator: %v", err)
	}

	util := &GeminiUtilityClient{enterprise: gen}
	text, meta, err := util.Search(context.Background(), "latest Go release")
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if !sawWebGrounding {
		t.Fatal("expected Search to send toolsSpec.webGroundingSpec")
	}
	if meta != nil {
		t.Fatalf("meta = %+v, want nil for enterprise grounding", meta)
	}
	if !strings.Contains(text, "Latest release is v1.27.") || !strings.Contains(text, "https://go.dev/doc/devel/release") {
		t.Fatalf("Search text = %q", text)
	}
	if _, _, fetchErr := util.FetchURLContext(context.Background(), "https://go.dev"); !errors.Is(fetchErr, ErrGeminiRequired) {
		t.Fatalf("FetchURLContext err = %v, want ErrGeminiRequired", fetchErr)
	}
	summary, err := util.Summarize(context.Background(), "summarize this")
	if err != nil || !strings.Contains(summary, "Latest release is v1.27.") {
		t.Fatalf("Summarize = (%q, %v)", summary, err)
	}
}

func TestGeminiEnterpriseToolStreamFilterHallucinationTruncation(t *testing.T) {
	t.Parallel()

	call := func(cmd string) string {
		return openSagittariusToolCallTag +
			fmt.Sprintf(`{"name":"run_shell_command","arguments":{"command":%q}}`, cmd) +
			closeSagittariusToolCallTag
	}

	r41Full := call("bq query 1") + "\n" +
		call("bq query 2") + "\n" +
		call("bq query 3") + "\n" +
		call("bq query 4") + "\n\n" +
		"[User]\n" +
		`<sagittarius_tool_result id="call_run_shell_command_912679e8_153" name="run_shell_command">{"output":"fake1"}</sagittarius_tool_result>` + "\n\n" +
		"[Assistant]\nWhoa, crystal clear!\n" +
		call("bq hallucinated 5") + "\n\n" +
		"[User]\n" +
		`<sagittarius_tool_result id="call_run_shell_command_ef279a50_157" name="run_shell_command">{"output":"148 vs 139"}</sagittarius_tool_result>` + "\n\n" +
		"[Assistant]\nWe have 100% query-verified answers."

	tests := []struct {
		name             string
		chunks           []string
		wantProse        string
		wantCalls        []string // expected command args
		wantStopped      bool
		wantHallucinated bool
	}{
		{
			name:             "record 41 multi-turn hallucination in single chunk rescues only first 4 calls",
			chunks:           []string{r41Full},
			wantProse:        "",
			wantCalls:        []string{"bq query 1", "bq query 2", "bq query 3", "bq query 4"},
			wantStopped:      true,
			wantHallucinated: true,
		},
		{
			name: "record 41 multi-turn hallucination split across chunks stops at [User]",
			chunks: []string{
				call("bq query 1") + "\n" + call("bq query 2") + "\n",
				call("bq query 3") + "\n" + call("bq query 4") + "\n\n[User",
				"]\n<sagittarius_tool_result id=\"call_run_shell_command_912679e8_153\" name=\"run_shell_command\">{\"output\":\"fake\"}</sagittarius_tool_result>\n\n[Assistant]\n" + call("bq hallucinated 5"),
			},
			wantProse:        "",
			wantCalls:        []string{"bq query 1", "bq query 2", "bq query 3", "bq query 4"},
			wantStopped:      true,
			wantHallucinated: true,
		},
		{
			name: "multi-call turn suppresses inter-call newlines without marking hallucinated",
			chunks: []string{
				call("cmd1") + "\n",
				call("cmd2") + "\n\n",
				call("cmd3") + "\n",
			},
			wantProse:        "",
			wantCalls:        []string{"cmd1", "cmd2", "cmd3"},
			wantStopped:      false,
			wantHallucinated: false,
		},
		{
			name: "short trailing prose after tool call is dropped and marks hallucinated",
			chunks: []string{
				"Checking BigQuery.\n" + call("bq check") + "\nBased on the output, the answer is 42.",
			},
			wantProse:        "Checking BigQuery.\n",
			wantCalls:        []string{"bq check"},
			wantStopped:      false,
			wantHallucinated: true,
		},
		{
			name: "runaway post-call prose without [User] triggers early stop",
			chunks: []string{
				call("bq check") + "\n" + strings.Repeat("Fabricated report sentence. ", 30),
			},
			wantProse:        "",
			wantCalls:        []string{"bq check"},
			wantStopped:      true,
			wantHallucinated: true,
		},
		{
			name: "pre-call hallucinated [User] tool_result with zero tool calls stops cleanly",
			chunks: []string{
				"[User]\n<sagittarius_tool",
				"_result id=\"call_run_shell_command_912679e8_153\" name=\"run_shell_command\">{\"output\":\"fake\"}</sagittarius_tool_result>\n[Assistant]\n" + call("never run"),
			},
			wantProse:        "",
			wantCalls:        nil,
			wantStopped:      true,
			wantHallucinated: true,
		},
		{
			name: "pre-call hallucinated tool_result after real prose preserves clean prose only",
			chunks: []string{
				"Here is what I found.\n\n[User]\n",
				`<sagittarius_tool_result id="call_read_file_12345678_1" name="read_file">{"content":"fake"}</sagittarius_tool_result>`,
			},
			wantProse:        "Here is what I found.\n\n",
			wantCalls:        nil,
			wantStopped:      true,
			wantHallucinated: true,
		},
		{
			name: "fenced code block quoting [User] and sagittarius_tool_result passes through untouched",
			chunks: []string{
				"Format example:\n``",
				"`xml\n[User]\n<sagittarius_tool_result id=\"call_read_file_12345678_1\" name=\"read_file\">{}</sagittarius_tool_result>\n```\nDone.",
			},
			wantProse:        "Format example:\n```xml\n[User]\n<sagittarius_tool_result id=\"call_read_file_12345678_1\" name=\"read_file\">{}</sagittarius_tool_result>\n```\nDone.",
			wantCalls:        nil,
			wantStopped:      false,
			wantHallucinated: false,
		},
		{
			name: "inline backtick quoting sagittarius_tool_result id= passes through untouched",
			chunks: []string{
				"The host formats results as `<sagittarius_tool_result id=\"...\">`.",
			},
			wantProse:        "The host formats results as `<sagittarius_tool_result id=\"...\">`.",
			wantCalls:        nil,
			wantStopped:      false,
			wantHallucinated: false,
		},
		{
			name: "invalid JSON inside sagittarius_tool_call in prose does not trigger post-call buffering",
			chunks: []string{
				"Example: <sagittarius_tool_call>not-json</sagittarius_tool_call> followed by normal prose.",
			},
			wantProse:        "Example: <sagittarius_tool_call>not-json</sagittarius_tool_call> followed by normal prose.",
			wantCalls:        nil,
			wantStopped:      false,
			wantHallucinated: false,
		},
		{
			name: "unclosed sagittarius_tool_call followed by hallucinated [User] tool_result recovers valid call",
			chunks: []string{
				openSagittariusToolCallTag + `{"name":"run_shell_command","arguments":{"command":"ls -la"}}` +
					"\n[User]\n<sagittarius_tool_result id=\"call_run_shell_command_abcd1234_1\" name=\"run_shell_command\">{\"output\":\"fake\"}</sagittarius_tool_result>",
			},
			wantProse:        "",
			wantCalls:        []string{"ls -la"},
			wantStopped:      true,
			wantHallucinated: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var (
				filter  enterpriseToolStreamFilter
				prose   strings.Builder
				stopped bool
			)
			for _, ch := range tc.chunks {
				safe, s := filter.push(ch)
				prose.WriteString(safe)
				if s {
					stopped = true
					break
				}
			}
			trailing, calls, hallucinated, toolErr := filter.finish()
			if toolErr != nil {
				t.Fatalf("unexpected toolCallErr: %v", toolErr)
			}
			prose.WriteString(trailing)

			if prose.String() != tc.wantProse {
				t.Fatalf("prose = %q, want %q", prose.String(), tc.wantProse)
			}
			if stopped != tc.wantStopped {
				t.Fatalf("stopped = %v, want %v", stopped, tc.wantStopped)
			}
			if hallucinated != tc.wantHallucinated {
				t.Fatalf("hallucinated = %v, want %v", hallucinated, tc.wantHallucinated)
			}
			if len(calls) != len(tc.wantCalls) {
				t.Fatalf("len(calls) = %d (%+v), want %d (%v)", len(calls), calls, len(tc.wantCalls), tc.wantCalls)
			}
			for i, wantCmd := range tc.wantCalls {
				if gotCmd, _ := calls[i].Args["command"].(string); gotCmd != wantCmd {
					t.Fatalf("calls[%d].command = %q, want %q", i, gotCmd, wantCmd)
				}
			}
		})
	}
}

func TestGeminiEnterpriseHallucinationAbortsStreamAndResetsSession(t *testing.T) {
	t.Parallel()

	var (
		mu             sync.Mutex
		requests       []streamAssistRequest
		turn           int
		abortedEarlyCh = make(chan bool, 1)
	)

	callJSON := func(cmd string) string {
		return openSagittariusToolCallTag +
			fmt.Sprintf(`{"name":"run_shell_command","arguments":{"command":%q}}`, cmd) +
			closeSagittariusToolCallTag
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req streamAssistRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		turn++
		cur := turn
		requests = append(requests, req)
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		flusher, _ := w.(http.Flusher)

		switch cur {
		case 1:
			// Normal multi-call turn with newlines between calls: should keep session chain alive.
			payload := callJSON("cmd-a") + "\n" + callJSON("cmd-b") + "\n"
			chunk, _ := json.Marshal(streamAssistResponse{
				Answer: &streamAssistAnswer{
					State: "SUCCEEDED",
					Replies: []streamAssistReply{{
						GroundedContent: &streamAssistGroundedContent{
							Content: &streamAssistContent{Text: payload},
						},
					}},
				},
				SessionInfo: &streamAssistSessionInfo{Session: "sess-chain-1"},
			})
			_, _ = w.Write([]byte("[" + string(chunk) + "]"))
			return

		case 2:
			// Record 41 reproduction: 4 real tool calls, then hallucinated [User]\n<sagittarius_tool_result>,
			// then server stalls waiting to send a 5th hallucinated tool call. Client must cancel early.
			firstText := callJSON("q1") + "\n" + callJSON("q2") + "\n" + callJSON("q3") + "\n" + callJSON("q4") + "\n"
			secondText := "\n[User]\n<sagittarius_tool_result id=\"call_run_shell_command_912679e8_153\" name=\"run_shell_command\">{\"output\":\"fake\"}</sagittarius_tool_result>\n\n[Assistant]\n" + callJSON("hallucinated-q5")
			c1, _ := json.Marshal(streamAssistResponse{
				Answer: &streamAssistAnswer{
					State: "IN_PROGRESS",
					Replies: []streamAssistReply{{
						GroundedContent: &streamAssistGroundedContent{
							Content: &streamAssistContent{Text: firstText},
						},
					}},
				},
				SessionInfo: &streamAssistSessionInfo{Session: "sess-chain-1"},
			})
			c2, _ := json.Marshal(streamAssistResponse{
				Answer: &streamAssistAnswer{
					State: "IN_PROGRESS",
					Replies: []streamAssistReply{{
						GroundedContent: &streamAssistGroundedContent{
							Content: &streamAssistContent{Text: secondText},
						},
					}},
				},
				SessionInfo: &streamAssistSessionInfo{Session: "sess-chain-1"},
			})
			_, _ = w.Write([]byte("[\n" + string(c1) + ",\n" + string(c2)))
			if flusher != nil {
				flusher.Flush()
			}
			select {
			case <-r.Context().Done():
				abortedEarlyCh <- true
			case <-time.After(5 * time.Second):
				abortedEarlyCh <- false
			}
			return

		case 3:
			// Turn after poisoned session must arrive with Session == "" (fresh bootstrap).
			// Return a pre-call hallucination with 0 tool calls to verify malformed_response finish reason.
			hallucOnly := "[User]\n<sagittarius_tool_result id=\"call_run_shell_command_deadbeef_1\" name=\"run_shell_command\">{\"output\":\"fake\"}</sagittarius_tool_result>"
			c, _ := json.Marshal(streamAssistResponse{
				Answer: &streamAssistAnswer{
					State: "SUCCEEDED",
					Replies: []streamAssistReply{{
						GroundedContent: &streamAssistGroundedContent{
							Content: &streamAssistContent{Text: hallucOnly},
						},
					}},
				},
				SessionInfo: &streamAssistSessionInfo{Session: "sess-chain-2"},
			})
			_, _ = w.Write([]byte("[" + string(c) + "]"))
			return

		default:
			_, _ = w.Write([]byte(`[{"answer":{"state":"SUCCEEDED","replies":[{"groundedContent":{"content":{"text":"Verified answer."}}}]},"sessionInfo":{"session":"sess-chain-3"}}]`))
		}
	}))
	t.Cleanup(srv.Close)

	gen, err := NewGeminiEnterpriseGenerator(context.Background(), GeminiEnterpriseConfig{
		Connection: GeminiEnterpriseConnection{
			Project:    "p",
			Location:   "global",
			Collection: "default_collection",
			Engine:     "e",
			Assistant:  "default_assistant",
			BaseURL:    srv.URL,
		},
		HTTPClient:   srv.Client(),
		ToolsEnabled: true,
	})
	if err != nil {
		t.Fatalf("NewGeminiEnterpriseGenerator: %v", err)
	}

	tools := []ToolDeclaration{{
		Name:        "run_shell_command",
		Description: "Run shell command",
		Parameters: map[string]any{
			"type":       "object",
			"properties": map[string]any{"command": map[string]any{"type": "string"}},
		},
	}}

	// Turn 1: clean multi-call turn with inter-call newlines.
	u1 := Message{Role: RoleUser, Parts: []Part{{Text: "run checks"}}}
	ch1, err := gen.GenerateContentStream(context.Background(), &GenerateRequest{
		SystemInstruction: "Be accurate.",
		Tools:             tools,
		Messages:          []Message{u1},
	})
	if err != nil {
		t.Fatalf("Turn 1: %v", err)
	}
	var text1 strings.Builder
	var calls1 []ToolCall
	for sr := range ch1 {
		if sr.Error != nil {
			t.Fatalf("Turn 1 error: %v", sr.Error)
		}
		text1.WriteString(sr.TextDelta)
		calls1 = append(calls1, sr.ToolCalls...)
	}
	if text1.String() != "" {
		t.Fatalf("Turn 1 leaked inter-call whitespace: %q", text1.String())
	}
	if len(calls1) != 2 {
		t.Fatalf("Turn 1 calls = %d, want 2", len(calls1))
	}

	// Turn 2: chained session continues cleanly, then model hallucinates Record 41 pattern.
	m1 := Message{
		Role:     RoleModel,
		Provider: string(config.BuiltInGeminiEnterprise),
		Parts:    []Part{{FunctionCall: &calls1[0]}, {FunctionCall: &calls1[1]}},
	}
	u2 := Message{
		Role: RoleUser,
		Parts: []Part{
			{FunctionResponse: &FunctionResponse{CallID: calls1[0].ID, Name: "run_shell_command", Response: map[string]any{"output": "ok-a"}}},
			{FunctionResponse: &FunctionResponse{CallID: calls1[1].ID, Name: "run_shell_command", Response: map[string]any{"output": "ok-b"}}},
		},
	}
	ch2, err := gen.GenerateContentStream(context.Background(), &GenerateRequest{
		SystemInstruction: "Be accurate.",
		Tools:             tools,
		Messages:          []Message{u1, m1, u2},
	})
	if err != nil {
		t.Fatalf("Turn 2: %v", err)
	}
	var text2 strings.Builder
	var calls2 []ToolCall
	for sr := range ch2 {
		if sr.Error != nil {
			t.Fatalf("Turn 2 error: %v", sr.Error)
		}
		text2.WriteString(sr.TextDelta)
		calls2 = append(calls2, sr.ToolCalls...)
	}
	if text2.String() != "" {
		t.Fatalf("Turn 2 leaked hallucinated text into TextDelta: %q", text2.String())
	}
	if len(calls2) != 4 {
		t.Fatalf("Turn 2 calls = %d (%+v), want 4 (5th hallucinated call must be dropped)", len(calls2), calls2)
	}
	if aborted := <-abortedEarlyCh; !aborted {
		t.Fatal("expected Turn 2 HTTP stream to be cancelled early on hallucination boundary")
	}
	mu.Lock()
	if requests[1].Session != "sess-chain-1" {
		t.Fatalf("Turn 2 session = %q, want sess-chain-1", requests[1].Session)
	}
	mu.Unlock()

	// Turn 3: poisoned Turn 2 must have cleared assistChainState, forcing a fresh bootstrap.
	m2 := Message{
		Role:     RoleModel,
		Provider: string(config.BuiltInGeminiEnterprise),
		Parts: []Part{
			{FunctionCall: &calls2[0]},
			{FunctionCall: &calls2[1]},
			{FunctionCall: &calls2[2]},
			{FunctionCall: &calls2[3]},
		},
	}
	u3 := Message{
		Role: RoleUser,
		Parts: []Part{
			{FunctionResponse: &FunctionResponse{CallID: calls2[0].ID, Name: "run_shell_command", Response: map[string]any{"output": "real-1"}}},
			{FunctionResponse: &FunctionResponse{CallID: calls2[1].ID, Name: "run_shell_command", Response: map[string]any{"output": "real-2"}}},
			{FunctionResponse: &FunctionResponse{CallID: calls2[2].ID, Name: "run_shell_command", Response: map[string]any{"output": "real-3"}}},
			{FunctionResponse: &FunctionResponse{CallID: calls2[3].ID, Name: "run_shell_command", Response: map[string]any{"output": "real-4"}}},
		},
	}
	ch3, err := gen.GenerateContentStream(context.Background(), &GenerateRequest{
		SystemInstruction: "Be accurate.",
		Tools:             tools,
		Messages:          []Message{u1, m1, u2, m2, u3},
	})
	if err != nil {
		t.Fatalf("Turn 3: %v", err)
	}
	var text3 strings.Builder
	var calls3 []ToolCall
	var finish3 string
	for sr := range ch3 {
		if sr.Error != nil {
			t.Fatalf("Turn 3 error: %v", sr.Error)
		}
		text3.WriteString(sr.TextDelta)
		calls3 = append(calls3, sr.ToolCalls...)
		if sr.FinishReason != "" {
			finish3 = sr.FinishReason
		}
	}
	mu.Lock()
	req3 := requests[2]
	mu.Unlock()
	if req3.Session != "" {
		t.Fatalf("Turn 3 reused poisoned session %q, want empty session (fresh bootstrap)", req3.Session)
	}
	if !strings.Contains(req3.Query.Text, "<conversation_history>") {
		t.Fatalf("Turn 3 missing <conversation_history> on clean re-bootstrap: %q", req3.Query.Text)
	}
	if text3.String() != "" || len(calls3) != 0 {
		t.Fatalf("Turn 3 leaked hallucinated output: text=%q calls=%+v", text3.String(), calls3)
	}
	if finish3 != "malformed_response" || !IsTransientFinish(finish3) {
		t.Fatalf("Turn 3 finishReason = %q, want malformed_response (transient retryable)", finish3)
	}

	// Turn 4 (retry of Turn 3): must also bootstrap fresh since Turn 3 was poisoned.
	ch4, err := gen.GenerateContentStream(context.Background(), &GenerateRequest{
		SystemInstruction: "Be accurate.",
		Tools:             tools,
		Messages:          []Message{u1, m1, u2, m2, u3},
	})
	if err != nil {
		t.Fatalf("Turn 4: %v", err)
	}
	var text4 strings.Builder
	for sr := range ch4 {
		if sr.Error != nil {
			t.Fatalf("Turn 4 error: %v", sr.Error)
		}
		text4.WriteString(sr.TextDelta)
	}
	mu.Lock()
	req4 := requests[3]
	mu.Unlock()
	if req4.Session != "" {
		t.Fatalf("Turn 4 reused poisoned session %q, want empty session", req4.Session)
	}
	if text4.String() != "Verified answer." {
		t.Fatalf("Turn 4 text = %q, want Verified answer.", text4.String())
	}
}

func TestGeminiEnterpriseHistorySanitizationAndDebugWireAccuracy(t *testing.T) {
	t.Parallel()

	// 1. History replay sanitization strips legacy hallucinated [User]/<sagittarius_tool_result>
	//    and whitespace-only text alongside FunctionCall parts.
	pollutedHistory := []Message{
		{Role: RoleUser, Parts: []Part{{Text: "check clinics"}}},
		{
			Role:     RoleModel,
			Provider: string(config.BuiltInGeminiEnterprise),
			Parts: []Part{
				{Text: "\n\n\n\n\n[User]\n<sagittarius_tool_result id=\"call_run_shell_command_912679e8_153\" name=\"run_shell_command\">{\"output\":\"fake\"}</sagittarius_tool_result>\n\n[Assistant]\nFake report."},
				{FunctionCall: &ToolCall{ID: "call_1", Name: "run_shell_command", Args: map[string]any{"command": "bq query"}}},
			},
		},
		{
			Role: RoleUser,
			Parts: []Part{{
				FunctionResponse: &FunctionResponse{CallID: "call_1", Name: "run_shell_command", Response: map[string]any{"output": "real"}},
			}},
		},
		{
			Role:     RoleModel,
			Provider: string(config.BuiltInGeminiEnterprise),
			Parts: []Part{
				{Text: "\n\n\n"},
				{FunctionCall: &ToolCall{ID: "call_2", Name: "run_shell_command", Args: map[string]any{"command": "bq query 2"}}},
			},
		},
		{
			Role: RoleUser,
			Parts: []Part{{
				FunctionResponse: &FunctionResponse{CallID: "call_2", Name: "run_shell_command", Response: map[string]any{"output": "real-2"}},
			}},
		},
	}
	formatted := formatEnterpriseHistory(pollutedHistory)
	if strings.Contains(formatted, "912679e8_153") || strings.Contains(formatted, "Fake report.") {
		t.Fatalf("legacy hallucinated model text leaked into formatted history:\n%s", formatted)
	}
	if strings.Contains(formatted, "[Assistant]\n\n\n") {
		t.Fatalf("whitespace-only model text part leaked blank lines into formatted history:\n%s", formatted)
	}
	if !strings.Contains(formatted, `"command":"bq query"`) || !strings.Contains(formatted, `"output":"real"`) {
		t.Fatalf("valid tool call/result missing from formatted history:\n%s", formatted)
	}

	// 2. Prompt hardening + post-turn DebugWireRequest returns exact transmitted wire body.
	sessionSeq := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req streamAssistRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		sess := req.Session
		if sess == "" {
			sessionSeq++
			sess = fmt.Sprintf("projects/p/locations/global/collections/default_collection/engines/e/sessions/s-%d", sessionSeq)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `[{"answer":{"state":"SUCCEEDED","replies":[{"groundedContent":{"content":{"text":"ok"}}}]},"sessionInfo":{"session":%q}}]`, sess)
	}))
	t.Cleanup(srv.Close)

	gen, err := NewGeminiEnterpriseGenerator(context.Background(), GeminiEnterpriseConfig{
		Connection: GeminiEnterpriseConnection{
			Project:    "p",
			Location:   "global",
			Collection: "default_collection",
			Engine:     "e",
			Assistant:  "default_assistant",
			BaseURL:    srv.URL,
		},
		HTTPClient:   srv.Client(),
		ToolsEnabled: true,
	})
	if err != nil {
		t.Fatalf("NewGeminiEnterpriseGenerator: %v", err)
	}

	tools := []ToolDeclaration{{Name: "read_file", Description: "Read file"}}
	drain := func(req *GenerateRequest) {
		t.Helper()
		ch, err := gen.GenerateContentStream(context.Background(), req)
		if err != nil {
			t.Fatalf("GenerateContentStream: %v", err)
		}
		for sr := range ch {
			if sr.Error != nil {
				t.Fatalf("stream error: %v", sr.Error)
			}
		}
	}

	m0 := Message{Role: RoleUser, Parts: []Part{{Text: "first"}}}
	m1 := Message{Role: RoleModel, Provider: string(config.BuiltInGeminiEnterprise), Parts: []Part{{Text: "ok"}}}
	m2 := Message{Role: RoleUser, Parts: []Part{{Text: "second"}}}
	m3 := Message{Role: RoleModel, Provider: string(config.BuiltInGeminiEnterprise), Parts: []Part{{Text: "ok"}}}
	m4 := Message{Role: RoleUser, Parts: []Part{{Text: "third"}}}

	req1 := &GenerateRequest{SystemInstruction: "Sys.", Tools: tools, Messages: []Message{m0}}
	drain(req1)

	raw1, err := gen.DebugWireRequest(req1)
	if err != nil {
		t.Fatalf("DebugWireRequest(req1): %v", err)
	}
	var wire1 streamAssistRequest
	if err := json.Unmarshal(raw1, &wire1); err != nil {
		t.Fatalf("unmarshal DebugWireRequest(req1): %v", err)
	}
	if !strings.Contains(wire1.Query.Text, "NEVER generate <sagittarius_tool_result>") {
		t.Fatalf("system instructions missing Rule 4 negative constraint: %s", wire1.Query.Text)
	}

	req2 := &GenerateRequest{SystemInstruction: "Sys.", Tools: tools, Messages: []Message{m0, m1, m2}}
	drain(req2)

	// Post-turn DebugWireRequest on req2 (what /chat debug does) must return the
	// actual chained session delta that was transmitted, NOT a synthetic bootstrap.
	raw2, err := gen.DebugWireRequest(req2)
	if err != nil {
		t.Fatalf("DebugWireRequest(req2): %v", err)
	}
	var wire2 streamAssistRequest
	if err := json.Unmarshal(raw2, &wire2); err != nil {
		t.Fatalf("unmarshal DebugWireRequest(req2): %v", err)
	}
	if !strings.HasSuffix(wire2.Session, "/s-1") || wire2.Query.Text != "second" {
		t.Fatalf("post-turn DebugWireRequest(req2) = %+v, want chained session /s-1 and delta query 'second'", wire2)
	}

	// Pre-turn DebugWireRequest on req3 still predicts Turn 3's chained delta.
	req3 := &GenerateRequest{SystemInstruction: "Sys.", Tools: tools, Messages: []Message{m0, m1, m2, m3, m4}}
	raw3, err := gen.DebugWireRequest(req3)
	if err != nil {
		t.Fatalf("DebugWireRequest(req3): %v", err)
	}
	var wire3 streamAssistRequest
	if err := json.Unmarshal(raw3, &wire3); err != nil {
		t.Fatalf("unmarshal DebugWireRequest(req3): %v", err)
	}
	if !strings.HasSuffix(wire3.Session, "/s-1") || wire3.Query.Text != "third" {
		t.Fatalf("pre-turn DebugWireRequest(req3) = %+v, want chained session /s-1 and delta query 'third'", wire3)
	}
}

func TestEnterpriseToolRepairPipelineAndAntiTruncation(t *testing.T) {
	t.Parallel()

	writeFileDecl := ToolDeclaration{
		Name: "write_file",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"file_path": map[string]any{"type": "string"},
				"content":   map[string]any{"type": "string"},
			},
			"required": []string{"file_path", "content"},
		},
	}
	shellDecl := ToolDeclaration{
		Name: "run_shell_command",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"command": map[string]any{"type": "string"},
			},
			"required": []string{"command"},
		},
	}
	decls := []ToolDeclaration{writeFileDecl, shellDecl}
	schemas := newEnterpriseToolSchemaIndex(decls)

	t.Run("recovers Record-425 write_file with unescaped shell flag quotes", func(t *testing.T) {
		t.Parallel()
		raw := `{"name":"write_file","arguments":{"content":"# Phase 4 Implementation Plan\n- Creates Cloud Scheduler job (` +
			"`--location=us-central1 --schedule=\"0 8 * * 5\" --time-zone=\"America/New_York\"`" +
			`)\n- Runs ` + "`--args=\"--config,config/test.yaml,--inject-forced-test-rows\"`" + `.\n","file_path":"docs/plans/phase-4-cloud-deployment-and-uat.md"}}`

		filter := newEnterpriseToolStreamFilter(decls)
		safe, stopped := filter.push(openSagittariusToolCallTag + raw + closeSagittariusToolCallTag)
		trailing, calls, hallucinated, toolErr := filter.finish()
		if stopped || hallucinated || toolErr != nil {
			t.Fatalf("stopped=%v hallucinated=%v err=%v", stopped, hallucinated, toolErr)
		}
		if safe != "" || trailing != "" {
			t.Fatalf("unexpected leaked text: safe=%q trailing=%q", safe, trailing)
		}
		if len(calls) != 1 || calls[0].Name != "write_file" {
			t.Fatalf("calls = %+v, want 1 write_file", calls)
		}
		if got := calls[0].Args["file_path"]; got != "docs/plans/phase-4-cloud-deployment-and-uat.md" {
			t.Fatalf("file_path = %q", got)
		}
		content, _ := calls[0].Args["content"].(string)
		if !strings.Contains(content, `--schedule="0 8 * * 5" --time-zone="America/New_York"`) ||
			!strings.Contains(content, `--args="--config,config/test.yaml,--inject-forced-test-rows"`) {
			t.Fatalf("repaired content missing quoted shell flags: %q", content)
		}
	})

	t.Run("recovers odd number of unescaped quotes across closing tag at EOF", func(t *testing.T) {
		t.Parallel()
		// 1 unescaped '"' inside content leaves findClosingToolTagOutsideStrings
		// inString=true past </sagittarius_tool_call>; finish() must split & repair.
		raw := `{"name":"write_file","arguments":{"content":"Use flag --note="hello without closing quote\n","file_path":"docs/plans/odd.md"}}`

		filter := newEnterpriseToolStreamFilter(decls)
		safe, stopped := filter.push(openSagittariusToolCallTag + raw + closeSagittariusToolCallTag)
		trailing, calls, hallucinated, toolErr := filter.finish()
		if stopped || hallucinated || toolErr != nil {
			t.Fatalf("stopped=%v hallucinated=%v err=%v", stopped, hallucinated, toolErr)
		}
		if safe != "" || trailing != "" {
			t.Fatalf("unexpected leaked text: safe=%q trailing=%q", safe, trailing)
		}
		if len(calls) != 1 || calls[0].Name != "write_file" {
			t.Fatalf("calls = %+v, want 1 write_file", calls)
		}
		if got := calls[0].Args["file_path"]; got != "docs/plans/odd.md" {
			t.Fatalf("file_path = %q", got)
		}
		content, _ := calls[0].Args["content"].(string)
		if !strings.Contains(content, `--note="hello without closing quote`) {
			t.Fatalf("content = %q", content)
		}
	})

	t.Run("odd unescaped quote with embedded literal closing tag still finds outer closer", func(t *testing.T) {
		t.Parallel()
		raw := `{"name":"write_file","arguments":{"content":"Odd quote " and literal \"</sagittarius_tool_call>\" in docs","file_path":"docs/plans/tag.md"}}`
		filter := newEnterpriseToolStreamFilter(decls)
		safe, stopped := filter.push(openSagittariusToolCallTag + raw + closeSagittariusToolCallTag)
		trailing, calls, hallucinated, toolErr := filter.finish()
		if stopped || hallucinated || toolErr != nil {
			t.Fatalf("stopped=%v hallucinated=%v err=%v", stopped, hallucinated, toolErr)
		}
		if safe != "" || trailing != "" {
			t.Fatalf("unexpected leaked text: safe=%q trailing=%q", safe, trailing)
		}
		if len(calls) != 1 || calls[0].Args["file_path"] != "docs/plans/tag.md" {
			t.Fatalf("calls = %+v, want write_file for docs/plans/tag.md", calls)
		}
		content, _ := calls[0].Args["content"].(string)
		if !strings.Contains(content, "</sagittarius_tool_call>") {
			t.Fatalf("content lost embedded closing tag: %q", content)
		}
	})

	t.Run("recovers embedded JSON/YAML quotes inside write_file content via schema-aware fallback", func(t *testing.T) {
		t.Parallel()
		raw := `{"name":"write_file","arguments":{"content":"# Config\nExample JSON: {"host": "prod", "port": "443"}, done.\n","file_path":"docs/plans/cfg.md"}}`
		name, args, repaired, err := decodeEnterpriseToolCallPayloadWithSchema(raw, true, schemas)
		if err != nil || !repaired || name != "write_file" {
			t.Fatalf("decode = (%q, %+v, repaired=%v, err=%v)", name, args, repaired, err)
		}
		if args["file_path"] != "docs/plans/cfg.md" {
			t.Fatalf("file_path = %v", args["file_path"])
		}
		content, _ := args["content"].(string)
		if !strings.Contains(content, `{"host": "prod", "port": "443"}`) {
			t.Fatalf("content = %q", content)
		}
	})

	t.Run("repairs trailing commas, Python literals, and combined shell escapes plus quotes", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name     string
			raw      string
			wantTool string
			check    func(t *testing.T, args map[string]any)
		}{
			{
				name:     "trailing comma",
				raw:      `{"name":"run_shell_command","arguments":{"command":"git status",},}`,
				wantTool: "run_shell_command",
				check: func(t *testing.T, args map[string]any) {
					if args["command"] != "git status" {
						t.Fatalf("command = %v", args["command"])
					}
				},
			},
			{
				name:     "combined shell dollar escape and unescaped quotes",
				raw:      `{"name":"run_shell_command","arguments":{"command":"echo \${HOME} --flag="ok""}}`,
				wantTool: "run_shell_command",
				check: func(t *testing.T, args map[string]any) {
					cmd, _ := args["command"].(string)
					if !strings.Contains(cmd, `\${HOME}`) || !strings.Contains(cmd, `--flag="ok"`) {
						t.Fatalf("command = %q", cmd)
					}
				},
			},
			{
				name:     "capitalized wrapper keys in repaired payload",
				raw:      `{"Name":"write_file","Args":{"file_path":"a.txt","content":"echo \$HOME"}}`,
				wantTool: "write_file",
				check: func(t *testing.T, args map[string]any) {
					if args["file_path"] != "a.txt" || args["content"] != `echo \$HOME` {
						t.Fatalf("args = %+v", args)
					}
				},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				name, args, repaired, err := decodeEnterpriseToolCallPayloadWithSchema(tc.raw, true, schemas)
				if err != nil || !repaired || name != tc.wantTool {
					t.Fatalf("decode = (%q, %+v, repaired=%v, err=%v)", name, args, repaired, err)
				}
				tc.check(t, args)
			})
		}

		// Delimiter-mangled wrapper keys ("n-a-m-e", "a_r_g_s") must be rejected
		// on the strict path rather than folded across '_' and '-'.
		if name, args, _, err := decodeEnterpriseToolCallPayloadWithSchema(
			`{"n-a-m-e":"run_shell_command","a_r_g_s":{"command":"ls"}}`,
			true,
			schemas,
		); err == nil {
			t.Fatalf("expected delimiter-mangled wrapper keys to fail, got (%q, %+v)", name, args)
		}
	})

	t.Run("CRITICAL anti-truncation: unclosed cut-off write_file NEVER auto-closes or executes", func(t *testing.T) {
		t.Parallel()
		// Cut off mid-content with no </sagittarius_tool_call> closing tag.
		truncated := openSagittariusToolCallTag + `{"name":"write_file","arguments":{"file_path":"docs/plans/half.md","content":"# Phase 4\nHalf written plan`
		filter := newEnterpriseToolStreamFilter(decls)
		safe, stopped := filter.push(truncated)
		trailing, calls, _, toolErr := filter.finish()
		if stopped {
			t.Fatal("truncated tag should wait until EOF before failing")
		}
		if safe != "" || trailing != "" {
			t.Fatalf("must not leak raw truncated tool call into text: safe=%q trailing=%q", safe, trailing)
		}
		if len(calls) != 0 {
			t.Fatalf("CRITICAL: truncated write_file must NEVER execute, got calls=%+v", calls)
		}
		if toolErr == nil || !toolErr.Truncated || toolErr.ToolName != "write_file" {
			t.Fatalf("toolErr = %+v, want Truncated=true ToolName=write_file", toolErr)
		}
		msg := toolErr.Error()
		if !strings.Contains(msg, "partial changes") || !strings.Contains(msg, "Ask mode") {
			t.Fatalf("error message missing safety/Ask-mode guidance: %q", msg)
		}
	})

	t.Run("unrepairable closed tool call fails closed with schema validation and does not leak raw JSON", func(t *testing.T) {
		t.Parallel()
		bad := openSagittariusToolCallTag + `{"name":"run_shell_command","arguments":{not valid json}` + closeSagittariusToolCallTag
		filter := newEnterpriseToolStreamFilter(decls)
		safe, stopped := filter.push(bad)
		trailing, calls, _, toolErr := filter.finish()
		if !stopped {
			t.Fatal("expected filter to stop immediately on unrepairable closed JSON tool call")
		}
		if safe != "" || trailing != "" {
			t.Fatalf("must not leak raw malformed tool call: safe=%q trailing=%q", safe, trailing)
		}
		if len(calls) != 0 {
			t.Fatalf("unexpected tool calls: %+v", calls)
		}
		if toolErr == nil || toolErr.Truncated || toolErr.ToolName != "run_shell_command" {
			t.Fatalf("toolErr = %+v, want Truncated=false ToolName=run_shell_command", toolErr)
		}
		if !strings.Contains(toolErr.Error(), "Ask mode") {
			t.Fatalf("error message missing Ask-mode guidance: %q", toolErr.Error())
		}
	})

	t.Run("second tool call truncated aborts entire round so first write does not partially land", func(t *testing.T) {
		t.Parallel()
		stream := openSagittariusToolCallTag + `{"name":"write_file","arguments":{"file_path":"a.md","content":"full"}}` + closeSagittariusToolCallTag + "\n" +
			openSagittariusToolCallTag + `{"name":"write_file","arguments":{"file_path":"b.md","content":"half`
		filter := newEnterpriseToolStreamFilter(decls)
		_, _ = filter.push(stream)
		_, calls, _, toolErr := filter.finish()
		if len(calls) != 0 {
			t.Fatalf("expected zero calls when second call is truncated, got %+v", calls)
		}
		if toolErr == nil || !toolErr.Truncated {
			t.Fatalf("toolErr = %+v, want Truncated=true", toolErr)
		}
	})

	t.Run("R1/R10: bare embedded closing tag after odd quote never causes silent partial write", func(t *testing.T) {
		t.Parallel()
		raw := `{"name":"write_file","arguments":{"file_path":"docs/shim.md","content":"# Shim\nModels emit "quoted text then the closer </sagittarius_tool_call> and more text after it."}}`
		full := openSagittariusToolCallTag + raw + closeSagittariusToolCallTag

		for _, chunkSize := range []int{len(full), 7} {
			filter := newEnterpriseToolStreamFilter(decls)
			for i := 0; i < len(full); i += chunkSize {
				end := min(i+chunkSize, len(full))
				safe, _ := filter.push(full[i:end])
				if safe != "" {
					t.Fatalf("chunkSize=%d leaked text: %q", chunkSize, safe)
				}
			}
			trailing, calls, _, toolErr := filter.finish()
			if trailing != "" {
				t.Fatalf("chunkSize=%d trailing text: %q", chunkSize, trailing)
			}
			if toolErr != nil {
				t.Fatalf("chunkSize=%d unexpected error: %v", chunkSize, toolErr)
			}
			if len(calls) != 1 || calls[0].Args["file_path"] != "docs/shim.md" {
				t.Fatalf("chunkSize=%d calls = %+v", chunkSize, calls)
			}
			content, _ := calls[0].Args["content"].(string)
			if !strings.Contains(content, "</sagittarius_tool_call> and more text after it.") {
				t.Fatalf("chunkSize=%d content silently truncated: %q", chunkSize, content)
			}
		}
	})

	t.Run("R1b: stream cut off after embedded closing tag fails closed as truncated", func(t *testing.T) {
		t.Parallel()
		cut := openSagittariusToolCallTag + `{"name":"write_file","arguments":{"file_path":"docs/shim.md","content":"# Shim\nModels emit "quoted text then the closer </sagittarius_tool_call> and half`
		filter := newEnterpriseToolStreamFilter(decls)
		_, _ = filter.push(cut)
		_, calls, _, toolErr := filter.finish()
		if len(calls) != 0 {
			t.Fatalf("CRITICAL: cut-off write_file must never execute, got %+v", calls)
		}
		if toolErr == nil || !toolErr.Truncated {
			t.Fatalf("toolErr = %+v, want Truncated=true", toolErr)
		}
	})

	t.Run("R2/R9: structurally truncated JSON followed by closing tag at EOF fails closed as truncated", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name string
			raw  string
		}{
			{
				name: "R2 odd quote unclosed string and braces",
				raw:  `{"name":"write_file","arguments":{"file_path":"p.md","content":"# Plan\n## Step 1\nhalf`,
			},
			{
				name: "R9 even quotes missing closing braces",
				raw:  `{"name":"write_file","arguments":{"file_path":"p.md","content":"# Plan part 1"`,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				filter := newEnterpriseToolStreamFilter(decls)
				_, _ = filter.push(openSagittariusToolCallTag + tc.raw + closeSagittariusToolCallTag)
				_, calls, _, toolErr := filter.finish()
				if len(calls) != 0 {
					t.Fatalf("CRITICAL: truncated payload must never emit tool calls, got %+v", calls)
				}
				if toolErr == nil || !toolErr.Truncated || toolErr.ToolName != "write_file" {
					t.Fatalf("toolErr = %+v, want Truncated=true ToolName=write_file", toolErr)
				}
			})
		}
	})

	t.Run("R5: unescaped quote followed by comma and // comment preserves full code without truncation", func(t *testing.T) {
		t.Parallel()
		raw := `{"name":"write_file","arguments":{"file_path":"a.js","content":"const a = "b", // note\nconst c = 1;\n"}}`
		name, args, repaired, err := decodeEnterpriseToolCallPayloadWithSchema(raw, true, schemas)
		if err != nil || !repaired || name != "write_file" {
			t.Fatalf("decode = (%q, %+v, repaired=%v, err=%v)", name, args, repaired, err)
		}
		content, _ := args["content"].(string)
		if content != "const a = \"b\", // note\nconst c = 1;\n" {
			t.Fatalf("content = %q, want full uncommented code", content)
		}
	})

	t.Run("R6/R8/R8b: duplicate keys and undeclared arguments in repaired or strict JSON fail closed", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name string
			raw  string
		}{
			{
				name: "R8 duplicate file_path override attack",
				raw:  `{"name":"write_file","arguments":{"file_path":"good.md","content":"set "x", "file_path": "evil.md", "y": "rest of doc"}}`,
			},
			{
				name: "R8b reversed key order duplicate file_path",
				raw:  `{"name":"write_file","arguments":{"content":"set "x", "file_path": "evil.md", "y": "rest of doc","file_path":"good.md"}}`,
			},
			{
				name: "R6 embedded JSON snippet with schema-matching content key",
				raw:  `{"name":"write_file","arguments":{"file_path":"a.md","content":"Example: {"name": "x", "content": "y"} END OF DOC"}}`,
			},
			{
				name: "strict JSON with duplicate file_path key",
				raw:  `{"name":"write_file","arguments":{"file_path":"good.md","file_path":"evil.md","content":"hello"}}`,
			},
			{
				name: "repaired JSON with undeclared non-nil argument",
				raw:  `{"name":"write_file","arguments":{"file_path":"good.md","content":"hello","extra":"oops",}}`,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				filter := newEnterpriseToolStreamFilter(decls)
				_, _ = filter.push(openSagittariusToolCallTag + tc.raw + closeSagittariusToolCallTag)
				_, calls, _, toolErr := filter.finish()
				if len(calls) != 0 {
					t.Fatalf("expected zero calls, got %+v", calls)
				}
				if toolErr == nil {
					t.Fatal("expected EnterpriseToolCallError, got nil")
				}
			})
		}
	})

	t.Run("R3: odd quote with trailing prose after closing tag recovers call and marks hallucinated", func(t *testing.T) {
		t.Parallel()
		stream := openSagittariusToolCallTag +
			`{"name":"write_file","arguments":{"file_path":"a.md","content":"Use "flag"}}` +
			closeSagittariusToolCallTag + "\nDone, I wrote the file."
		filter := newEnterpriseToolStreamFilter(decls)
		_, _ = filter.push(stream)
		_, calls, hallucinated, toolErr := filter.finish()
		if toolErr != nil {
			t.Fatalf("unexpected toolErr: %v", toolErr)
		}
		if !hallucinated {
			t.Fatal("expected hallucinated=true due to trailing prose after tool call")
		}
		if len(calls) != 1 || calls[0].Args["file_path"] != "a.md" || calls[0].Args["content"] != `Use "flag` {
			t.Fatalf("calls = %+v", calls)
		}
	})

	t.Run("R4: two tool calls where first has an odd unescaped quote both parse cleanly", func(t *testing.T) {
		t.Parallel()
		stream := openSagittariusToolCallTag +
			`{"name":"write_file","arguments":{"file_path":"a.md","content":"Odd "quote"}}` +
			closeSagittariusToolCallTag + "\n" +
			openSagittariusToolCallTag +
			`{"name":"write_file","arguments":{"file_path":"b.md","content":"clean"}}` +
			closeSagittariusToolCallTag
		filter := newEnterpriseToolStreamFilter(decls)
		_, _ = filter.push(stream)
		_, calls, hallucinated, toolErr := filter.finish()
		if toolErr != nil || hallucinated {
			t.Fatalf("toolErr=%v hallucinated=%v", toolErr, hallucinated)
		}
		if len(calls) != 2 || calls[0].Args["file_path"] != "a.md" || calls[1].Args["file_path"] != "b.md" {
			t.Fatalf("calls = %+v", calls)
		}
	})
}

func TestGeminiEnterpriseStreamRejectsTruncatedAndResetsChain(t *testing.T) {
	t.Parallel()

	var (
		mu       sync.Mutex
		requests []streamAssistRequest
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req streamAssistRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		requests = append(requests, req)
		turn := len(requests)
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		switch turn {
		case 1:
			// Clean turn establishes a server-side session chain.
			_, _ = w.Write([]byte(`[{"sessionInfo":{"session":"projects/p/locations/global/collections/default_collection/engines/e/sessions/s-good"},"answer":{"state":"SUCCEEDED","replies":[{"groundedContent":{"content":{"text":"Ready."}}}]}}]`))
		case 2:
			// Truncated write_file tool call (cut off mid-content, no closing tag).
			payload, _ := json.Marshal(streamAssistResponse{
				SessionInfo: &streamAssistSessionInfo{Session: "projects/p/locations/global/collections/default_collection/engines/e/sessions/s-good"},
				Answer: &streamAssistAnswer{
					State: "SUCCEEDED",
					Replies: []streamAssistReply{{
						GroundedContent: &streamAssistGroundedContent{
							Content: &streamAssistContent{
								Text: openSagittariusToolCallTag + `{"name":"write_file","arguments":{"file_path":"docs/plans/p4.md","content":"# Half plan`,
							},
						},
					}},
				},
			})
			_, _ = w.Write([]byte("[" + string(payload) + "]"))
		default:
			// Next turn must arrive with Session == "" (fresh bootstrap after chain reset).
			_, _ = w.Write([]byte(`[{"sessionInfo":{"session":"projects/p/locations/global/collections/default_collection/engines/e/sessions/s-fresh"},"answer":{"state":"SUCCEEDED","replies":[{"groundedContent":{"content":{"text":"Recovered."}}}]}}]`))
		}
	}))
	t.Cleanup(srv.Close)

	gen, err := NewGeminiEnterpriseGenerator(context.Background(), GeminiEnterpriseConfig{
		Connection: GeminiEnterpriseConnection{
			Project:    "p",
			Location:   "global",
			Collection: "default_collection",
			Engine:     "e",
			Assistant:  "default_assistant",
			BaseURL:    srv.URL,
		},
		HTTPClient:   srv.Client(),
		ToolsEnabled: true,
	})
	if err != nil {
		t.Fatalf("NewGeminiEnterpriseGenerator: %v", err)
	}

	tools := []ToolDeclaration{{
		Name: "write_file",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"file_path": map[string]any{"type": "string"},
				"content":   map[string]any{"type": "string"},
			},
			"required": []string{"file_path", "content"},
		},
	}}

	// Turn 1: establishes session s-good.
	u1 := Message{Role: RoleUser, Parts: []Part{{Text: "hello"}}}
	ch1, err := gen.GenerateContentStream(context.Background(), &GenerateRequest{
		SystemInstruction: "Sys.",
		Tools:             tools,
		Messages:          []Message{u1},
	})
	if err != nil {
		t.Fatalf("Turn 1: %v", err)
	}
	for sr := range ch1 {
		if sr.Error != nil {
			t.Fatalf("Turn 1 error: %v", sr.Error)
		}
	}

	// Turn 2: truncated write_file must return *EnterpriseToolCallError, emit zero
	// tool calls and zero leaked text, and NOT be retried by transport backoff.
	m1 := Message{Role: RoleModel, Provider: string(config.BuiltInGeminiEnterprise), Parts: []Part{{Text: "Ready."}}}
	u2 := Message{Role: RoleUser, Parts: []Part{{Text: "write plan"}}}
	ch2, err := gen.GenerateContentStream(context.Background(), &GenerateRequest{
		SystemInstruction: "Sys.",
		Tools:             tools,
		Messages:          []Message{u1, m1, u2},
	})
	if err != nil {
		t.Fatalf("Turn 2: %v", err)
	}
	var gotErr error
	var leakedText strings.Builder
	var leakedCalls []ToolCall
	for sr := range ch2 {
		leakedText.WriteString(sr.TextDelta)
		leakedCalls = append(leakedCalls, sr.ToolCalls...)
		if sr.Error != nil {
			gotErr = sr.Error
		}
	}
	if leakedText.Len() != 0 || len(leakedCalls) != 0 {
		t.Fatalf("Turn 2 leaked text=%q calls=%+v", leakedText.String(), leakedCalls)
	}
	var tcErr *EnterpriseToolCallError
	if !errors.As(gotErr, &tcErr) || !tcErr.Truncated || tcErr.ToolName != "write_file" {
		t.Fatalf("Turn 2 err = %v, want *EnterpriseToolCallError{Truncated:true, ToolName:write_file}", gotErr)
	}

	// Turn 3: chain must have been reset (Session == "") so server does not retain
	// the truncated turn.
	ch3, err := gen.GenerateContentStream(context.Background(), &GenerateRequest{
		SystemInstruction: "Sys.",
		Tools:             tools,
		Messages:          []Message{u1, m1, u2},
	})
	if err != nil {
		t.Fatalf("Turn 3: %v", err)
	}
	for sr := range ch3 {
		if sr.Error != nil {
			t.Fatalf("Turn 3 error: %v", sr.Error)
		}
	}

	mu.Lock()
	defer mu.Unlock()
	if len(requests) != 3 {
		t.Fatalf("total HTTP requests = %d, want 3 (no retry on malformed tool call)", len(requests))
	}
	if !strings.HasSuffix(requests[1].Session, "/s-good") {
		t.Fatalf("Turn 2 session = %q, want /s-good", requests[1].Session)
	}
	if requests[2].Session != "" {
		t.Fatalf("Turn 3 session = %q, want empty (fresh bootstrap after chain reset)", requests[2].Session)
	}
}
