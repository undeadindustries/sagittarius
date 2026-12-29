# Google Cloud Vertex AI & Model Garden (`gemini-vertex`)

Sagittarius can reach **Gemini** and **Model Garden partner models** through
Google Cloud Vertex AI (`aiplatform.googleapis.com`). Use this provider
(`gemini-vertex`, alias `vertex`) when your organization bills Gemini or
serverless Model Garden models pay-as-you-go to a Google Cloud project via a
service account or user Application Default Credentials.

> [!IMPORTANT]
> If you hold a per-user **Gemini Enterprise Standard or Plus** (Agentspace)
> seat license, use the built-in **Gemini Enterprise** (`gemini-enterprise`)
> provider instead. See [Gemini Enterprise](gemini-enterprise.md). Raw Vertex AI
> requests bill per token to your GCP project and do not use per-seat Gemini
> Enterprise licenses.

The regular **Gemini** provider (`gemini-apikey`, API key from Google AI Studio)
stays available next to both, but Google AI Studio serves Google's own
`gemini-*` and `gemma-*` models only. Partner Model Garden models (Anthropic
Claude, OpenAI `gpt-oss`, DeepSeek, Meta Llama, Mistral, xAI Grok, Z.ai GLM, and
custom deployed endpoints) require **Vertex AI** (`gemini-vertex`).

## Supported Model Garden routes

Sagittarius automatically routes each model selected on `gemini-vertex` to the
matching Vertex AI protocol over an auto-refreshing GCP OAuth2 client:

| Model specifier | Vertex AI endpoint & wire protocol |
| --- | --- |
| `gemini-*`, `gemma-*`, `google/*` | `google.golang.org/genai` (`BackendVertexAI`) |
| `anthropic/claude-*`, `claude-*` | `publishers/anthropic/models/{model}:streamRawPredict` (`anthropic_version: "vertex-2023-10-16"`) |
| `mistralai/*` | `publishers/mistralai/models/{model}:streamRawPredict` (OpenAI-compatible chat body) |
| `openai/*`, `deepseek-ai/*`, `meta/*`, `xai/*`, `zai-org/*`, `*-maas` | `endpoints/openapi/chat/completions` (OpenMaaS OpenAI-compatible chat) |
| `endpoints/{endpoint_id}` | `endpoints/{endpoint_id}/chat/completions` (self-deployed OSS endpoints) |

Partner models such as Anthropic Claude and Meta Llama require one-time
enablement on their Model Garden card in Google Cloud Console before calling.
Some OpenMaaS models (for example `openai/gpt-oss-120b-maas`) serve on regional
locations such as `us-central1` rather than `global`.

## What the project needs

1. **The Vertex AI API is enabled.**

   ```bash
   gcloud services enable aiplatform.googleapis.com --project YOUR_PROJECT
   ```

2. **The signing account has the Vertex AI User role** (`roles/aiplatform.user`).
   For a service account:

   ```bash
   gcloud projects add-iam-policy-binding YOUR_PROJECT \
     --member=serviceAccount:NAME@YOUR_PROJECT.iam.gserviceaccount.com \
     --role=roles/aiplatform.user
   ```

   For your own Google account, use `--member=user:you@example.com`.

3. **The model is available in your location.** Sagittarius uses the `global`
   location unless you set another one. Not every model in the catalog is
   callable in every project. **Test connection** tells you when a model is not
   available.

## Sign in

Sagittarius looks for credentials in this order and uses the first one it finds:

1. **A pasted service account key.** In `/providers`, select **Vertex AI**, then
   **Paste service account key (JSON)**. Paste the whole key file. Sagittarius
   checks that it is a service account key, then stores it in your OS keychain
   (or the encrypted credentials file when no keychain is available). The key
   never goes into `settings.json`. If you have not set a project, Sagittarius
   saves the key's project.
2. **A service account key file.** Set **credentialsFile** to an absolute path
   (or a path that starts with `~/`). Sagittarius validates the file before it
   saves the path. Keep the file readable only by you (`chmod 600`).
   **Test connection** warns when other users can read it.
3. **Application Default Credentials.** Run:

   ```bash
   gcloud auth application-default login
   ```

   `GOOGLE_APPLICATION_CREDENTIALS` and the Compute Engine metadata server also
   work, because this step uses Google's standard credential lookup.

To stop using a pasted key, select
**Use key file or gcloud login instead (remove stored key)**.

Only `service_account` keys are accepted for the pasted key and the key file.
Other Google credential types (`external_account`, `authorized_user`) can send
token requests to other URLs, so Sagittarius refuses them. Use Application
Default Credentials for your own user login.

## Project and location

| Setting | Order of resolution |
| --- | --- |
| `project` | The `project` setting, then `GOOGLE_CLOUD_PROJECT`, then the key's `project_id`, then the project of your Application Default Credentials |
| `location` | The `location` setting, then `GOOGLE_CLOUD_LOCATION`, then `global` |

`project`, `location`, and `credentialsFile` are connection settings. They are
always saved to the global settings file. A project's
`.sagittarius/settings.json` cannot change them, so a cloned repository cannot
send your requests to another project or key file.

## Test connection

**Test connection** in the Vertex AI edit sheet sends one `countTokens` request
for the selected model. Google does not charge for it. A success line names the
account, project, location, and model. A failure names the fix:

| Failure | What Sagittarius tells you |
| --- | --- |
| API not enabled | The `gcloud services enable aiplatform.googleapis.com` command for your project |
| Missing role | The Vertex AI User role and the exact `add-iam-policy-binding` command |
| Model not found | The model is not available in that project and location |
| Credentials rejected | Which credential source Google rejected |

## First launch

The first-run setup screen offers **Google Cloud Vertex AI (pay-as-you-go)**
alongside **Google Gemini Enterprise (Standard / Plus license)**. Paste a
service account key, or leave it blank to use
`gcloud auth application-default login`. Then enter a project, or leave it blank
to use the key's project or `GOOGLE_CLOUD_PROJECT`. Sagittarius then lists the
Gemini models for that project.

## Settings example

```json
{
  "providers": {
    "active": "gemini-vertex",
    "gemini-vertex": {
      "model": "gemini-3.5-flash",
      "project": "my-gcp-project",
      "location": "global"
    }
  }
}
```

`vertex` is an alias for `gemini-vertex` in `/model`, and you can configure or switch providers in `/providers`.

## Web tools

`google_web_search` and the model-assisted part of `web_fetch` need a Gemini
client. A Gemini API key is used first. Without one, Sagittarius uses a
configured Vertex AI provider. `web_fetch` falls back to plain HTTP fetching if
the model cannot fetch a URL.

## Live test

The live test is skipped unless you enable it, because it bills your project:

```bash
gcloud auth application-default login
SAGITTARIUS_E2E_VERTEX=1 GOOGLE_CLOUD_PROJECT=YOUR_PROJECT GOOGLE_CLOUD_LOCATION=global \
  go test ./internal/provider -run TestVertexLive -v -count=1
```

Set `SAGITTARIUS_E2E_VERTEX_SA_FILE` to also test a service account key file,
and `SAGITTARIUS_E2E_VERTEX_MODEL` to choose the model (default
`gemini-3.5-flash`).
