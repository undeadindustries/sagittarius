# Google Chat Bridge

Attach a Google Chat 1:1 direct message (DM) to any live Desktop app chat,
Team Lead session, or `sagittarius --attach` session, or run a standalone TUI or
headless bot service under `systemd` or `screen`.

Inbound events arrive via Google Cloud Pub/Sub pull subscription, so **no inbound
ports, public IPs, or webhooks are needed**. Outbound messages, interactive cards,
and image downloads use the official `google.golang.org/api/chat/v1` SDK.

---

## Architecture

Sagittarius supports two ways to bridge a 1:1 Google Chat DM:

1. **Daemon Mode (Desktop App, Team Lead, and `sagittarius --attach`):** `sagittarius daemon`
   manages a single Pub/Sub subscriber and connects to any chosen live session over
   an internal Protocol v2 loopback client. Switching the bridge between chats hands
   over your 1:1 DM cleanly without restarting the subscriber, and bridged chats have
   the same capabilities as the Desktop GUI (`team-lead`, `/goal`, bubbled Team Member
   approvals, Plan **Proceed**, `/btw` side questions, and Brain-Remote SSH sessions).
2. **Standalone CLI Mode (`--google-chat` and `--google-chat-only`):** An internal
   Hub (`internal/ui/hub`) multiplexes events across a standalone Bubble Tea TUI
   and the Google Chat DM (or runs headlessly without a terminal).

```
                  ┌──────────────┐
                  │ agent.Runner │
                  └──────┬───────┘
                         │
                  ┌──────▼───────┐
                  │   ui/hub     │
                  └──┬────────┬──┘
                     │        │
         RenderStream│        │RenderStream
     (cross-echo user)        │(cross-echo user)
                     │        │
             ┌───────▼──┐  ┌──▼──────────┐
             │ ui/term  │  │ ui/googlechat│
             │ (Bubble  │  └──────┬──────┘
             │   Tea)   │         │
             └──────────┘         │ Pub/Sub pull (inbound)
                                  │ REST API (outbound)
                                  │
                           ┌──────▼──────┐
                           │ Google Chat │
                           └─────────────┘
```

- **Input serialization:** Bounded prompt queuing prevents overlapping turns while keeping mid-turn `//stop` and `//btw` responsive.
- **Cross-echo with attribution:** Prompts sent from Desktop or the terminal echo to Google Chat (`[Desktop]` in daemon mode, `(via Terminal)` in standalone mode), and prompts sent in Google Chat appear live in Desktop as `You / Google Chat` and in the TUI as `(via Google Chat)`.
- **Zero double-rendering:** Agent turns stream live on Desktop/TUI while posting a single debounced `Working...` card with a **Stop** button and fence-safe Markdown reply chunks to Google Chat.

---

## Prerequisites & Google Cloud Setup

### 1. Create a Google Cloud Project & Enable APIs
1. Go to the [Google Cloud Console](https://console.cloud.google.com/).
2. Create or select a project (e.g. `my-sagittarius-project`).
3. Enable the **Google Chat API** (`chat.googleapis.com`) and **Cloud Pub/Sub API** (`pubsub.googleapis.com`).

### 2. Configure the Google Chat App
In the Google Cloud Console, go to **Google Chat API** -> **Configuration**:
- **Application info:**
  - **App name:** `Sagittarius` (or your preferred bot name)
  - **Avatar URL:** (optional image URL)
  - **Description:** `AI Coding and System Assistant`
- **Interactive features:**
  - Check **Enable interactive features**.
  - Under **Functionality**, select **Receive 1:1 messages** (do NOT enable group spaces).
  - Under **Connection settings**, select **Cloud Pub/Sub**.
  - Specify a Pub/Sub topic name, e.g. `projects/my-sagittarius-project/topics/sagittarius-chat`.
- **Visibility:**
  - Under **Availability**, select **Specific people and groups in your domain**.
  - Enter only your own Google Workspace / Google account email.

### 3. Create Pub/Sub Topic and Pull Subscription
In **Pub/Sub** -> **Subscriptions**:
1. Create a pull subscription (e.g. `sagittarius-chat-sub`) attached to your topic (`sagittarius-chat`).
2. Grant the Google Chat service account permission to publish to your topic:
   - Topic permissions: Add `chat-api-push@system.gserviceaccount.com` with the role **Pub/Sub Publisher**.

### 4. Create Service Account Credentials
In **IAM & Admin** -> **Service Accounts**, create a service account (e.g. `sagittarius-bot`).
2. Grant the service account the role **Pub/Sub Subscriber** (`roles/pubsub.subscriber`).
3. Create a JSON key for this service account and save it securely (e.g. `~/.sagittarius/google-chat-key.json`). Ensure file permissions are restrictive:
   ```bash
   chmod 600 ~/.sagittarius/google-chat-key.json
   ```

---

## Configuration in Sagittarius

Configure connection and allowlist settings in global `~/.sagittarius/settings.json` (or **Settings -> General -> Google Chat** in the Desktop app). Connection, allowlist, and credential keys are **global-only** so a cloned repository cannot redirect your bot credentials, `authorizedUsers`, or `spaceId`:

```json
{
  "sagittarius": {
    "chat": {
      "googleChat": {
        "enabled": true,
        "spaceId": "spaces/AAAAAAAAAAA",
        "authorizedUsers": [
          "users/10293847561029384756",
          "rob@example.com"
        ],
        "projectId": "my-sagittarius-project",
        "subscriptionId": "sagittarius-chat-sub",
        "credentialsFile": "~/.sagittarius/google-chat-key.json",
        "maxResultRunes": 2000,
        "confirmTimeout": 300
      }
    }
  }
}
```

### Settings Reference

| Setting | Type | Default | Scope | Description |
|---|---|---|---|---|
| `sagittarius.chat.googleChat.enabled` | bool | `false` | Global only | Auto-enable Google Chat in standalone runs |
| `sagittarius.chat.googleChat.spaceId` | string | `""` | Global only | Target 1:1 DM Space ID (e.g. `spaces/AAAA...`) |
| `sagittarius.chat.googleChat.authorizedUsers` | string[] | `[]` | Global only | Allowed user resource names (`users/<id>`) and/or emails |
| `sagittarius.chat.googleChat.projectId` | string | `""` | Global only | GCP Project ID hosting Pub/Sub |
| `sagittarius.chat.googleChat.subscriptionId` | string | `""` | Global only | Pub/Sub pull subscription ID |
| `sagittarius.chat.googleChat.credentialsFile` | string | `""` | Global only | Path to service account JSON key (accepts `~` paths; falls back to ADC if empty) |
| `sagittarius.chat.googleChat.maxResultRunes` | int | `2000` | Global or project | Max character length for tool outputs posted in standalone mode |
| `sagittarius.chat.googleChat.confirmTimeout` | int | `300` | Global or project | Seconds before standalone `--google-chat` approval cards expire and deny |

---

## Running Sagittarius with Google Chat

### Daemon Mode (Desktop App, Team Lead, & `sagittarius --attach`)
When running through the multi-session daemon (Desktop app or `sagittarius --attach`),
the daemon owns a single Pub/Sub pull subscription backed by `google.golang.org/api/chat/v1`
and bridges one active 1:1 DM chat at a time:

1. Configure `spaceId`, `authorizedUsers`, `projectId`, `subscriptionId`, and optional
   `credentialsFile` in **Global** settings (`~/.sagittarius/settings.json` or
   **Settings -> General -> Google Chat**). Daemon-mode connection and allowlist settings
   are global-only so untrusted repository configs cannot override them.
2. Click **Google Chat** in the Desktop chat header, choose **Toggle Google Chat Bridge**
   in the Command Palette (`Cmd+K`), or run `/google-chat on` in any Desktop or `--attach`
   chat (including a **Team Lead** running `/goal`). Bridging a second chat hands the DM
   over cleanly and moves the green `GChat` badge in the sidebar.
3. Prompts, responses, Plan **Proceed** cards, `ask_user` prompts (option buttons or
   free-text replies), and bubbled Team Member approval cards mirror live between
   Desktop and Google Chat. Answering a card on either surface clears the buttons on
   the other.
4. Because Google Chat's composer intercepts a single leading `/`, you can prefix any
   slash command with `//` from mobile or web (`//stop`, `//btw <question>`,
   `//sessions`, `//switch <n|id>`, `//yolo off`, `//goal status`, `//google-chat off`).
5. Inbound image uploads in Google Chat DM download via `chat/v1` `Media.Download` and
   attach as multimodal prompts. Sessions and Team Members that already have YOLO enabled
   locally can be bridged, while enabling YOLO remotely from Google Chat is blocked.

### Combined Mode (Standalone TUI + Google Chat)
Run Sagittarius normally with `--google-chat`:
```bash
sagittarius --google-chat
```
Both the terminal TUI and the Google Chat DM will be active simultaneously.

### Headless Standalone Service (`--google-chat-only`)
Run as a background daemon with no terminal required:
```bash
sagittarius --google-chat-only
```

#### Systemd User Service (`~/.config/systemd/user/sagittarius-chat.service`):
```ini
[Unit]
Description=Sagittarius Google Chat Bridge
After=network.target

[Service]
Type=simple
WorkingDirectory=/home/user/my-project
ExecStart=/usr/local/bin/sagittarius --google-chat-only
Restart=always
RestartSec=5
Environment=PATH=/usr/local/bin:/usr/bin

[Install]
WantedBy=default.target
```
Enable and start the service:
```bash
systemctl --user daemon-reload
systemctl --user enable --now sagittarius-chat.service
```

---

## Security Model

1. **DM Only (`singleUserBotDm`):** Group Spaces are refused. The bot only engages in private 1:1 DMs.
2. **Authorized Sender Check:** Every incoming message and card button click is verified against `authorizedUsers`. Unauthorized messages and clicks are dropped silently.
3. **Interactive Approvals:** Destructive tools (`write_file`, mutating shell commands, and bubbled Team Member approvals) generate interactive cards with "Allow once", "Allow session", and "Deny" buttons. Answering on Desktop or Google Chat resolves both surfaces immediately.
4. **YOLO & Command Guardrails:** Standalone CLI flags (`--google-chat` and `--google-chat-only`) refuse `--yolo` at startup. In daemon mode (Desktop, Team Lead, and `--attach`), you can bridge chats that already enabled YOLO locally and turn YOLO off remotely (`//yolo off`), while enabling YOLO remotely, `!` shell escapes, `/run`, `/sudo`, and `/hooks` mutations from Google Chat are blocked.
5. **Confirmation Lifetimes & Stale Backlog Protection:** In daemon mode, approvals wait until you answer or cancel the turn (matching the Desktop app) and Pub/Sub messages older than 5 minutes are dropped on startup/reconnect. In standalone CLI mode, unanswered cards fail closed after `confirmTimeout` seconds.
6. **Tool Output Redaction:** Bearer tokens, private keys, and API keys are redacted before being posted to Google Chat.
7. **Stop Control:** Every turn posts a live status card with a "Stop" button, and sending `//stop` (or `/stop`) cancels in-flight model generation, tool execution, cascaded Team Member turns, and any queued follow-up prompts.
