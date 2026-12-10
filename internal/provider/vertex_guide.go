package provider

import (
	"fmt"
	"strings"
)

// VertexSetupGuide returns a concise, copy-pasteable setup guide for the
// Vertex AI provider covering both human-user Application Default Credentials
// (ADC) and Service Account JSON keys. When projectID is empty, a placeholder
// is substituted so every command is directly runnable after editing.
func VertexSetupGuide(projectID string) string {
	project := strings.TrimSpace(projectID)
	if project == "" {
		project = "YOUR_PROJECT_ID"
	}
	return fmt.Sprintf(`Vertex AI Setup Guide (Project: %s)

Important - Vertex AI vs. Gemini Enterprise:
  This provider (vertex) calls Google Cloud Vertex AI (aiplatform.googleapis.com),
  which is billed pay-as-you-go to your GCP project via a Service Account or ADC.
  If you have a per-user Gemini Enterprise Standard (or Plus / Agentspace) seat
  license, switch to the Gemini Enterprise (enterprise) provider instead — raw
  Vertex AI calls do not consume per-seat Gemini Enterprise licenses.

Option A - Use your Google account (gcloud ADC, billed to GCP project):
  1. Enable Vertex AI on your project:
     gcloud services enable aiplatform.googleapis.com --project %s
  2. Grant your account Vertex AI User (roles/aiplatform.user):
     gcloud projects add-iam-policy-binding %s \
       --member="user:YOU@YOUR_DOMAIN" \
       --role="roles/aiplatform.user"
  3. Sign in with Application Default Credentials:
     gcloud auth application-default login
     gcloud auth application-default set-quota-project %s
  4. In Sagittarius, leave Service Account JSON blank, set project to %s
     (location defaults to global), and run Test Vertex connection.

Option B - Service Account JSON key (headless / key-based, billed to GCP project):
  1. Enable API and create the Service Account:
     gcloud services enable aiplatform.googleapis.com --project %s
     gcloud iam service-accounts create sagittarius-vertex \
       --display-name="Sagittarius Vertex AI" --project %s
  2. Grant Vertex AI User (roles/aiplatform.user):
     gcloud projects add-iam-policy-binding %s \
       --member="serviceAccount:sagittarius-vertex@%s.iam.gserviceaccount.com" \
       --role="roles/aiplatform.user"
  3. Mint a key (requires iam.disableServiceAccountKeyCreation not enforced):
     gcloud iam service-accounts keys create ~/sagittarius-vertex-key.json \
       --iam-account="sagittarius-vertex@%s.iam.gserviceaccount.com"
     chmod 600 ~/sagittarius-vertex-key.json
  4. Paste the JSON into Sagittarius -> Vertex AI -> Service Account JSON
     (stored in OS keychain, never settings.json), delete the temporary file
     (or point credentialsFile at the 0600 file), and run Test Vertex connection.`,
		project, project, project, project, project, project, project, project, project, project)
}
