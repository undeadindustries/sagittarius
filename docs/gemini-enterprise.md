# Google Gemini Enterprise (`gemini-enterprise`)

Use the built-in **Gemini Enterprise** provider (`gemini-enterprise`, aliases
`enterprise` and `agentspace`) when your Google Workspace or Cloud Identity
account holds a per-user **Gemini Enterprise Standard or Plus** (Agentspace)
seat license.

If you instead pay per token on a Google Cloud project or authenticate with a
service account, use [Google Cloud Vertex AI](vertex-ai.md) (`gemini-vertex`).

## Why Gemini Enterprise uses Discovery Engine `:streamAssist`

Per-user Gemini Enterprise seat licenses attach to human Google identities and
are served through the Discovery Engine Assistant API (`:streamAssist`), not
raw `aiplatform.googleapis.com` endpoints:

- For `global`, Sagittarius calls `https://discoveryengine.googleapis.com/v1/projects/{project}/locations/global/collections/{collection}/engines/{engine}/assistants/{assistant}:streamAssist`.
- For regional or multi-regional apps (`us`, `eu`), Sagittarius calls `https://{location}-discoveryengine.googleapis.com/v1/...:streamAssist`.

Service accounts cannot hold per-user Gemini Enterprise licenses. Sagittarius
authenticates with human OAuth 2.0 or Workforce Identity Application Default
Credentials (`authorized_user`, `external_account`, or
`external_account_authorized_user`), attaches `X-Goog-User-Project` for quota
checks, and rejects service account keys, service account impersonation URLs,
and Compute Engine metadata server credentials.

## Setup in four steps

You can view these same steps with your project and engine filled in from TUI
`/providers` (**Setup guide**) or Desktop **Settings -> Providers -> Gemini
Enterprise -> How To**.

1. **Sign in with your licensed human Google account:**

   ```bash
   gcloud auth application-default login
   ```

2. **Set your Google Cloud quota project:**

   ```bash
   gcloud auth application-default set-quota-project YOUR_PROJECT_ID
   ```

3. **Enable Discovery Engine and verify IAM roles on the project:**

   ```bash
   gcloud services enable discoveryengine.googleapis.com --project YOUR_PROJECT_ID
   ```

   Your human user principal needs both roles on `YOUR_PROJECT_ID`:
   - `roles/discoveryengine.agentspaceUser` (or permission `discoveryengine.assistants.assist`)
   - `roles/serviceusage.serviceUsageConsumer` (allows `X-Goog-User-Project` quota checks)

4. **Configure the provider in Sagittarius and test:**

   Find your App / Engine ID in Google Cloud Console under **Gemini Enterprise
   (Agentspace) -> Apps**. In TUI `/providers` or Desktop **Settings ->
   Providers**, open **Gemini Enterprise** and set:
   - `project`: `YOUR_PROJECT_ID`
   - `location`: `global` (or `us` / `eu` to match the multi-region of your app)
   - `engine`: `YOUR_ENGINE_ID`

   Run **Test connection** (or **Test Connection** in Desktop) to send a
   one-shot `:streamAssist` check and confirm your credentials, quota project,
   IAM roles, and engine ID.

First-run onboarding also offers **Google Gemini Enterprise (Standard / Plus
license)** directly.

## Settings and environment fallbacks

| Setting | Order of resolution |
| --- | --- |
| `project` | `project` setting, `SAGITTARIUS_GEMINI_ENTERPRISE_PROJECT`, `GOOGLE_CLOUD_PROJECT`, `CLOUDSDK_CORE_PROJECT` |
| `location` | `location` setting, `SAGITTARIUS_GEMINI_ENTERPRISE_LOCATION`, `global` |
| `engine` | `engine` setting, `SAGITTARIUS_GEMINI_ENTERPRISE_ENGINE`, `SAGITTARIUS_GEMINI_ENTERPRISE_APP_ID` |
| `assistant` | `assistant` setting, `SAGITTARIUS_GEMINI_ENTERPRISE_ASSISTANT`, `default_assistant` |
| `collection` | `collection` setting, `SAGITTARIUS_GEMINI_ENTERPRISE_COLLECTION`, `default_collection` |
| `dataStores` | `dataStores` setting, `SAGITTARIUS_GEMINI_ENTERPRISE_DATA_STORES`, empty (uses app default data stores) |
| `webGrounding` | `webGrounding` setting, `SAGITTARIUS_GEMINI_ENTERPRISE_WEB_GROUNDING`, `true` |
| `credentialsFile` | `credentialsFile` setting, `GOOGLE_APPLICATION_CREDENTIALS`, local `gcloud` ADC file (`$CLOUDSDK_CONFIG/application_default_credentials.json` or `~/.config/gcloud/application_default_credentials.json`, `%APPDATA%\gcloud\application_default_credentials.json` on Windows) |

Quota checks use the quota project stored in your ADC file (or
`GOOGLE_CLOUD_QUOTA_PROJECT`) for `X-Goog-User-Project`, falling back to
`project`.

`project`, `location`, `engine`, `assistant`, `collection`, `dataStores`, and
`credentialsFile` are global-only connection settings. Project
`.sagittarius/settings.json` files cannot override them.

Model discovery queries the engine resource (`GET .../engines/{engine}`) for
`MODEL_ENABLED` entries in `modelConfigs` and prefixes `"default"` (which omits
`generationSpec.modelId` so the enterprise app uses its configured default
model). When `project`, `engine`, or human ADC is not configured yet, it falls
back to `"default"`, `"gemini-2.5-pro"`, and `"gemini-2.5-flash"`.

```json
{
  "providers": {
    "active": "gemini-enterprise",
    "gemini-enterprise": {
      "model": "default",
      "project": "my-enterprise-project",
      "location": "global",
      "engine": "my-agentspace-app-id"
    }
  }
}
```

## Grounding, citations, tools, and attachments

- **Google Web Grounding (`webGrounding`, default `true`):** Sends
  `toolsSpec.webGroundingSpec: {}` on `:streamAssist` turns so responses stay
  grounded in live Google Search results and append deduplicated **Sources**
  links from `textGroundingMetadata`. Set `webGrounding` to `false` if your
  enterprise app disables public web grounding.
- **Enterprise Data Stores (`dataStores`, optional):** Leave blank to search all
  connectors linked to the app in Google Cloud Console, or provide a
  comma-separated list of Data Store IDs (or full
  `projects/{project}/locations/{location}/collections/{collection}/dataStores/{id}`
  paths) to scope `toolsSpec.vertexAiSearchSpec`. Bare IDs automatically resolve
  the engine's numeric project number.
- **`google_web_search` tool routing:** When `gemini-enterprise` is the active
  provider (and `webGrounding` is enabled), `google_web_search` runs through
  Gemini Enterprise `:streamAssist` instead of calling a separate Gemini API key
  or Vertex AI endpoint. On other providers without a Gemini API key or Vertex
  AI configured, `google_web_search` also falls back to a configured
  `gemini-enterprise` provider before Brave or DuckDuckGo.
- **Images, PDFs, and workspace files:** Attached or pasted images (`png`,
  `jpeg`, `webp`, `gif`) and PDFs are uploaded to the Discovery Engine session
  via `:addContextFile` (`fileIds`), while text, HTML, and code files attach as
  inline `<attached_file>` blocks or `@file` mentions.
- **Local tools (`enableTools`, default `false`):** Discovery Engine
  `:streamAssist` has no native `functionDeclarations` field on the wire. By
  default Sagittarius disables client-side tool declarations and strips tool
  instructions from the system prompt for clean grounded enterprise chat with
  server-side `:streamAssist` session continuity. Set `enableTools: true` to opt
  into the prompt-driven `<sagittarius_tool_call>` local tools shim.
- **Opt-in (`enableTools: true`):** Setting `"enableTools": true` under
  `providers.gemini-enterprise` turns on a structured `<sagittarius_tool_call>`
  ReAct prompt shim. Model tool calls parse on the client and run through the
  standard `tools.Scheduler` pipeline, keeping mode gates, project-boundary
  checks, user approvals, and lifecycle hooks intact.
