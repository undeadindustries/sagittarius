package provider

import (
	"fmt"
	"strings"
)

// GeminiEnterpriseSetupGuide returns a concise 4-step setup guide for the
// built-in Gemini Enterprise (Agentspace :streamAssist) provider. Placeholders
// are substituted when projectID or engineID are empty so every command is
// directly runnable after editing.
func GeminiEnterpriseSetupGuide(projectID, engineID string) string {
	project := strings.TrimSpace(projectID)
	if project == "" {
		project = "YOUR_PROJECT_ID"
	}
	engine := strings.TrimSpace(engineID)
	if engine == "" {
		engine = "YOUR_ENGINE_ID"
	}
	return fmt.Sprintf(`Gemini Enterprise Setup Guide (Project: %s, Engine: %s)

Gemini Enterprise calls Discovery Engine (:streamAssist) on discoveryengine.googleapis.com
using your human Google identity so requests consume your assigned per-user Gemini
Enterprise seat license (service accounts cannot hold seat licenses).

1. Sign in as the licensed human user:
   gcloud auth application-default login

2. Set your quota project:
   gcloud auth application-default set-quota-project %s

3. Enable Discovery Engine API and verify required IAM roles on %s:
   gcloud services enable discoveryengine.googleapis.com --project %s
   Required roles for your user principal:
     - roles/discoveryengine.agentspaceUser (or discoveryengine.assistants.assist)
     - roles/serviceusage.serviceUsageConsumer

4. Configure Gemini Enterprise in Sagittarius (/providers -> Gemini Enterprise):
   - project:  %s
   - location: global (or us / eu matching your app's multi-region)
   - engine:   %s (App / Engine ID from Cloud Console -> Agentspace / Gemini Enterprise -> Apps)`,
		project, engine, project, project, project, project, engine)
}
