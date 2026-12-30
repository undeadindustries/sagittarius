# Desktop app

The desktop app is a window around the same per-user daemon the TUI attaches to. It has no agent of its own. On first launch it finds the `sagittarius` CLI, starts `sagittarius daemon` if one is not already running, and talks to it over Protocol v2. Close the window and your sessions keep running in the daemon.

It runs on macOS, Linux, and Windows.

## Using the app

Most TUI slash commands work in the composer as-is. The window adds buttons for the common ones:

- **Session menu (⋯ on a chat row) and Saved Checkpoints:** Rename, Export ATIF, Close, and Delete. Delete closes the chat first if it is open, then removes its saved history. The Resume Session dialog (`Cmd+Shift+R`) also lists **Saved Checkpoints** for the active workspace so you can save a tagged checkpoint (`+ Save Checkpoint`), resume one, or delete it.
- **Project menu (⋯ on a project row):** New chat, and Remove from list. Removing a project keeps its chats on disk, so opening the folder again brings them back.
- **Status bar and updates:** the git branch, a **BG (N)** pill while background processes are running (it opens the background task list), and a memory badge listing the loaded `AGENTS.md` and `MEMORY.md` files. The BG count refreshes every 5 seconds. Choose **Check for Updates...** from the application menu on macOS (or **Help -> Check for Updates...** on Linux and Windows) to compare your build against the latest GitHub release.
- **Unified Settings (`Cmd+,`):** consolidates **General**, **Providers**, **Models**, **Modes & Subagents** (with live `/readonly` posture toggle), **Prompts & Memory** (`MEMORY.md` entries, compaction, and `/constraints`), **MCP & Tools** (including `/skills` and `/agents` reload), **Hooks** (`/hooks` trust, test, enable/disable, and reload), and **SSH Hosts** into one tabbed dialog. Menu items and palette shortcuts deep-link straight to the matching tab.
- **Providers and 400+ model curation:** Save Key ignores blank input, **Clear Key** removes a stored key, and **Reset Settings to Defaults** drops per-provider setting overrides. Both [Vertex AI](vertex-ai.md) and [Gemini Enterprise](gemini-enterprise.md) include a **How To** setup guide (in Providers and Onboarding) with copyable `gcloud` commands. Each provider embeds an always-visible model checklist designed for 400+ model catalogs (such as OpenRouter), with multi-token search, **All** / **Checked** / **Unchecked** filter tabs, vendor chips, scoped Global/Project active-model lists, bulk select/clear, and custom model ID entry.
- **Model selector popover:** the bottom-bar `{provider}/{model}` popover adds live search, a scrollable list for large curated sets, a **Global** / **Project** save-scope toggle, and an inline confirmation warning before switching when the active transcript exceeds a smaller target context window.
- **System prompts:** **Import File…** loads a Markdown or text file (64 KiB max) into the editor for review before you save. The file is read on your machine, so this also works for SSH sessions.
- **Review changes and Undo buttons** appear above the composer once the active chat has file edits. Clicking **Review changes** opens the Changes tab in the right panel; `/diff` and `/undo` still work in the composer.
- **Archive and temporary chats:** right-click any chat to **Archive** or **Unarchive** it; archived chats stay hidden until you click **Show archived (N)** under that project. Press **Cmd+Shift+N** (or choose **New temporary chat** from a project menu) for a one-off chat that deletes its transcript and snapshots when you close it or quit the app; click **Keep** in the top bar (or run `/chat keep`) to save it permanently.
- **Opening and creating projects:** **Open Project** and **New...** sit at the top of the sidebar. The New Workspace dialog lets you pick the target host (or add a new SSH host on the spot), completes folder names as you type, and has a **Browse…** button: the system folder picker on your machine, or a folder list for SSH hosts. Open Remote Project works the same way.
- **Long chats:** a chat opens on its most recent 80 messages, so even weeks-long sessions load right away. Scroll toward the top and older messages load on their own, or click **Load earlier** (and **Load all** when 400 or fewer remain). Everything is there, including turns the model no longer sees after context compression, tool calls with their output, and thinking. Changing the provider, model, or system prompt keeps what you've loaded and where you are. The TUI's `--attach` shows the last 200 messages.
- **Right panel, Files explorer, Changes review, Terminal, and editor:** a 44 px icon rail on the right edge stays collapsed by default so chat gets the full window. Click `<<` (or press **Cmd+Alt+B**) to open **Files**, **Changes** (**Cmd+Shift+G**, with a pending-file count badge on the rail), **Terminal** (**Ctrl+`**), or any active plan tab. While the panel is open, live filesystem watching tracks expanded folders, open editor tabs, and `.git` state on both local and SSH workspaces so external edits, deletes, branch switches, and Worktree diffs update immediately (falling back to adaptive polling when a remote binary is older or watch limits are hit). Single-clicking a file previews it. Double-clicking or editing pins its tab and widens the panel to editor width (~50% of the workspace) with an inner splitter and tree toggle. Files up to 4 MiB edit in CodeMirror 6 with syntax highlighting, inline diff gutter markers (click a marker to jump to that hunk in Changes), search/replace, fold gutters, CRLF/UTF-8 BOM preservation, and `ifHash` conflict checks. Press **Cmd+S** to save. Closing a dirty tab prompts before discarding edits, while quitting backs up unsaved buffers by default (see [Unsaved changes and hot exit](#unsaved-changes-and-hot-exit)). Files from 4 to 50 MiB open read-only in chunks, images up to 5 MiB preview inline, and larger or binary files offer **Download...**, **Reveal**, or **Open in Default App**. Dragging files or folders from Finder or Explorer uploads them in 4 MiB chunks with **Replace**, **Keep Both**, or **Skip** conflict prompts. Deleting moves items into `<workspace>/.sagittarius/trash` on both local and SSH projects so **Cmd+Z** undoes deletes, renames, copies, creates, and replaced uploads. **Recently Deleted...** in the panel's `...` menu recovers items across restarts (default: 7 days or 2 GiB, after which local items move to your OS trash).
- **Terminal tab:** runs one or more interactive login shells inside the active workspace (local PTY on macOS/Linux, ConPTY PowerShell on Windows, or over SSH on remote workspaces). Open it with **Ctrl+`**, the rail icon, or right-clicking any folder or file in the Files tree and choosing **Open in Terminal**. Use the header bar to open additional shells (**Ctrl+Shift+`**), switch between them, search scrollback (**Cmd+F** on macOS / **Ctrl+Shift+F** on Linux and Windows), clear output, rename, kill, or restart an exited shell. Shells stay alive across panel collapses, chat switches, and brief reconnects (60-second grace window with a 256 KiB replay buffer) and terminate when you quit the app. When the terminal has focus, POSIX shell keys (`Ctrl+C`, `Ctrl+Z`, `Ctrl+B`, `Ctrl+T`, `Alt+1..4`, `Esc`) go straight to the shell; **Ctrl+`** returns focus to the chat composer.
- **Changes tab:** shows every file edit the agent made in the active chat, grouped **By file** or **By turn**, in **Unified** or **Split** diff view with syntax highlighting and word-level change highlights. **Accept** marks a hunk, file, or all files as reviewed without touching disk. **Reject** reverts a hunk, file, or turn atomically with on-disk conflict checks, blocks if an open editor has unsaved edits, and records the write on the snapshot stack so **Undo** (or **Cmd+Z** in the tab) restores it. Switch to **Worktree** for a read-only `git diff HEAD` plus untracked files (covering shell edits outside snapshots). Completed file-edit cards in chat also include a **Review** button that jumps straight to that edit.
- **Approvals and background attention:** tool confirmations and questions wait until you answer, cancel the turn, or close the chat (never timing out while you are in another window). Pending counts show on the menu-bar/tray icon and on the macOS Dock or Windows taskbar badge. When an approval arrives while the window is unfocused, the app bounces the Dock icon (or flashes the taskbar) once and sends an OS notification; if OS notifications are off or unavailable, a single banner lets you know.
- **Google Chat 1:1 DM bridge:** click **Google Chat** in the chat top bar (or choose **Toggle Google Chat Bridge** from the Command Palette, or run `/google-chat on`) to link the active chat, including a **Team Lead** running `/goal`, with your private Google Chat 1:1 DM. Bridging another chat hands the DM over and moves the green `GChat` badge in the sidebar. Prompts sent from your phone appear live in the transcript as **You · Google Chat** (with uploaded images attached inline), Desktop prompts echo to Google Chat as `[Desktop]`, and tool confirmations, bubbled Team Member approvals, `ask_user` questions, and Plan **Proceed** cards stay synchronized across both surfaces. Prefix slash commands with `//` in Google Chat (`//stop`, `//btw`, `//sessions`, `//switch`, `//yolo off`); see [google-chat.md](google-chat.md).
- **Plan review:** when the model calls `present_plan` in plan mode, the transcript shows a plan card with a **Proceed** button. Clicking the card opens the plan as a tab in the right panel (which switches to a slide-over drawer below 1100 px and can maximize to full width). Hover any heading, paragraph, list item, table, or code block to click **+** (or select text and press **C**) to attach a draft comment. Use **Send feedback** to revise the plan in plan mode, or **Proceed** to switch to agent mode with your comments included as binding notes. Draft comments survive session switches and re-anchor when the plan reloads.

### Editor language features

When you edit a file, the daemon starts a language server for that language in the workspace. The editor provides diagnostics, hover info, completions, signature help, formatting (**Shift+Alt+F**, full document or selection), symbol rename (**F2**), go to definition (**F12** or **Cmd+Click**), declaration, type definition, implementation, and find references (**Shift+F12**). Find references searches across unopened workspace files and opens a results panel so you can jump straight to any match. Rename updates open buffers and opens any other affected workspace files as dirty tabs so you can review and save them (asking for confirmation first when a rename touches more than 10 files). This works on local folders, SSH hosts, and brain-remote hosts. The server runs where the workspace lives, so it has to be installed there.

| Language | Server | Install |
| --- | --- | --- |
| Go | `gopls` | `go install golang.org/x/tools/gopls@latest` |
| Python | `pyright-langserver` | `npm install -g pyright` |
| TypeScript, JavaScript | `typescript-language-server` | `npm install -g typescript-language-server typescript` |
| Rust | `rust-analyzer` | rustup or your package manager |
| C, C++ | `clangd` | your package manager |
| Java | `jdtls` | eclipse.jdt.ls |
| Kotlin | `kotlin-language-server` | your package manager |
| PHP | `intelephense` | `npm install -g intelephense` |
| Ruby | `solargraph` | `gem install solargraph` |
| Shell | `bash-language-server` | `npm install -g bash-language-server` |

If a server is missing, the editor shows its install command and keeps working without language features. At most 3 servers run at once across the daemon. A server stops 5 minutes after you close its last file, and all of them stop when the app disconnects. The daemon validates every URI in a rename `WorkspaceEdit` response against the workspace root (refusing out-of-root paths and file create/rename/delete operations) and still refuses any unsolicited `workspace/applyEdit` a server tries to push on its own.

Language servers can run project code (for example, `rust-analyzer` runs build scripts and proc macros), so only open projects you trust. The daemon does not pass editor-supplied `initializationOptions` to the server, so the editor cannot change which commands a server runs. Language features are on by default. To turn them off everywhere, set `"sagittarius": {"editorLsp": {"enabled": false}}` in `~/.sagittarius/settings.json`. To turn them off for one project, put the same setting in that project's `.sagittarius/settings.json`.

### Unsaved changes and hot exit

When `files.hotExit` is `onExit` (the default), quitting the desktop app saves any unsaved editor buffers (including untitled buffers) to disk and exits without prompting. The next time you open that workspace, those tabs reopen with your edits still in place. If you set `files.hotExit` to `off`, quitting prompts before discarding dirty tabs.

You can also create **untitled buffers** without picking a file path up front: press **Cmd+Alt+N**, click **+** in the editor tab bar, or choose **File -> New Untitled File**. Saving an untitled buffer (**Cmd+S**) opens a **Save As** modal that writes and promotes it to a workspace file.

Desktop backups live locally under `~/.sagittarius/desktop-backups/` (`0700` directory, `0600` files) and are stored in plaintext, matching VS Code's hot-exit behavior. They never leave your desktop machine, even for SSH or brain-remote workspaces. Saving or discarding a tab deletes its backup right away. Abandoned backups expire after 7 days, and storage is capped at 4 MiB per buffer and 128 MiB across all workspaces.

When `files.hotExit` is `onExit`, the desktop app also saves unsent chat composer text and queued follow-up prompts per session under `~/.sagittarius/composer-drafts/` (up to 4 MiB and 128 queued items, 7-day expiry) and restores them on launch. Temporary chats never write composer drafts to disk. In the TUI, `files.hotExit: "onExit"` likewise persists unsent composer drafts and collapsed paste buffers under `~/.sagittarius/tui-drafts/`.

When a backup restores, the editor checks the file's base hash against what is on disk now:

- If the file changed while the app was closed, a banner warns about the conflict so you can inspect the diff, overwrite, or discard your draft.
- If the file was deleted while the app was closed, a banner lets you recreate it with your draft or discard the buffer.
- If the workspace host is offline, the draft stays open and read-only until the host reconnects.

### Autosave

Autosave is off by default (`files.autoSave: "off"`). You can enable it globally or per project with one of three modes:

- `afterDelay`: saves dirty buffers after a quiet period controlled by `files.autoSaveDelay` (`1000` to `60000` ms, default `1000`).
- `onFocusChange`: saves when focus leaves the editor.
- `onWindowChange`: saves when the desktop window loses focus.

While an agent turn is running in the workspace, autosave defers writes until the turn finishes so it does not race with agent edits. Every autosave still sends the file's `ifHash`, so an external modification stops the write and shows the conflict banner instead of overwriting disk.

### Copying between projects

You can copy or cut files and folders in one workspace's Files tree and paste them into another workspace, including between local folders, SSH hosts, and brain-remote workspaces. Right-click a folder in the destination tree and choose **Paste from \<project\>** (or press **Cmd+V** when the tree has focus).

For local-to-local transfers and transfers between two workspaces on the same brain-remote host, the daemon handles the copy directly via `fs/copyAcross` without bouncing file bytes through the desktop bridge. SSH and cross-daemon transfers fall back transparently to streaming chunks through the bridge. Both paths cap operations at 20,000 entries and 4 GiB, ask for confirmation above 500 MiB, and skip symlinks instead of following them across workspaces. In cut mode, each copied file is verified by SHA-256 on the destination before the source item is moved to its project's `.sagittarius/trash`. Undo stacks are recorded on both workspaces so **Cmd+Z** reverses the paste on the destination or restores the moved source.

### Split editors and minimap

The editor area supports N-group binary split-tree grids (up to 9 groups) with both horizontal and vertical splits. Split the active editor right with **Cmd+\\** (**View -> Split Editor Right**) or down with **Cmd+Shift+\\** (**View -> Split Editor Down**). Switch focus with **Cmd+1** through **Cmd+9**, drag tabs across dividers, use a tab's context menu to move it to another group, or clean up layouts with **View -> Close Editor Group** and **View -> Join All Editor Groups**. When the editor area narrows or switches to drawer mode, split groups collapse without losing your open tabs and restore when space returns.

Opening the same file in both groups shares one underlying document, so edits, dirty state, saves, and external reload banners stay in sync across both views while undo/redo routes through the focused editor.

A custom canvas minimap sits on the right edge of each editor. Control it with the global `editor.minimap` setting: `auto` (the default, shown when the editor is wide enough), `always`, or `never`.

### Keyboard shortcuts

"Cmd" means Cmd on macOS and Ctrl on Linux and Windows. Keys written as Ctrl are the literal Ctrl key everywhere, matching the TUI.

| Keys | Action |
| --- | --- |
| Cmd+K | Command palette |
| Cmd+N | New chat |
| Cmd+Shift+N | New temporary chat (deleted when closed) |
| Cmd+O | Open project (a remote folder picker when an SSH host filter is selected) |
| Cmd+Shift+O | Open a project on an SSH host |
| Cmd+Alt+N | New untitled file in the active editor group |
| Cmd+Shift+R | Resume a saved session |
| Cmd+P | Quick Open workspace file by fuzzy name |
| Cmd+Alt+B | Show or collapse the right panel |
| Cmd+Shift+E | Open the right panel and focus the Files tree |
| Cmd+Shift+G | Open the right panel and focus the Changes review tab (`j`/`k` hunks, `a` accept, `r` reject) |
| Ctrl+` | Toggle focus into the integrated Terminal tab (or back to the chat composer) |
| Ctrl+Shift+` | Spawn a new shell in the active workspace's Terminal tab |
| Cmd+F (macOS) / Ctrl+Shift+F | Find in scrollback when the integrated Terminal has focus |
| Cmd+S | Save the active file tab (opens Save As for untitled buffers) |
| Cmd+\ | Split the active editor right |
| Cmd+Shift+\ | Split the active editor down |
| Cmd+1 to Cmd+9 | Focus editor group 1 through 9 |
| F12 / Cmd+Click | Go to definition (LSP) |
| Shift+F12 | Find references across the workspace (LSP) |
| F2 | Rename symbol across the workspace (LSP) |
| Shift+Alt+F | Format document or selection (LSP) |
| Cmd+W | Close the active right-panel tab when the right panel has focus |
| Cmd+Z / Cmd+Shift+Z | Undo or redo in the focused editor or file tree (Ctrl+Y also redoes on Linux/Windows) |
| Cmd+Alt+R (macOS) / Shift+Alt+R | Reveal selected file in Finder or File Explorer (local workspaces) |
| Cmd+Alt+C (macOS) / Shift+Alt+C | Copy absolute path of selected tree item (`Cmd+Alt+Shift+C` copies relative path on macOS) |
| Ctrl+- / Ctrl+Shift+- (macOS) / Alt+Left / Alt+Right | Back or forward in right-panel tab history |
| Cmd+, | Settings |
| Alt+1 to Alt+4 | Switch to agent, plan, ask, or debug mode |
| Ctrl+Shift+M | Next mode |
| Ctrl+/ | Next model in your curated list |
| Ctrl+Shift+/ | Previous model (Ctrl+Shift+P also works on macOS) |
| Alt+R | Cycle reasoning effort |
| Alt+Y | Toggle YOLO |
| Alt+T | Switch between the default and greyscale themes |
| Ctrl+T | Show or hide thinking |
| Ctrl+B | Background tasks |
| Ctrl+Shift+D | Save the last provider request to a JSON file (`/chat debug`) |
| Cmd+Enter | Proceed with the pending plan when the composer is empty (saves the active comment when typing in the plan pane) |
| C | Comment on the hovered, focused, or selected section inside the plan document pane |
| Esc | Cancel a plan comment draft, close the document pane, or stop the running turn |

Mode and model keys do nothing while a turn is running, same as the TUI. A few TUI keys differ on purpose:

- Shift+Tab moves keyboard focus as usual. Use Ctrl+Shift+M to cycle modes.
- Ctrl+Shift+P opens Providers on Linux and Windows, so previous model is Ctrl+Shift+/ there.
- On macOS, Ctrl+B inside a text box moves the cursor back one character. Click outside the composer first, or use the BG pill.
- In a raw-mode shell pane, keys go to the shell, so Ctrl+B reaches tmux.

## macOS

Install the signed and Apple-notarized macOS app (`arm64`, macOS 13+) via Homebrew or download the `.dmg` from [GitHub Releases](https://github.com/undeadindustries/sagittarius/releases/latest):

```bash
brew install --cask undeadindustries/tap/sagittarius
```

To build the bundle from source instead:

```bash
make desktop-app
open bin/Sagittarius.app
```

The bundle carries its own copy of the CLI at `Contents/Helpers/sagittarius`, so the app always starts a daemon from the same build. Local `make desktop-app` builds are ad-hoc signed by default (pass `CODESIGN_IDENTITY` to use a persistent certificate).

### macOS Screen Recording and local signing

macOS ties Screen Recording grants to the code-signing requirement of `com.undeadindustries.sagittarius`. Because ad-hoc builds (`codesign --sign -`) bind to a per-build `cdhash`, replacing `Sagittarius.app` with a new ad-hoc build invalidates the existing grant even when the toggle in System Settings stays on.

- Reset a stale Screen Recording entry after replacing an ad-hoc build:
  ```bash
  tccutil reset ScreenCapture com.undeadindustries.sagittarius
  ```
- Avoid keeping two copies of `Sagittarius.app` (for example both `bin/Sagittarius.app` and `/Applications/Sagittarius.app`) registered in LaunchServices when granting Screen Recording.
- To keep TCC permissions across local rebuilds, create a self-signed Code Signing certificate in Keychain Access and pass it at build time:
  ```bash
  make desktop-app CODESIGN_IDENTITY="Sagittarius Local Dev"
  ```

## Linux

Each release has a `.deb` and a `.tar.gz` for amd64 and arm64. Both need GTK 4 and WebKitGTK 6 (Ubuntu 24.04, Debian 13, Fedora 40 or newer).

```bash
sudo apt install ./sagittarius_<version>_amd64.deb
```

The `.deb` installs `/usr/bin/sagittarius`, `/usr/bin/sagittarius-desktop`, a menu entry, and icons. The tarball has the same `bin/` and `share/` layout under one top-level folder. Extract it into a prefix you own:

```bash
mkdir -p ~/.local
tar -xzf sagittarius-desktop-<version>-linux-amd64.tar.gz -C ~/.local --strip-components=1
```

The desktop app looks for the CLI next to its own binary first, then on `PATH`, then in `/usr/bin`, `/usr/local/bin`, `~/.local/bin`, and `~/.sagittarius/bin`. Menu launchers get a minimal `PATH`, which is why the fixed list exists.

### Blank or black window

WebKitGTK's GPU path breaks on some drivers. Wails already turns off the DMA-BUF renderer when it sees NVIDIA's proprietary driver, which covers the common case. For anything else (VMs, remote X, older Mesa), set `SAGITTARIUS_LINUX_GPU`:

| Value | Effect |
| --- | --- |
| unset | Wails decides (the default) |
| `always` | Force hardware acceleration |
| `ondemand` | Accelerate only when a page asks for it |
| `never` | Software rendering only |

```bash
SAGITTARIUS_LINUX_GPU=never sagittarius-desktop
```

An unknown value is reported as an error at startup rather than ignored.

### Building on Linux

You need cgo, Node.js, and the GTK 4 / WebKitGTK 6 development packages:

```bash
sudo apt install libgtk-4-dev libwebkitgtk-6.0-dev
make build desktop-build
make desktop-linux-dist      # writes dist/linux/*.deb and *.tar.gz
```

Older distributions without WebKitGTK 6 can build against GTK 3 and WebKit2GTK 4.1 instead:

```bash
sudo apt install libgtk-3-dev libwebkit2gtk-4.1-dev
make desktop-build DESKTOP_TAGS=gtk3
```

The release packages declare the GTK 4 dependencies, so a GTK 3 build is for local use.

## Windows

Each release has `sagittarius-desktop_<version>_windows_amd64.zip` and an arm64 equivalent. Each zip holds `sagittarius-desktop.exe` and `sagittarius.exe`. Unzip both into the same folder, for example `%LOCALAPPDATA%\Programs\Sagittarius`. The app finds the CLI next to itself, then on `PATH`, then in `%LOCALAPPDATA%\Programs\Sagittarius` and `%ProgramFiles%\Sagittarius`.

Windows 10 version 1803 or later is required for the AF_UNIX socket the daemon listens on. The binaries are not code-signed, so SmartScreen warns on first run.

### Daemon on Windows

The daemon socket lives at `%LOCALAPPDATA%\Sagittarius\run\daemon.sock`. Its directory gets an owner-only ACL, and the daemon checks every connecting process's user SID against its own before it reads a byte.

`sagittarius daemon install` writes `sagittarius-daemon.cmd` to your Startup folder (`%APPDATA%\Microsoft\Windows\Start Menu\Programs\Startup`). It starts the daemon in a minimised console window at sign-in. No administrator rights or Windows service are involved. `sagittarius daemon uninstall` removes the script.

### Shell commands on Windows

When the workspace host is Windows, the shell tool runs commands in PowerShell instead of bash: `pwsh` if it is on `PATH`, otherwise the built-in Windows PowerShell 5.1. Commands run in a ConPTY pseudo-terminal, and cancelling a command kills its whole process tree.

Each command is passed with `-EncodedCommand`, which sidesteps PowerShell's command-line quoting rules. The catch is length: Windows caps a command line at 32,767 characters, and base64 UTF-16 makes a command about 2.7 times longer, so a single command over roughly 12,000 characters is rejected. The agent is told to write a `.ps1` script for anything longer.

A Windows client opening a Linux workspace with `--ssh` still uses bash, because the shell follows the host that runs the command, not the client.

### Path safety on Windows hosts

On a Windows host, file tools refuse paths that Windows would quietly reinterpret: alternate data streams (`notes.txt:hidden`), device names in any folder or with any extension (`out\nul.txt`, `COM1.log`), and the `\\?\` and `\\.\` prefixes. Protected paths such as `.git\hooks` and `.sagittarius\snapshots` are matched without regard to case, trailing dots, or stream suffixes, so `.GIT.\Hooks` is still blocked.

## Known gaps

- **Windows icon:** the `.exe` has no embedded icon resource yet, so Explorer shows the generic one. The window and tray icons are correct.
- **8.3 short names:** protected-path matching does not expand short names such as `SAGITT~1`.
- **PowerShell 5.1:** `&&` and `||` do not exist before PowerShell 7. Install `pwsh` for the most predictable results.
- **Packages:** there is no Flatpak, Snap, or WinGet package yet.
- **Signing:** none of the desktop binaries are signed by a publisher certificate.
