<p align="center">
  <img src="assets/duit_wordmark_dark.png" alt="Do-it logo" width="260" />
</p>

<p align="center">
  <img src="assets/duit_mascot.png" alt="Do-it mascot" width="140" />
</p>

<h3 align="center">Your personal AI chief-of-staff on WhatsApp — owns your reminders, connectors, and memory without selling your privacy.</h3>

<p align="center">
  <a href="LICENSE"><img src="https://img.shields.io/badge/License-Apache_2.0-orange.svg" alt="License: Apache 2.0"></a>
  <img src="https://img.shields.io/badge/Relay-Go_1.26-00ADD8.svg" alt="Go 1.26">
  <img src="https://img.shields.io/badge/Channel-WhatsApp_First-25D366.svg" alt="WhatsApp First">
  <img src="https://img.shields.io/badge/Pairing-8_Digit_Code-22C55E.svg" alt="Easy Pairing">
</p>

---

## Real talk: why this is open source now

Yo 👋 I'm Yuvraj (`yuvraj707sharma`), building this from India.

We built **Do-it (DUIT)** as a WhatsApp-first personal assistant — real memory across chats, a commitment ledger that actually nags you on time, and Gmail/Calendar/GitHub/Notion/Slack/Linear/Jira/Zoho actions with real receipts.

Then Meta launched **Muse** natively in India inside WhatsApp. No point coping — competing as "yet another closed WhatsApp chatbot" makes zero sense when the platform itself ships one natively.

So here's the move:
1. **The full WhatsApp AI relay is now open source under Apache 2.0** — run it on your own laptop, Raspberry Pi, or cheap VPS. No lock-in, no hidden telemetry.
2. **Next chapter (`desk/`)**: turning Do-it into a **WhatsApp-to-desktop + local assistant** — control your own machine remotely, research across your connected apps, and keep sensitive workflows strictly under your own keys.

---

## What actually works out of the box (no cap, tested)

- **Go Relay (`relay/`)**: fast single-binary backend with WhatsApp (`whatsmeow`), Muse/Responses-compatible LLM client, deterministic prompt-prefix caching, and in-memory or TiDB/MySQL storage.
- **Built-in WhatsApp Pairing UI (`/setup`)**: zero manual `openssl rand` nonsense — auto-generates `.env` encryption keys on boot and gives you an **8-digit WhatsApp pairing code** right in your browser (no annoying QR camera scanning needed).
- **Memory Brain + Commitment Ledger**: remembers facts, people, preferences, and open loops (`"call mom tomorrow about dad's reports"`) and checks them off with proof — never hallucinates `"Done!"` without an Action Ledger receipt.
- **Sentinel Security Firewall**: every write action goes through Tier 0–3 checks (read/draft auto, reversible reminders auto, sending emails/messages requires explicit reply confirmation, destructive deletes blocked).
- **Connectors**: Google Workspace, GitHub, Notion, Slack, Linear, Jira, Zoho, LinkedIn, plus web search & dynamic connectors.

---

## Setup in 2 minutes (Zero Bakwas Edition)

Only prerequisite: **Go 1.24+** installed on your PC/Mac/Linux machine ([go.dev/dl](https://go.dev/dl/)).
> Don't even have a database set up? Chill — leave `TIDB_DSN` blank and Do-it runs locally in memory right away.

### Option A — Windows (PowerShell)
```powershell
git clone https://github.com/yuvraj707sharma/Do-it.git
cd Do-it
.\setup.ps1
```

### Option B — Linux / macOS
```bash
git clone https://github.com/yuvraj707sharma/Do-it.git
cd Do-it
chmod +x setup.sh
./setup.sh
```

What the script does automatically:
1. Copies `.env.example` → `.env` (prompts once for `META_MODEL_API_KEY`, or press Enter to inspect the UI first).
2. Builds `duit-core` inside `relay/`.
3. Auto-generates random 64-hex `SESSION_ENCRYPTION_KEY`, `TOKEN_ENCRYPTION_KEY`, `GATEWAY_SHARED_SECRET`, and `ADMIN_DASHBOARD_SECRET` if they're blank.
4. Boots the server and opens **`http://127.0.0.1:5122/setup`**.

---

## Pairing WhatsApp (Super Easy, 8-Digit Code)

Open **`http://127.0.0.1:5122/setup`** in your browser:

1. Type the WhatsApp number you want Do-it to run on (with country code, e.g. `919876543210` or `15551234567`).
   *(A spare SIM or WhatsApp Business number works best so it acts cleanly as your personal assistant contact.)*
2. Click **Get 8-Digit Pairing Code**.
3. On that phone: open **WhatsApp → Settings → Linked Devices → Link a Device → Link with phone number instead** → type the 8 characters.
4. Done! The first number you connect is automatically set as owner/admin if `ADMIN_PHONE` wasn't already set in `.env`.
5. Send `"hi"` or `"remind me tomorrow 9am to call mom"` on WhatsApp and you're live.

---

## Repo Layout

```text
Do-it/
├── assets/       # Original Do-it mascot & wordmarks
├── relay/        # Go backend (WhatsApp relay, Memory Brain, Sentinel policy, Tools, /setup UI)
├── desk/         # Upcoming desktop companion (WhatsApp-to-laptop workflows & voice capture)
├── docs/         # Docs & release notes
├── ops/          # Build/deploy helper scripts
├── setup.ps1     # Windows 1-command setup
├── setup.sh      # Linux/macOS 1-command setup
└── .env.example  # Copy-free starter config (secrets auto-generate on first boot)
```

---

## Security model (non-negotiable stuff)

- **Self-hosted by default**: `/setup` only responds to `localhost` / private LAN requests (or requests carrying your `ADMIN_DASHBOARD_SECRET` if exposed behind a reverse proxy).
- **Sentinel Gate**: tool calls are bucketed cleanly; sending emails, creating external commits/issues, or mutating external state hits explicit user confirmation (`Tier 2`).

---

## Running tests yourself

```bash
cd relay
go test -count=1 ./...
```

---

## Want to build `desk/` with me?

The whole point going forward is connecting your **WhatsApp + laptop as one personal operator** — check `desk/README.md` if you're into Go/Rust/TypeScript and wanna ship PRs.

Apache 2.0 licensed — fork it, self-host it, break it, build something cooler. Star the repo if it helped you out ⭐
