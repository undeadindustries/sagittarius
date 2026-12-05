# Opt-in TCP + mTLS Daemon Listener

> **Prefer SSH when you can.** OpenSSH (`sagittarius --ssh` and `sagittarius daemon bridge`) already handles host identity, 2FA, ProxyJump, and agent forwarding without opening a network port. See [remote.md](remote.md). Use the TCP listener only when the client cannot run OpenSSH (for example, a tablet, a locked-down client, or a dedicated LAN/Tailscale setup).

The TCP listener is **off by default**. When you enable it, the daemon speaks the same Protocol v2 as its local Unix socket, authenticated strictly with **mutual TLS 1.3** against a per-daemon local Certificate Authority and a pinned client registry (`clients.json`). There is no password or bearer-token auth.

## Security Boundaries

- **Global settings only:** `daemon.tcp` is read only from `~/.sagittarius/settings.json`. Project `.sagittarius/settings.json` files are ignored so a cloned repository cannot open a network port.
- **Explicit bind address:** `daemon.tcp.listen` must include a host or IP (for example `100.64.0.10:7464` or `127.0.0.1:7464`). Implicit wildcard binds like `:7464` are rejected. An explicit `0.0.0.0:<port>` or `[::]:<port>` binds with a warning in logs and `sagittarius daemon status`.
- **TLS 1.3 only, pinned CA, pinned clients:** `MinVersion` is TLS 1.3, `ClientAuth` is `RequireAndVerifyClientCert`, and `ClientCAs` holds only your local CA. Even with a valid CA chain, a certificate whose SHA-256 fingerprint is not active in `~/.sagittarius/daemon/tls/clients.json` is rejected.
- **CA key in secure storage:** The CA private key is stored in the OS keychain (`sagittarius-daemon-ca`, or encrypted file fallback on headless Linux), not next to `server.key`.
- **Deny-by-default capabilities:** Every Protocol v2 method is mapped to one of four capabilities. Unclassified methods are denied over TCP, and `daemon/tls.reload` is local Unix socket only.

## Capability Model

Effective capabilities are the intersection of the capabilities embedded in the signed client certificate (`sagittarius:cap:<cap>` URI SANs) and its live entry in `clients.json`. Higher capabilities imply lower ones: `approve` and `admin` imply `prompt`, and `prompt` implies `read`. `admin` does **not** automatically imply `approve`; pass `--cap approve,admin` if a client needs both.

| Capability | What it allows over TCP |
| --- | --- |
| `read` | `initialize`, `daemon/info`, `project/list`, `session/list\|attach\|detach\|snapshot` (local sessions), `settings/schema\|get` (local), `*/list` read methods, `complete`, `bgproc/output`, and live event streams. |
| `prompt` | `read` + `session/new\|resume` (default approval mode, local host only), `session/prompt\|cancel\|close` (plain prompts and safe slash ops `/diff`, `/undo`, `/compress`, `/clear`, `/stats` on default-approval local sessions), answering local `ask` interactions, `subagent/cancel`, and `bgproc/kill`. |
| `approve` | `prompt` + answering tool confirmation prompts, `session/yolo`, `shell/input`, `project/create`, `session/new\|resume` with `yolo` or non-default approval mode, targeting live `yolo`/remote/brain-remote sessions, opening remote SSH/brain-remote workspaces, `remote/test`, and `remote/browse`. |
| `admin` | `prompt` + mutating configuration (`settings/set\|clear`, `mcp/*`, `providers/*` including secrets, `models/select\|setting`, `modes/set`, `reasoning/cycle`, `prompts/save\|delete\|select`, `tools/toggle`, `remote/save\|remove\|provision`, `onboarding/*`), `daemon/shutdown`, `!cmd` / `/run` shell shortcuts, and all other slash operations. |

Over TCP, tool confirmations record the authenticated certificate name as the approver identity; client-supplied `clientId` values are ignored.

## Setup (Tailscale or LAN Example)

### 1. Initialize the local CA on the daemon host

Pass every IP address or DNS name clients will connect to as `--san`:

```bash
sagittarius daemon tls init --san 100.64.0.10 --san workstation.tailnet.ts.net
```

This creates `~/.sagittarius/daemon/tls/` (`0700`) with `ca.crt`, `server.crt`, `server.key` (`0600`), and an empty `clients.json` (`0600`), and stores the CA private key in secure storage.

### 2. Enable the listener in global settings

Add a `daemon.tcp` block to `~/.sagittarius/settings.json` (or toggle it under **Daemon (Global Only)** in `/settings`) and restart the daemon:

```json
{
  "daemon": {
    "tcp": {
      "enabled": true,
      "listen": "100.64.0.10:7464"
    }
  }
}
```

```bash
sagittarius daemon stop
sagittarius daemon status
```

When the daemon starts, `sagittarius daemon status` prints `tcp=active listen=100.64.0.10:7464`.

### 3. Enroll a client

#### Preferred: CSR-first (private key never leaves the client)

On the **client** machine:

```bash
sagittarius tls csr --name laptop --out laptop.csr
```

Copy `laptop.csr` to the **daemon** host and sign it with least-privilege capabilities:

```bash
sagittarius daemon tls enroll \
  --name laptop \
  --cap prompt \
  --csr laptop.csr \
  --cert-out laptop.crt
```

Copy `laptop.crt` and `~/.sagittarius/daemon/tls/ca.crt` back to the **client** machine and import them:

```bash
sagittarius tls import --name laptop --cert laptop.crt --ca ca.crt
```

#### Fallback: PEM bundle (for devices that cannot run the CLI)

On the **daemon** host:

```bash
sagittarius daemon tls enroll \
  --name tablet \
  --cap prompt,approve \
  --out tablet-bundle.pem
```

Transfer `tablet-bundle.pem` (`0600`) over a secure channel, import it on the client (`sagittarius tls import --name tablet --bundle tablet-bundle.pem`), and delete the temporary bundle file.

### 4. Attach over TCP + mTLS

Interactive TUI:

```bash
sagittarius attach --tls 100.64.0.10:7464 --identity laptop --root /srv/my-project
```

Non-interactive one-shot prompt:

```bash
sagittarius attach --tls 100.64.0.10:7464 --identity laptop --root /srv/my-project -p "summarize git status"
```

## Listing and Revoking Clients

List enrolled clients on the daemon host:

```bash
sagittarius daemon tls list
```

Revoke a client by name or ID:

```bash
sagittarius daemon tls revoke laptop
```

Revocation updates `clients.json` atomically and signals the running daemon over its local Unix socket (`daemon/tls.reload`) to close every live TCP connection using that certificate immediately.
