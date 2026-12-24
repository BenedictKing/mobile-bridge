<p align="center">
  <img src="site/assets/icon.png" alt="Mobile / Bridge" width="112" height="112">
</p>

# Mobile / Bridge

[简体中文](README.md) · [English](README_EN.md)

**[Product tour and walkthrough ↗](https://BenedictKing.github.io/mobile-bridge/?lang=en)** · **[Get the gateway](https://github.com/BenedictKing/mobile-bridge/releases)**

Continue **existing chats in the desktop Codex App** from your phone browser, or create an empty chat in a saved project or a custom local directory. Beyond Codex, Kimi, Claude Code, MiniMax, DeepSeek, ZCode, OpenCode and WorkBuddy join through the ACP runtime, with team orchestration, account pools and session migration on top — see [Multiple agents](#multiple-agents-source-runs).

The phone and desktop use the same chat. Read replies, send messages, choose models and Skills, and respond to pending confirmations. Local tasks continue on the original computer. Each chat keeps its model provider and authentication settings. Codex sessions are owned by the Codex App, other ACP agents run as gateway child processes. SSH sessions saved in the desktop app are **read-only** on the phone: list and history only, no sending.

**Your phone does not need to sign in to the same OpenAI account as the desktop.** The gateway has its own username/password login and an explicit passwordless option. Connect over LAN, a temporary HTTPS tunnel, or your own reverse proxy.

> Community project, not affiliated with OpenAI. The gateway runs on macOS, Windows and Linux. Codex sessions are reached through the Codex CLI (Unix) or internal Codex App IPC; other agents join through the ACP runtime. See [verification records](VERIFICATION.md) for what was actually tested. App and agent CLI updates may require compatibility changes.

### Supported agents and ACP runtimes

Built-in support covers **Codex, Kimi, MiniMax mcode, Claude Code, DeepSeek Harness, ZCode, OpenCode and WorkBuddy (CodeBuddy)**; a self-hosted **acp-agent** runtime is auto-discovered once installed with a config file. All eight built-in agents share the chat list, history, sending, approvals, interruption, queues and notifications. Their differences are shown below; the authoritative protocol details remain in the [ARCHITECTURE capability matrix](ARCHITECTURE.md#能力矩阵).

| Agent | Connection | Distinctive capabilities | Important boundary |
| --- | --- | --- | --- |
| Codex | Native App / CLI | Model and effort, native Skills, Plan, native Goal, Fast, editing and native branches | App chats retain their original desktop owner |
| Kimi | ACP | Plan, slash-command Skills, managed Goal, account pool | No steering; one Skill per message |
| MiniMax mcode | ACP | Dynamic model options, Plan, extension steering / Goal, account pool | No Skill picker |
| Claude Code | ACP wrapper | Model and effort, Plan, steering, slash-command Skills, managed Goal | No account pool |
| DeepSeek Harness | ACP wrapper | Model and effort, permissions, Plan, steering, slash-command Skills, managed Goal | No account pool |
| ZCode | ACP wrapper | Dynamic model options, Plan, slash-command Skills, managed Goal, account pool and reset credits | No steering |
| OpenCode | Native CLI ACP | Model variants, Plan, slash-command Skills, managed Goal | No steering / Fast; one Skill per message |
| WorkBuddy (CodeBuddy) | `codebuddy --acp` | New chats, managed Goal, account pool | Some model, Plan and branch capabilities remain unverified |
| Custom acp-agent | `acp-agent` on PATH + user config file, or explicit `ACP_AGENT_BIN` / `ACP_AGENT_REVIEW_BIN` | Separate execution and review members | Roles use separate state directories; not recommended as team leads |

See [Multiple agents](#multiple-agents-source-runs) for installation, sign-in, environment variables, Agent Host and account-pool operations. Integration does not imply native desktop control or identical capabilities; unverified features are not presented as supported.

## Edit, branch and copy messages

- Copy user messages from their action row. Choose **Edit and resend** on the latest user message, or **Edit in new branch** on an older message to keep the original conversation.
- Select text inside a reply to get a **Comment** action that inserts the selection as a quote in the composer, so you can write feedback against that passage without copying it first. Quoting works within one message; the sent message is an ordinary Markdown quote.
- Choose **Branch from here** under a completed answer. The new chat keeps history through that turn and waits for your next message. Chat details link back to the source.
- Copy complete replies as Markdown or copy an individual code block. Long replies load their full text. When clipboard access is unavailable, selectable text supports the system Copy action.
- In-place editing requires the turn to be stopped and generates a new answer. Editing and branching do not undo file changes; both chats share the working directory.
- Branching on Codex uses native runtime forking, which needs turn-specific forking and deferred goal continuation; older versions show an update prompt. ACP agents have no native thread copy, so the gateway synthesizes the branch as a new session on the same agent and working directory whose first message carries the transcript up to the chosen turn. Copying and latest-message editing do not require those fork capabilities. Creating a branch does not send a model request.
- If delivery is uncertain, check the chat list first; repeating the same request does not replay it. If a branch was created but could not connect, the replacement remains an edit draft for that branch.

## Quick start

The gateway is a single Go binary: start it on the computer that runs your agents, then open the address in the phone browser. No Python or Node.js is required to run it. Build from source (requires Go), or download the five-platform gateway binaries (`gateway-<os>-<arch>`) from Releases.

```bash
git clone https://github.com/BenedictKing/mobile-bridge.git
cd mobile-bridge
make build-gateway-package   # produces dist/gateway/codex-mobile-gateway
./dist/gateway/codex-mobile-gateway
```

On macOS with a source checkout, `make start` runs the gateway under launchd (`make stop` to stop, `make status` for status). The gateway accepts `--data-dir`, `--port`, `--codex-home`, `--ipc-path` and `--codex-bin`. If macOS blocks a browser-downloaded binary on first run, verify its SHA-256 and clear the quarantine attribute with `xattr -d com.apple.quarantine <file>`.

1. Open the original **Codex App** on the computer (for other agents, just make sure their CLI is installed and signed in), then start the gateway. The first start creates `config.json` and `首次登录.txt` (username `admin` with a random password) in the data directory (`~/.mobile-bridge` by default; `%USERPROFILE%\.mobile-bridge` on Windows). Older versions kept it in the project's `.local/`; starting with the default directory moves the gateway's own files over automatically and leaves test artifacts behind for you to delete.
2. Connect the phone to the same LAN, open `http://<computer IP>:8787` in the browser, and sign in with the credentials from `首次登录.txt`.
3. Select an existing chat or create a new one in the phone browser. Keep the computer awake and the gateway running; Codex sessions also need the Codex App.

Native shells are optional: the same web workbench runs in any modern browser. [Releases](https://github.com/BenedictKing/mobile-bridge/releases) also ship `mobile-bridge-android-debug.apk` (debug-signed) and an unsigned `mobile-bridge-<version>-iOS-unsigned.ipa` that you must sign with your own Apple account; checksums are in `SHA256SUMS-mobile.txt` on the same release. See [docs/android.md](docs/android.md) and [docs/ios.md](docs/ios.md) for install, LAN discovery and known limits, or build them yourself with `make android-build` / `make build-ios`.

For access outside your LAN, configure a temporary HTTPS tunnel, an own-server connection or a NAS reverse proxy (`cloudflared` must be installed separately). See [Parallel connections](#parallel-connections). For custom deployment or help from an Agent, see the optional [Deployment Agent instructions](#deployment-agent-instructions). The gateway keeps probing Cloudflare tunnel health and rebuilds a connector left half-dead by sleep/wake or a network change; a rebuilt Quick Tunnel gets a new URL and sends an entry-change notification.

### Phone reading and display settings

- Compact chat navigation leaves more room for replies. Tap the title for the full name, project, device and model details.
- Use the arrow beside Model, Notifications and Skill to hide or show the composer and send/stop controls. Drafts are retained; a successful send does not collapse the composer automatically, and a failed send reopens it to show the error.
- Drafts stay in this browser's `localStorage` and include text, caret, work mode and Skills, but never reusable local file handles. They return after reopening the page or rebuilding the same chat timeline. A successful send clears only the unedited draft revision; logging out clears this gateway's drafts. Sign out on shared devices and do not leave sensitive content in drafts indefinitely.
- Open **“··· → Display settings”** to independently toggle **Reasoning summaries** and **Execution activity**. Activity includes commands, tools, file changes and intermediate progress updates. Turn both off to focus on replies; user messages, errors and pending requests remain visible. Older replies without phase metadata are also retained.
- Choose light, dark or system theme, an accent color, text and code sizes, and reading spacing. Settings apply immediately and are saved in the current browser; they also work on desktop browsers.

### Multiple accounts and API connections

The account panel lets you add official accounts and custom APIs or import local configurations; adding, editing and deleting happen on the desktop host, while phones and browsers switch between saved connections. Switching restarts the official Codex desktop app while keeping the Bridge gateway running. The active connection stays first; official accounts show quota and reset credits, while API chats list models from their upstream. See [usage and recovery](docs/account-switching.md).

The account panel can scan the current or a specified Codex data directory and import saved official credentials, API providers and profiles. API forms can fetch the provider's model list for selection, with manual model entry still available.

### Native account limits and usage resets

After starting the updated gateway, **Account and usage** appears in the phone chat list only for native ChatGPT sign-in on this computer. For API keys and custom providers, the phone shows non-clickable “API connection” text; signed-out accounts have a separate status. The page reads this status automatically on entry and retries temporary failures. These are this computer's account limits, independent of the selected SSH chat.

View remaining percentages, reset times and available usage resets. Missing information is shown as unavailable. Using a reset requires the Codex desktop usage-reset permission and confirmation for each operation. Interrupted requests retain their original redemption ID for retry. The local Codex runtime manages account credentials; they are never sent to the phone.

### Login validity and device access

- Web sign-in defaults to **Remember me (7 days)**. It keeps a login cookie, not the plaintext password. Uncheck it to use a browser-session cookie.
- Five consecutive password failures automatically block the source IP. The page shows remaining attempts; counts and blocks survive restarts. Successful authentication resets the count. Counts and blocks are stored in `auth-sessions.json` in the data directory; deleting that file and restarting the gateway clears all logins and blocks.
- Login security notifications (`securityEnabled` in `notifications.json`) are enabled by default and use enabled Bark and ntfy channels. Disabling alerts does not disable blocking.
- Set standard login validity (`auth.sessionHours` in `~/.mobile-bridge/config.json`, default 12) to an integer from 0 to 87600, then restart the gateway. The default is 12 hours; 0 sets no server expiry. A finite deadline starts at login and does not slide with activity.
- Normal gateway restarts preserve unexpired logins. Changing the account, password, login mode or validity invalidates earlier logins on restart. Logout, clearing browser cookies or changing hostnames requires signing in again; browsers may also remove long-unused cookies.
- These are browser logins, not immutable hardware identities. Web pages cannot read phone MAC addresses, and phones may use rotating private MAC addresses. IPs can change, and devices sharing a public IP share its access rules.
- LAN connections use the peer IP. Local HTTPS tunnels are trusted automatically. For NAS or other reverse proxies, configure trusted proxy IPs and have each proxy append or overwrite `X-Forwarded-For`. Headers from untrusted peers are ignored. Missing forwarded addresses are labelled as proxy IPs; blocking a proxy IP affects all its clients.
- `auth-sessions.json` contains private session records (only hashes of bearer tokens) and IP rules. Keep it private and preserve it during updates.

### Parallel connections

Connections are configured in the `connections` array of `~/.mobile-bridge/config.json`; each profile can be named, enabled or disabled. LAN access works independently of these profiles.

| Connection | When to use it | Configuration |
| --- | --- | --- |
| LAN | Phone and computer share a reachable network | Enable LAN access and keep the existing port |
| Temporary Cloudflare HTTPS | No domain or existing public entry | Enable the connection and start; uses the installed cloudflared |
| Fixed Cloudflare tunnel | Private domain, no server | Configure Cloudflare DNS and a public hostname; enter the domain and tunnel token |
| Own server + SSH | You have a Linux public server and domain; the computer is behind NAT or on a campus network | Manually prepare HTTPS and forwarding permissions, then enter a regular SSH account, check sign-in and connect |
| NAS / existing proxy / Docker | The NAS can reach the computer and already has an HTTPS reverse proxy | Enter the fixed HTTPS URL and the computer's HTTP address as reachable from the NAS |

LAN, a temporary Cloudflare tunnel and multiple fixed entries can run together. Only one temporary tunnel is needed per gateway. Profiles targeting the same SSH server need different loopback ports. Different SSH aliases pointing to the same server can still conflict; choose their ports accordingly.

All entries reach the same gateway and share the same gateway login. The username `your-user` and URL `https://codex.example.com` are configuration examples, not a live demo site. Replace them with your own settings.

#### Private domain without a server

Choose **Fixed domain · Cloudflare Tunnel**. Use Cloudflare DNS for the domain (keep your registrar), create a tunnel, and publish a hostname such as `codex.example.com` pointing to `http://localhost:8787`. Save the hostname and tunnel token in the configuration, then start the gateway. The token runs the existing tunnel; it does not create DNS records. No public server or inbound computer port is needed. Use a dedicated hostname, not a `/codex/` path. Keep the computer, Codex App and gateway online.

See the [complete fixed-domain walkthrough (Chinese)](docs/fixed-domain.md); it covers nameservers, the tunnel token, the hostname route and verification over phone mobile data.

#### Own server

```text
Phone → server HTTPS → server loopback port → SSH → computer gateway → original Codex App
```

The computer initiates SSH, so the server does not need direct access to the computer's private IP. SSH forwarding starts/stops with the gateway and retries after disconnection. New profiles support password, private key with optional passphrase, SSH agent, and existing SSH configuration. Confirm the host fingerprint when saving; changed keys are rejected. Legacy OpenSSH aliases remain supported. Passwords and tunnel tokens are never written to ordinary configuration files.

The server must allow remote forwarding and keep the listening socket on loopback (`GatewayPorts no` or `clientspecified`, not `yes`). For the generated Caddy configuration, DNS must point to the server and public TCP 80/443 must be reachable and free. Caddy obtains and renews certificates. Its generated Docker service uses host networking on Linux Docker Engine, on the same host as SSH; it is not a Mac/Windows Docker Desktop deployment.

Everyday SSH forwarding can use a regular user such as `your-user`, without root or sudo. Follow the [server SSH walkthrough (Chinese)](docs/server-ssh.md): manually prepare DNS, HTTPS and forwarding permissions; save the settings and check SSH sign-in; start the connection, then verify over phone mobile data.

Server software installation, firewall rules and SSH permissions must be configured manually by you or your administrator. The gateway does not accept sudo passwords or run remote installation commands. Preserve existing sites and use their reverse proxy. SSH sign-in success does not verify forwarding or public HTTPS access. Any administrative commands must be run by the user.

If an existing proxy already owns 80/443, keep it. Use the upstream printed in the deployment instructions and preserve the public Host header instead of starting another Caddy instance.

#### NAS and Docker

Docker hosts the access entry. The original computer still needs to stay awake with Codex App and the gateway running. If the NAS already has an HTTPS proxy that can reach the computer, direct forwarding is usually enough. The optional Nginx container is an HTTP intermediary behind the NAS's existing HTTPS termination.

A domain alone does not make separate private networks reachable. A home NAS cannot directly reach an isolated campus computer; use a working VPN route or the own-server SSH option. See [NAS deployment instructions](deploy/nas/README.md).

#### Verification

Verify that the HTTPS endpoint returns the identity of this exact running gateway. It checks from the computer only: also disable phone Wi-Fi and test login and chat over mobile data.

With the notification click URL empty, notifications prefer the first enabled fixed URL, then another HTTPS entry, then LAN. Set `clickBase` in `notifications.json` for a specific entry. Domain/server costs are determined by the services you choose; this project does not purchase or provision resources.

### Choose which adapters allow access

The gateway listens on `127.0.0.1` and all non-link-local IPv4 addresses by default. To exclude WSL, VMware or other virtual adapters, set `lanAddresses` in the data directory's `desktop.json` to the IPv4 addresses to listen on (stop the gateway first; restart to apply). Selections bind to current IPs, so re-edit after a DHCP address change. `lan: false` listens on `127.0.0.1` only; `localAccess: false` disables the loopback listener. Turning off LAN does not disable configured external entries.

### What are “Additional HTTPS addresses”?

This is the gateway's **address allowlist**. Add a URL only when its HTTPS reverse proxy or tunnel is already configured elsewhere and you need another domain to reach the gateway. Enter one origin per line, such as `https://codex.example.com`, without a path.

Adding a URL does **not** create a tunnel, configure DNS or obtain a certificate. The proxy must reach the gateway and preserve the public Host header. Leave this empty when using only LAN or temporary Cloudflare.

### Chinese and English UI

The phone website has a **Language / 语言** selector at the top and remembers its choice. Switching language does not restart the gateway or translate chat content, commands, model/Skill descriptions, user input or raw logs. Message drafts and pending-confirmation form input are preserved.

### Phone notifications: Bark and ntfy

Notification channels are configured in `notifications.json` in the data directory (read when sending; edits apply without a restart). Main keys: Bark uses `barkEnabled` / `barkServer` (default `https://api.day.app`) / `barkKey`; ntfy uses `enabled` / `server` (default `https://ntfy.sh`) / `topic` / `token`; the click URL and title privacy use `clickBase` / `includeTitle`.

1. **Bark for iPhone:** install Bark and allow notifications. For the address `https://api.day.app/YOUR_KEY` shown on the phone, set `barkServer` to `https://api.day.app` and `barkKey` to `YOUR_KEY` only. Self-hosted servers are supported; register your phone with that server first. See the [Bark guide](https://bark.day.app/#/tutorial).
2. **ntfy for Android:** install ntfy and allow notifications, lock-screen display and background activity. For an initial test, use `https://ntfy.sh`. Set `topic` to a long random name and subscribe to exactly that server and topic on the phone. Public anonymous topics need no token and are created automatically. Anyone who knows such a topic can read and publish; use a long random name and leave chat titles hidden. Consider a protected topic for regular use.
3. Enable the channels you need and save. Either channel or both can receive the same watched-chat notifications; server acceptance alone is not proof of phone delivery.
4. Start the gateway, then open **Settings → Notifications for all chats** on the phone website and choose the request-handling and run-completion defaults. Fresh configurations default to request notifications on and completion notifications off; at least one notification channel must be configured and enabled first.
5. New command, file, permission or question requests trigger a notification. Clicking it opens that chat using the normal web login and confirmation flow.
6. In each chat's **Reminders**, both notification types can independently **follow the global setting, turn on, or turn off**; explicit choices on watched chats survive upgrades. Completion notifications start from the boundary of the first live connection: failed, stopped and already completed historical runs do not trigger it.
7. Saved watches persist with the gateway; each chat's **Reminders** dialog can turn its notifications off. Remote names use the last available title; the device and chat ID remain visible when the name is unavailable.

Watched chats remain monitored after the phone page closes, provided the computer, gateway, original App and relevant SSH connections stay online. Delivery and retries are tracked separately per channel, destination, chat and event, including after restart. Failure in one channel does not affect the other. New channels or destinations do not replay completed history; runs observed in progress on their first live connection and future completions can notify. Existing ntfy configuration and delivery records are preserved. Failed delivery retries with backoff and rechecks whether the request is still pending. Completion retries continue while that chat has the option enabled and stop when it is disabled. Completed history from before the first live connection is not replayed. Strict exactly-once delivery is not guaranteed during network failures.

An explicitly configured notification click URL takes priority over automatic selection. Old notifications retain their old URLs after a temporary domain changes. Self-hosted ntfy needs an APNs upstream for instant iPhone delivery; Android delivery also depends on background/battery permissions. See the official [phone subscription guide](https://docs.ntfy.sh/subscribe/phone/) and [iOS instant notification setup](https://docs.ntfy.sh/config/#ios-instant-notifications).

### Gateway startup and entry notifications

Address notifications are enabled by default (`addressEnabled` in `notifications.json`; `addressName` optionally names the gateway). Enable at least one Bark or ntfy channel, save, then start the gateway and confirm receipt on your phone.

New configurations enable address notifications by default; saved opt-outs survive upgrades. Configure at least one notification channel for delivery. Every gateway start sends the enabled addresses, even when unchanged: LAN, NAS / existing reverse-proxy domains, personal servers once SSH forwarding connects, and temporary HTTPS once ready. Later-ready entries and address changes trigger an update. Disabled interfaces, disabled entries and loopback addresses are excluded. LAN links require the same network; fixed domains require completed deployment.

The switch is independent of chat notifications. Messages use current entries rather than the chat click URL, contain no passwords or login tokens, and retry per channel. Stopping the gateway or disabling the switch stops new sends. Configure and test after enabling before relying on notifications for subsequent restarts.

## Features

| Feature | Details |
| --- | --- |
| Existing App chats | Read history, live replies and tool output |
| New chats | Create an empty chat in a saved local/SSH project or a custom local directory, then hand it to the desktop; creation itself does not call a model |
| Markdown and math | Headings, lists, tables, code and LaTeX math; assets and fonts are served locally |
| Progressive history | Show the latest 20 records first, silently fill to 100, then load 100 more near the top; expand large tool content on demand |
| Original execution | Send, steer, queue; disable queueing per chat, send queued messages now, edit or delete them; stop and respond to supported confirmation cards |
| Jev triage | Adds risk level, reversibility, confidence and a starred suggestion to confirmation cards, and sorts high-risk requests first; can auto-accept low-risk, reversible, high-confidence one-time operations |
| Local and SSH | Local chats execute on their original computer. SSH remote sessions are read-only: the gateway reads their list and history over the desktop App's saved SSH aliases (a read-only helper script fed to a remote `python3`), and every write request is rejected with a hint to use the desktop App |
| Search and archive | Search chats by title, filter archived chats, expand or collapse project groups; the new-chat dialog also pins (up to 20) or hides project entries |
| Session migration | Move a session to another enabled agent from chat details or `/migrate`, with a selectable transcript scope and follow-up instructions; the source session is untouched |
| Chat navigation | One-tap switching between recent activity and expandable project groups; the browser remembers the selected view |
| Team runs | Build a team per project space: a lead splits and dispatches the goal, members run in parallel and a reviewer closes the loop. Run details show stages, dependencies and results, with pause, resume, cancel and amend |
| Commands | Type `/` for commands: `/new [agent]` starts a chat with the current settings (a fresh lead in team mode); `/compress` compacts the current context, native or gateway transcript, and `/compact` hands it to the current agent's own compaction; `/migrate <Agent>` (or the `/Agent` shorthand) migrates the session. Compression and migration accept a scope and follow-up instructions |
| Local notifications | **Settings → Notifications & results** can raise on-device browser/Android notifications for pending requests and finished turns, independently of Bark/ntfy; delivery still depends on the app or browser process staying alive |
| Jump to a message | Open **User messages** in a long chat and tap one to scroll back to that question |
| Model and Skills | Choose model/reasoning effort, toggle Fast for eligible official accounts, or send Skills: Codex reads installed skills from the chat's host (up to 8 per message); Kimi, Claude Code, DeepSeek and ZCode list the skills the agent advertises, minus its own control commands such as model and config, one per message; OpenCode lists every advertised command |
| ACP account pools | Per-agent tabs for Kimi / ZCode / MiniMax / WorkBuddy: add or re-login accounts in the panel (device flow / QR / OAuth), an All tab with detailed cards for every saved account, import the current local login, delete snapshots, view window quotas and switch manually; when a window limit (such as Kimi's 5-hour window) runs out, switch to an available account and resume the interrupted session (ZCode spends a reset card first); can be disabled per agent; Codex is shown read-only |
| Plan and Goal modes | Start a plan, native goal or gateway-managed ACP goal from the composer; implement or revise a completed plan in the browser, with plan version history, line-level diffs, selection quotes and structured annotations |
| Independent authentication | Username/password or explicit passwordless mode |
| Parallel access | LAN, temporary HTTPS and multiple fixed entries |
| File previews | Local chat references inside the working directory, up to 50 MiB per file (APK packages up to 512 MiB with an in-page download entry); tap an image to preview it with pinch/double-tap zoom and panning, open the original or a new tab |
| Bilingual UI | Chinese / English in the phone web UI |

Large history pages also have a byte budget, so a large reply may require multiple pages. Incremental SSE updates changed records on LAN entries without retransmitting the entire chat; entries that cannot carry SSE (such as temporary Cloudflare tunnels) fall back to incremental long polling. Stale cursors after a gateway restart or replaced desktop snapshot trigger a fresh synchronization. Full model context stays on the computer.

## Requirements

- The gateway runs on macOS, Windows 10/11 and Linux; viewing devices only need a modern browser on any OS.
- Codex sessions need the Codex App (new Unix chats can instead run on the gateway's own Codex CLI). Other agents need their CLI installed and signed in — see [Multiple agents](#multiple-agents-source-runs).
- The gateway is a single Go binary: no Python needed to run it; building from source requires Go (`make build-gateway-package`).
- The ACP npm wrappers (Claude/DeepSeek/ZCode) need Node.js 22+.
- Keep the computer awake, network reachable and gateway running. In-flight ACP turns are owned by gateway (or Agent Host) child processes, so stopping the gateway interrupts them.
- For SSH remote sessions: hosts and projects come from the desktop App's saved connections; the gateway reads them through a read-only helper script over `ssh`, never writes to the remote host and has no remote execution owner, so sending, approvals, settings, attachments and rename are refused. Remote model/Skill catalogs are empty. SSH entry profiles (own-server forwarding) are a separate feature and need OpenSSH `ssh` on PATH (`ssh.exe` on Windows).
- Source runs install cloudflared separately.

## Command-line LAN setup (advanced)

These commands run the gateway directly (built from source or a Release binary).

### Windows PowerShell

```powershell
git clone https://github.com/BenedictKing/mobile-bridge.git
cd mobile-bridge
go build -trimpath -ldflags="-s -w" -o dist\gateway\codex-mobile-gateway.exe .\cmd\gateway
.\dist\gateway\codex-mobile-gateway.exe serve --data-dir ".local"
```

You can also double-click `start.cmd` (it runs `dist\gateway\codex-mobile-gateway.exe` and prompts to build when missing). Keep the terminal open. Stop with `Ctrl+C` or `stop.cmd` (runs `codex-mobile-gateway stop` and waits for the gateway to exit).

The gateway reads `%USERPROFILE%\.codex` or `CODEX_HOME` and uses the local `\\.\pipe\codex-ipc` named pipe. Run it as the same Windows user as the App. `--codex-home` changes the data directory, not the pipe name. `--ipc-path` is a local endpoint override, not a way to connect to another computer.

Runtime discovery includes `%LOCALAPPDATA%\OpenAI\Codex\bin`, common installation directories, the current user's MSIX package and PATH. For custom installations:

```powershell
$env:GATEWAY_CODEX_BIN = 'C:\path\to\codex.exe' before serve
```

If Windows Firewall prompts, allow only the network scope you need. Files use UTF-8. Restrict access with Windows directory ACLs; POSIX chmod does not replace them.

### macOS

```sh
git clone https://github.com/BenedictKing/mobile-bridge.git
cd mobile-bridge
make serve          # foreground (builds dist/gateway/codex-mobile-gateway)
```

For an always-on production setup use launchd:

```sh
make dev-cert       # one-time local signing cert (stable TCC identity across rebuilds)
make start          # build, install to ~/.local/bin/, sign, run gateway + ACP Agent Host under launchd
make status         # service state + health probe
make logs           # follow ~/Library/Logs/mobile-bridge-gateway.log
make stop           # stop and unload the gateway and Agent Host
```

Open the printed LAN URL on a phone on the same network, for example `http://192.168.1.10:8787`. The initial username is `admin`; the generated password is in `~/.mobile-bridge/首次登录.txt`. Select a chat and wait for **Connected** before sending.

By default the gateway listens on `127.0.0.1` plus every non-link-local address of each active interface. There is no `--lan` flag: the listen scope comes from `lan` (`false` = `127.0.0.1` only), `lanAddresses` (listen only on these) and `localAccess` (`false` = no loopback) in the data directory's `desktop.json`. `serve` accepts only `--data-dir`, `--port`, `--codex-home`, `--ipc-path` and `--codex-bin`; any other flag exits with an error. `make serve` installs no system service; only `make start` registers launchd jobs. Normal gateway restarts preserve unexpired logins. If a chat shows saved history only, open it in the desktop Codex App and reconnect on the phone; the gateway does not create a replacement execution owner for an unloaded chat.

### Multiple agents (source runs)

The default `auto` probes for locally installed agents (Codex is always enabled; Kimi Code CLI, MiniMax mcode, Claude Code, DeepSeek Harness dsh, ZCode, OpenCode and WorkBuddy codebuddy are enabled when a local install is detected — a wrapper npm could merely install does not count). You can also declare them explicitly with the `GATEWAY_AGENTS` environment variable, comma-separated:

```sh
GATEWAY_AGENTS=codex,kimi,mcode,claude,dsh,zcode,opencode,workbuddy make serve
```

The corresponding CLI (`kimi` / `mcode` / `npm`; Claude is reached through the `@agentclientprotocol/claude-agent-acp` wrapper, overridable via the `CLAUDE_ACP_BIN` environment variable; DeepSeek through the `@openma/deepseek-harness-acp` wrapper, overridable via `DSH_ACP_BIN`; ZCode through the `zcode-acp-server` wrapper, overridable via `ZCODE_ACP_BIN`, credentials read from `~/.zcode`, Node.js 22+ required; OpenCode ships ACP natively and is reached through its `opencode acp` subcommand, overridable via `OPENCODE_BIN`, sign in first with `opencode auth login`; WorkBuddy through `codebuddy --acp`, overridable via `CODEBUDDY_BIN`) must be installed on PATH and signed in (for dsh use `dsh-acp login` or the `DEEPSEEK_API_KEY` environment variable; for ZCode and WorkBuddy sign in via the desktop app or CLI). The gateway spawns these agents as child processes; the phone chat list labels each session with its agent, and listing, history, sending, approvals, interrupt, queueing and notifications behave the same across agents. Unsupported capabilities (goals, steer, skills, Fast mode, …) are hidden per agent; see the capability matrix in the "多 Agent 适配" section of `ARCHITECTURE.md`. When creating a chat, the agent and the project are picked independently; projects pointing at the same directory are deduplicated across agents, and a local project directory known to one agent can be handed to another agent for the new session.

**ACP wrapper versions**: when the Claude, DeepSeek or ZCode npm wrapper is not on PATH, the gateway installs it under `~/.local/share/mobile-bridge/acp/`, at the version set in `acp-versions.json` in the data directory (created on first start with every agent on `latest`), e.g. `{"agents": {"claude": "latest", "dsh": "0.5.2", "zcode": "manual"}}`. `latest` (or any npm dist-tag) is resolved and upgraded to on every gateway start; an exact version pins it, downgrading if needed; `manual` never updates and only installs a missing wrapper. Restart the gateway after editing. Each install is checked for its native binary package (such as the ~340MB Claude executable): a new version without it counts as a failed install, and an existing install without it is reinstalled on the next gateway start, at the same version under `manual`. A failed check or install keeps the previous version running; the reason goes to the gateway log, the model dialog shows the wrapper version and the error, and opening a chat with that agent shows it once. Wrappers found through `CLAUDE_ACP_BIN`-style variables or on PATH are yours to maintain and ignore this file.

**Switching models**: the list comes from the agent's own model option, and the dialog preselects the option the agent currently uses (Claude lists aliases such as Default and Opus while the chat header shows the concrete model ID). Claude also accepts full model IDs outside the list: pick "Custom model…" and enter e.g. `claude-opus-5-5`; the wrapper resolves it or the gateway reports that the agent did not accept it. Other ACP agents only offer their listed models.

Kimi, ZCode, MiniMax and WorkBuddy also have account pools. The web account dialog opens on **All**: one detailed card per saved account (every usage window, reset time and last update), grouped into current, other saved and needs sign-in, at most two columns on desktop and one on phones. Cards switch or re-login in place; removing a saved account sits behind `⋯`. Adding, importing and refreshing happen in the agent's own tab, so the tab decides which agent you act on, with no extra picker:

- **Add account / re-login** inside the panel (device flow for Kimi/MiniMax, QR for WorkBuddy, web OAuth for ZCode); zcode-switcher is no longer required.
- **Import current login** reads the local CLI's signed-in state: new accounts are imported, existing ones get refreshed credentials. A WorkBuddy desktop slot in encrypted-envelope state prompts a QR re-login to obtain plaintext credentials.
- **Delete** removes only the pooled snapshot, never the local login.
- **Display name**: open `⋯` on an account card and choose *Set display name* to give an account a name you recognize (for example “Signed up on Xiaomi 14”). The card title shows the remark while the provider's own name stays in the subtitle; switch and delete confirmations and auto-switch notifications use it too. It is stored only in the gateway's pool, never changes the provider-side nickname, and survives re-logins and credential refreshes.
- **Quotas**: the active account is polled every 5 minutes (`GATEWAY_POOL_POLL_SECONDS`). Backup accounts refresh hourly while idle (`GATEWAY_POOL_POLL_ALL_SECONDS`) and tighten to as fast as 5 minutes once their quota is seen draining; backups of one agent are refreshed one at a time, at least 30 seconds apart. Negative values disable either.
- **Auto-switch**: when a window limit runs out, the gateway switches to an available pooled account and resumes the interrupted session (can be disabled per agent). ZCode first redeems a reset card if one is available and only switches when none is; when the weekly quota of a V2/V3 plan is used up it switches without redeeming a card. When a ZCode account has used 50% of its 5-hour quota and holds no 5-hour reset card, the gateway asks the official server for one during off-peak hours (outside Mon–Fri 14:00–18:00 China Standard Time); the server decides whether to grant it. Asks follow usage: again only after another 5 percentage points are used and 5 minutes have passed, at most hourly while usage stands still, and hourly for the rest of the day once two new cards have been seen. Auxiliary quotas (such as ZCode MCP usage) are ignored. Kimi refreshes the token before switching and refuses dead credential chains, marking them for re-login.

Codex accounts are shown read-only; switching them still uses the existing account panel. The old "Import from zcode-switcher" button is gone; `/api/pool/{kind}/import` remains for scripts (source directory from `GATEWAY_ZCAS_DIR`).

Note: Kimi/MiniMax/Claude/DeepSeek/ZCode/OpenCode/WorkBuddy runs execute inside the gateway process by default, so stopping the gateway interrupts their in-flight turns for good (history is preserved). After a gateway restart, sessions with notification watches re-attach automatically in the background; unwatched sessions reconnect when you open the chat. Codex runs are owned by the Codex App and survive gateway restarts.

**Agent Host (optional, macOS):** `make start` also runs a standalone ACP Agent Host under launchd (Kimi by default; use `ACP_HOST_KIND=<kind> make start-agent-host` for another agent), reached over a Unix socket (`GATEWAY_ACP_HOST_SOCKETS`). The Host owns the agent child processes, so gateway restarts or crashes no longer interrupt in-flight turns, and its stable signing identity keeps macOS folder permissions across gateway rebuilds. Agents without a Host are still spawned inside the gateway; both modes can be mixed. See `ARCHITECTURE.md`.

The chat details dialog can migrate the current session to another enabled agent: a new session is created on the same directory, with the title and a transcript of recent messages injected as its first message; the source session stays unchanged. If a local source directory is missing from the target agent, the gateway creates the target session directly from that directory. A remote source directory cannot be created on the local target, so choose an explicit target project.

Without an environment variable the gateway probes installed agents (`auto`). To restrict the set, set `GATEWAY_AGENTS` (or legacy `MOBILE_BRIDGE_AGENTS`; the former wins) before starting it, e.g. `GATEWAY_AGENTS=codex,kimi make serve`. The gateway has no `--agents` flag.

## Temporary HTTPS and existing proxies

The Quick Tunnel starts automatically when the gateway detects `cloudflared`: put `cloudflared.exe` under `.local\bin\cloudflared.exe` or on PATH on Windows; install the Homebrew `cloudflared` on macOS. If a running gateway's tunnel fails, LAN access remains available; see the gateway logs for the Cloudflare section.

**Source / CLI:** Install cloudflared from the [official download instructions](https://developers.cloudflare.com/cloudflare-one/connections/connect-networks/downloads/). Then, using the same configuration and port as your existing gateway:

```sh
enable the tunnel connection in `~/.mobile-bridge/config.json`, then `make serve`
```

On Windows, put `cloudflared.exe` in `.local\bin\` or PATH. Quick Tunnel URLs are temporary, require no purchased domain and may change after restart. The computer must be able to make outbound connections to the tunnel service. The initial tunnel handshake runs in the background so LAN access can become ready independently.

For an already configured HTTPS reverse proxy:

```sh
add the origin to `~/.mobile-bridge/config.json`'s `origins` array, then `make serve`
```

Preserve the external Host header, Origin, cookies and CSRF header; disable proxy caching/buffering and allow long requests. Use a dedicated hostname root, not `/codex/`. The proxy must reach the computer. TLS termination and DNS are configured on your own infrastructure. The App's profile export is the guided route for own-server SSH and NAS deployments.

## Phone operations

- **New chat:** choose a saved desktop project, or choose **Custom project directory…** and enter the absolute path of an existing directory on the computer, then add a name. Custom directories are local-only and the server verifies that the path exists and is a directory; SSH creation still uses a saved project. Creation stores an empty chat through the selected runtime without calling a model: on Unix the gateway's own Codex CLI executes new chats by default and does not open the desktop App, while Windows uses the desktop path. Viewing history starts no task; the execution owner is attached when you send or reconnect. Saved request IDs prevent blind duplicate creation after an uncertain result. For a local Git project, check **Run in a new worktree** to create the chat in an isolated worktree under `<project>/.agents/worktrees/` with a new branch: `fresh` bases on the latest remote default branch, `head` on the current local HEAD (including unpushed commits).
- **Model/Skills:** settings follow the current chat's host and project. Custom model availability depends on the provider. Changing a model does not change authentication or permission policy. For DeepSeek Harness chats, the **Permissions** button opens the permission presets advertised by the agent; saving writes the preset to this chat. Other agents hide the button because their generic modes may be collaboration modes instead. Choose **Skill**, or type `/` at the start of a message line and pick from the filtered suggestions with the arrow keys, Enter / Tab, or touch. Codex chats accept up to eight Skills sent as native skill input with the next message; Kimi and other ACP chats list the skills the agent advertises, one per message, which the gateway sends as a slash command. Selecting a suggestion removes its `/query` text from the composer, and sending clears the selection.
- **Fast mode:** the model panel shows a toggle when the chat's host uses official ChatGPT login and its model and workspace allow Fast. Toggle it and select **Apply to this chat**; changes take effect from the next turn. Turning it off explicitly selects standard speed. The panel reads desktop settings and retains them after a refresh. Leaving the toggle untouched preserves the existing speed tier, including when changing model or reasoning effort. API/custom providers and unsupported models hide it, and read-only SSH sessions show no model catalog or Fast toggle at all. Fast uses more allowance; see the [official speed guide](https://learn.chatgpt.com/docs/agent-configuration/speed).
- **Long model names:** the toolbar truncates the name while keeping reasoning effort visible. Open the model panel to read the full ID, or hover over the button on a computer.
- **Work mode:** choose Default, Plan or Goal between the send-type selector and Send. Plan mode discusses the task first; its completion card lets you view the plan, implement it in Default mode, or send requested changes in Plan mode. Entering revision feedback emphasizes further planning and disables immediate implementation, so feedback cannot be silently ignored.
- **Goal mode:** enter an objective of up to 4,000 characters after the current turn ends. Codex uses its desktop-native Goal API; MiniMax/mcode uses its extension RPC. For other local ACP agents, the gateway persists the goal and asks Jev to assess each settled turn. It automatically sends another prompt only when Jev clearly says the objective is incomplete and safe to continue with at least 80% confidence. The goal and a recent output summary are sent to the configured Jev service. Without Jev, the first turn runs and then waits for manual review. Automatic continuation is limited to five steps.
- **Goal panel:** use × to hide it while the goal keeps running. Select **Goal progress** beside Send to restore it; narrow screens use a target icon. The same goal stays hidden after refreshing the current browser tab, and new goals are shown automatically.
- **Attachments:** select the paperclip to the left of the send-type selector to add multiple files or images. Up to 10 files per message, 1 byte–20 MiB each and 100 MiB total. Uploads can be removed from the draft or retried individually; drafts stay with their chat and host. Send, queue and steer retain attachments, including after a failed send. Default messages can contain attachments without text. PNG, JPEG, GIF and WebP use native image inputs; other files supply original file paths, subject to model/tool capabilities and chat permissions. Read-only SSH sessions have no attachment upload. Uploading does not start a model turn.
- **Artifact paths:** tick **Settings → Result visibility → Ask the agent to list artifact paths** to append a convention to messages sent from the phone, asking the agent to end its reply with Markdown links to the files it created or changed so they stay previewable and downloadable on the phone. ACP agents only.
- **Chat indicators:** green means running, blue means completed and unread, amber means failed or stopped. Entering the chat clears its completion marker; a running marker stays. A previously running chat with unavailable live state turns gray. Disable markers under **Display settings → Chat list**. Preferences and read state are stored in this browser. Existing completed history is not marked unread on first use; loaded list entries refresh about every five seconds while the page is visible. Phone push notifications use their separate watch settings.
- **Follow up:** tap the flag next to the bell in a chat's title bar to pin the chat under **Follow up** at the top of the list. Opening it, reading it or receiving new replies never clears the mark; tap the flag in the title bar or on that row to clear it. Marks are stored on the gateway and shared by all signed-in devices. This is separate from **Pending**, which lists requests waiting for your approval or answer.
- **Teams:** open **Teams** in the sidebar and create a team per project space: name it, pick the space, then add members with a lead, reviewers and an agent each (at least one lead). Tick **Allow the lead to dispatch tasks automatically**; turn on **Enable scheduled runs** with a fixed interval or a cron expression when the team should start runs on its own. Send the team a goal and the workflow track shows the lead's breakdown, dispatched members and review results. Run details list tasks, dependencies and result summaries, answer member questions, forward a task to a member, and offer pause, resume, cancel and **Create amended run**; budgets and stop reasons appear there too. The team workspace offers **Canvas / Board** views — a zoomable, pannable graph of items and their linked replies, or a per-item board — plus a **Current run** button that opens the standalone Run page and a **Back to run** link from member sessions. `#teams` deep-links to the team workspace, and **Send to team** in a chat dispatches the current task to the project team (remove attachments first). Teams reuse saved projects and agents, each project space remembers its default team and first lead, and deleting a team removes its run records (refused while a run is still open).
- **Commands:** type `/` at the start of the composer to list commands (arrow keys, Enter / Tab or touch). `/new` starts a chat with the current settings, or switches a team to a fresh lead while keeping the original session and run history. `/compact` is native compaction by the current agent's own command: the bare form sends `/compact` as is, regardless of the default level, and `/compact full` or `/compact main` adds how much history to keep. Native compaction has no latest level; use `/compress gateway latest` to keep only the latest exchange. A bare `/compress` uses the level in **Settings → Input → Default compaction**, and `/compress gateway` (optionally `full`, `main` or `latest`) has the gateway build a compacted transcript session instead (in team mode the lead is rebound to it). `/new` runs only as a whole message, while `/compact`, `/compress` and `/migrate` accept a scope plus follow-up instructions, for example `/compact main finish the failing tests` or `/zcode main keep going`. `/migrate <Agent>` (or the `/Agent` shorthand) migrates the session to another enabled agent, copying the main history by default and injecting the instructions into the new session. Remove attachments before compacting, migrating or handing a task to a team. Team runs do not support Skills; switch to a lead direct reply when you need them.
- **User messages and images:** a long chat on a phone offers a collapsed **User messages** list above the composer; expand it and tap an entry to jump back to that question. On wide screens the list floats at the right of the chat. Tap an image in the chat to preview it: pinch to zoom around the two-finger midpoint (1–6x), drag to pan when zoomed in, double-tap to toggle between zoomed and fit, and use the wheel or trackpad pinch on desktop. Choose **View original** or open it in a new tab; closing returns to your reading position. While an image preview or any dialog is open, the Android back gesture, iOS swipe-back and the browser Back button close the topmost dialog first (one layer at a time) instead of leaving the chat; tapping the backdrop or pressing Esc does the same.
- **Approvals and Jev:** supported command, file, permission and question requests keep their full details. With Jev configured under **Settings → Permission triage (Jev)**, cards also show risk level, reversibility, confidence and a starred suggestion, and high-risk requests sort first. **Auto-review low-risk operations** accepts only high-confidence, low-risk, reversible one-time requests that Jev recommends; permanent grants, high-risk, hard-to-undo and low-confidence requests still wait for a tap. Jev stays off until an API key is saved; without it the local risk labels are used. MCP elicitation forms can be filled in and submitted from the browser when the request uses form mode with a supported schema; identity-verification challenges (`openai/userVerification`) and unsupported schemas still need the desktop. A separate **Auto-continue unfinished tasks** switch nudges the agent with one "continue" after an unexpected interruption (timeout, process exit, truncated output) without needing an API key, and with a key it also judges whether the task is actually finished. It never continues after quota/billing exhaustion, a question waiting for you or a manual stop, is capped at five consecutive nudges, and needs the session kept online (page open or reminders enabled).
- **Send modes:** new message, queue after the active task, or steer the current task. Queued messages can be sent immediately when idle, edited, or deleted before submission. Image attachments show thumbnails in the queue; tap one to inspect the original image.
- **Keyboard:** `Ctrl/Cmd + Enter` always sends on desktop, and IME composition Enter never does. **Settings → Input → Enter key behavior** switches between "Enter sends, Shift+Enter inserts a newline" and the reverse.
- **Read-only SSH sessions:** the composer is replaced by a read-only hint; sending, queueing, steering and approval responses are refused, so handle them in the desktop App.
- **Confirmations:** respond to supported command, file, permission and question requests. Unsupported requests should be handled in the desktop Codex App.
- **Context usage:** the line under the composer shows the chat's context usage (`73k/200k`). Without a live value the gateway derives the current usage from the agent's own history (Kimi, Claude, DeepSeek, ZCode, CodeBuddy, Codex), so chats started on the desktop show a figure as soon as they open. A `~` prefix marks a value restored from before a gateway restart or reconnect, or an estimated window (when the history only records tokens, the agent's most recently reported window is borrowed), and `· —` means no data yet, which fills in after a turn.
- **Unknown result:** inspect chat history before trying again. The gateway does not automatically replay an uncertain submission.

Work mode follows the chat unless manually selected. Default and Plan messages can be queued; steering retains the running turn's mode. Modes preserve the original host, model, provider and permissions. After a goal request is accepted, subsequent messages return to ordinary input without cancelling the goal. Local chats support pausing, resuming, editing and closing goals from the browser; these controls are not yet supported for SSH chats. Pause before editing. Editing a native Codex goal resets its usage while retaining its token budget; editing a gateway-managed goal preserves its automatic step count and prior objective revision. Pausing or closing a goal does not interrupt an active reply; use Stop for that. Native Codex budgets use the existing desktop controls; see [verification scope](VERIFICATION.md).

Gateway-managed goals also offer **Continue one step manually** and **Mark complete** when waiting for review. Pause and cancel prevent later automatic prompts without interrupting the current agent turn. Control requests carry a goal revision so stale pages cannot overwrite newer decisions. Unknown delivery, Jev failures, low confidence, quota and permission stops never trigger an automatic resend. After a gateway restart, an unconfirmed dispatch requires user verification; the user can then explicitly move it to manual review and decide whether to complete or continue one step. A formerly active goal waits for review.

### Chat notifications and renaming

- **Settings → Notifications for all chats** sets the request-handling and run-completion defaults; each chat's **Reminders** can override them independently. Notifications continue after the page is closed while the gateway keeps running. Bark and ntfy can be used together.
- Click a chat title, choose **Rename chat**, and save a name of up to 120 characters. The name is saved to Codex on the chat's execution host, for local chats only (SSH remote sessions are read-only), and the web list and heading update.
- Chat details also offer **Delete chat**: a local Codex chat is permanently deleted through native `thread/delete` when the runtime supports it. If native deletion fails, the gateway falls back to removing the chat from the list and warns that its computer records may remain. ACP sessions are only removed from the list; the agent's own history stays.
- **Context compaction** is also available from chat details: native compaction runs in the current session, while gateway transcript compaction creates a compacted copy with the selected scope and leaves the source chat unchanged.

Repeated migration or gateway transcript compaction unwraps prior migration transcripts before applying the selected scope and size budget, preserving original user questions, assistant replies and follow-up instructions without nesting migration headers. `latest` keeps the restored latest question and subsequent replies. Text already removed from an older transcript cannot be recovered; its truncation warning is retained.

## Login settings

The default is independent username/password authentication. To change the password from the CLI:

```sh
stop the gateway, write a new PBKDF2-SHA256 `salt`/`hash` into `~/.mobile-bridge/config.json`'s `auth`
```

Passwords must contain at least 12 characters. Restart the gateway for login changes to take effect. Passwordless access is explicit via `auth.mode: "none"` in `~/.mobile-bridge/config.json`; anyone who can reach that entry can then operate connected chats. Keep authentication for public access.

## Architecture and stored data

The gateway serves the embedded `web/` workbench and speaks to several runtimes at once: Codex sessions keep their original App (or CLI) owner over native IPC, while other agents run as ACP child processes spawned on demand. On macOS an optional launchd-managed Agent Host owns those child processes over a Unix socket, so gateway restarts do not interrupt in-flight turns. Team orchestration (lead breakdown, member execution, review), scheduled runs, account pools and Jev triage all live in the gateway, which persists teams, runs, input queues and per-session context-usage ledgers in its data directory. Listing, history, sending, approvals, interrupt, queueing and notifications share one HTTP surface across agents; unsupported capabilities are hidden per agent. Incremental SSE is used on LAN entries, with incremental long polling where SSE is unavailable. The phone never needs a matching OpenAI login, and explicit account management stores and switches credentials locally without sending them to the phone. See [architecture](ARCHITECTURE.md).

Gateway data stays in its configured directory, normally `.local`. It includes login hashes, `desktop.json` listen/discovery preferences, `notifications.json` channels and tokens, watched chats, submission/creation deduplication records, team ledgers (`teams.json`, `team-runs.json`, `team-journal.jsonl`, `team-inputs.json`, `team-schedules.json`, `team-workspaces.json`), plan/branch records (`acp-plans.json`, `forks.json`), `context-usage.json`, account-pool snapshots under `pool/`, `jev.json`, caches, process control records and logs. Each SSH connection has separate status/log files. Do not publish this directory or `.tmp`. Keep backups private and point `--data-dir` at an existing installation to adopt it.

Uploaded files are retained in `uploads/` or `hosts/<host hash>/uploads/` inside gateway data, separated by chat. Remote copies are stored under that host's `$CODEX_HOME/mobile-bridge/uploads/` (default `~/.codex/mobile-bridge/uploads/`). Removing a draft attachment does not delete uploaded files. Local uploads older than seven days that are no longer referenced by any send record are cleaned up automatically; remote copies are not cleaned up. Manually deleting a file can break historical or queued references to it.

Gateway start/stop and network configuration are managed on the computer through the CLI and configuration files, and are not exposed through the phone HTTP API. Public HTTP access remains constrained by authentication, allowed Host/Origin checks and CSRF validation.

## Known limits

- Internal Codex App IPC and the ACP wrappers of each agent CLI are version-sensitive. Revalidate after App or CLI updates.
- The computer and gateway must remain available; Codex sessions also need the Codex App. In-flight ACP turns are interrupted when the gateway stops (history is preserved) unless an Agent Host owns them. A NAS container alone cannot replace the computer.
- SSH remote sessions are read-only, and SSH file download is not available; cloud chats are not connected either.
- macOS and Windows have automated checks; Linux gateway builds and checks run in CI while per-distro agent CLIs still need real-machine verification. Real GUI, phone delivery and server deployments have separate verification scopes.
- File preview is limited to supported local chat references, plus trusted channels for runtime desktop screenshots (ImageView) and downloaded ACP inline images; attachments outside those roots show a description only. Complex approval types that are not form-mode MCP elicitation with a supported schema, and identity-verification challenges, still need the desktop.
- Fixed-domain HTTPS requires working DNS, server/NAS routing and TLS configuration. Exported configuration is not proof of a deployed public service.
- Never treat a model/Skill list lookup, server acceptance of ntfy, or a successful package build as proof of end-to-end operation.

## Deployment Agent instructions

An Agent is optional for everyday gateway use. For source deployment, custom networking or Agent-assisted troubleshooting, see [docs/deployment-agent.md](docs/deployment-agent.md): it contains a copy-pasteable instruction for an Agent on the computer, plus environment inspection, startup, acceptance, diagnosis and handoff templates (full version in Chinese, with an English summary).

## Development and packaging

The product icon source is `assets/icon.png`.

The product website lives in `site/` and is hosted on GitHub Pages. Pushing changes under `site/` to `main` automatically publishes them through the **Product website** workflow; no separate build step is required.

Building from source requires Go; the ACP npm wrappers (Claude/DeepSeek/ZCode) need Node.js 22+.

On macOS, build the Go gateway with `make build-gateway-package` for the current architecture. Cross-compile gateway binaries with `make build-matrix`.

```sh
git switch main
make build-gateway-package
```

```sh
go test ./...
go test -race ./internal/...
make check          # build + vet + test + test-race
make check-web      # front-end parsing, checkJs, Node tests and website demo snapshot verification (npm ci first)
make conformance
make android-build  # Android JVM tests plus dist/mobile-bridge-android-debug.apk
make build-ios      # unsigned IPA on macOS with Xcode
```

After editing `web/`, regenerate the website demo copy with `python3 scripts/build-site-demo.py` instead of copying files by hand: the script writes the lazily loaded assets into the `#bridge-assets` manifest as relative URLs, which the `/mobile-bridge/` subpath deployment depends on.

`make check-web` verifies the generated snapshot without writing files and detects missing, extra or stale assets.

Report the OS, App/runtime version, branch/commit and redacted reproduction steps when opening an issue. Include logs without credentials or private chat content. Current verification boundaries are recorded in [VERIFICATION.md](VERIFICATION.md).

## Acknowledgements

Thanks to the [LINUX DO](https://linux.do/) community and its members for their support.

Thanks to [@qybgh (Luoran Yau)](https://github.com/qybgh) for contributing mobile Plan and Goal support, attachment previews and UI improvements in [PR #8](https://github.com/try2love/codex-mobile-bridge/pull/8). Version 1.3.1 builds on that contribution with Goal controls, notification preferences and interaction refinements.

## License and references

[MIT License](LICENSE).

- [OpenAI Codex](https://github.com/openai/codex)
- [Cloudflare Tunnel documentation](https://developers.cloudflare.com/cloudflare-one/connections/connect-networks/)
- [ntfy documentation](https://docs.ntfy.sh/)
- [Docker Compose documentation](https://docs.docker.com/compose/)
- [Caddy documentation](https://caddyserver.com/docs/)
- [Nginx proxy module](https://nginx.org/en/docs/http/ngx_http_proxy_module.html)

