# Desktop app

The desktop app is a window around the same per-user daemon the TUI attaches to. It has no agent of its own. On first launch it finds the `sagittarius` CLI, starts `sagittarius daemon` if one is not already running, and talks to it over Protocol v2. Close the window and your sessions keep running in the daemon.

It runs on macOS, Linux, and Windows.

## macOS

Build the bundle from source:

```bash
make desktop-app
open bin/Sagittarius.app
```

The bundle carries its own copy of the CLI at `Contents/Helpers/sagittarius`, so the app always starts a daemon from the same build. The app is ad-hoc signed, not notarized.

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
