<p align="center">
  <img src="assets/duit_wordmark_dark.png" alt="Do-it logo" width="260" />
</p>

<p align="center">
  <img src="assets/duit_mascot.png" alt="Do-it mascot" width="140" />
</p>

<h3 align="center">Your personal AI chief-of-staff — owns your reminders, connectors, browser portals, and WhatsApp/Android flow without selling your privacy.</h3>

<p align="center">
  <a href="LICENSE"><img src="https://img.shields.io/badge/License-Apache_2.0-orange.svg" alt="License: Apache 2.0"></a>
  <img src="https://img.shields.io/badge/Relay-Go_1.26-00ADD8.svg" alt="Go 1.26">
  <img src="https://img.shields.io/badge/App-Kotlin_+_Compose-7F52FF.svg" alt="Android Kotlin">
  <img src="https://img.shields.io/badge/Pairing-Zero_Jugaad-22C55E.svg" alt="Easy Pairing">
</p>

---

## Real talk: why this is open source now

Yo 👋 I'm Yuvraj (`yuvraj707sharma`), building this from India.

We originally built **Do-it (DUIT)** as a WhatsApp-first personal assistant — real memory across chats, a commitment ledger that actually nags you on time, Gmail/Calendar/GitHub/Notion/Slack/Linear/Jira/Zoho tools, and a Jetpack Compose Android app with zero Firebase bloat.

Then Meta launched **Muse** natively in India inside WhatsApp. No point coping — competing as "yet another closed WhatsApp chatbot" makes zero sense when the platform itself ships one natively.

So here's the pivot:
1. **Everything we built is now open source under Apache 2.0** — run it on your own laptop, Raspberry Pi, old Android box, or cheap VPS. No lock-in, no hidden telemetry.
2. **Next chapter (`desk/`)**: turning Do-it into a **private phone-to-desktop + local device assistant** — watch important messages *on your own phone*, run deep research across connected apps, trigger local desktop workflows (`desk/`), and keep sensitive chat/password stuff strictly on-device.

---

## What actually works out of the box (no cap, tested)

- **Go Relay (`relay/`)**: fast single-binary backend with WhatsApp (`whatsmeow`), Muse/Responses-compatible LLM client, deterministic prompt-prefix caching, and SQLite/in-memory/TiDB storage.
- **Built-in Pairing Wizard (`/setup`)**: zero manual `openssl rand` nonsense — auto-generates `.env` encryption keys on boot and gives you an **8-digit WhatsApp pairing code** + **1-click Android app pairing code** straight from your browser.
- **Memory Brain + Commitment Ledger**: remembers facts, people, preferences, and open loops (`"call mom tomorrow about dad's reports"`) and checks them off with proof — never hallucinates `"Done!"` without an Action Ledger receipt.
- **Sentinel Security Firewall**: every write action goes through Tier 0–3 checks (read/draft auto, reversible reminders auto, emails/messages/submits require explicit confirmation, destructive deletes blocked).
- **Android App (`android/`)**: pitch-dark Compose chat UI, voice notes, attachments, offline `AlarmManager` reminders (zero Firebase SDKs), and an **on-device Portal WebView** where passwords/OTPs get redacted before anything hits the server.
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

## Pairing your phone (Super Easy)

Open **`http://127.0.0.1:5122/setup`** in your browser. You get two cards right there:

### 1. Pair WhatsApp (8-digit phone code, works on desktop without scanning flaky QRs)
1. Type the WhatsApp number you want Do-it to run on (with country code, e.g. `919876543210` or `15551234567`).
2. Click **Get 8-Digit Pairing Code**.
3. On your phone: **WhatsApp → Settings → Linked Devices → Link a Device → Link with phone number instead** → type the 8 characters.
4. Done! The first connected number is automatically set as your owner/admin if `ADMIN_PHONE` wasn't already configured.

> 💡 **Want WhatsApp status replies without a separate bot number?** You can link a dedicated second SIM/number, OR use the **Android app directly** with zero extra SIM card needed!

### 2. Pair the Do-it Android App (1 click)
1. Click **Generate App Pairing Code** on `/setup`.
2. Build/install `android/` from Android Studio (or `./gradlew installDebug`), open the app:
   - **On the same Wi-Fi**: `ALLOW_LAN=true` is already enabled in `.env.example`, so `/setup` shows your PC's exact LAN URL (`http://192.168.x.x:5122`) to paste into the app.
   - **Over USB cable (`adb`)**: run `adb reverse tcp:5122 tcp:5122` and keep `http://127.0.0.1:5122` as the server URL!
3. Enter your number + that generated pairing code → you're inside.

*(Shortcut if WhatsApp is already linked: just send `/app-code` in WhatsApp to your bot and it replies with your mobile pairing code directly!)*

---

## Repo Layout

```text
Do-it/
├── assets/       # Original Do-it mascot & wordmarks
├── relay/        # Go backend (WhatsApp relay, Memory Brain, Sentinel policy, Tools, /setup UI)
├── android/      # Kotlin + Jetpack Compose Android app (dark UI, Portal WebView, AlarmManager)
├── desk/         # Upcoming desktop companion (laptop-to-mobile bridge & voice capture)
├── docs/         # Legal templates, release notes & setup docs
├── ops/          # Build/deploy helper scripts
├── setup.ps1     # Windows 1-command setup
├── setup.sh      # Linux/macOS 1-command setup
└── .env.example  # Copy-free starter config (secrets auto-generate on first boot)
```

---

## Security model (non-negotiable stuff)

- **Self-hosted by default**: `/setup` only responds to `localhost` / private LAN requests (or requests carrying your `ADMIN_DASHBOARD_SECRET` if exposed behind a reverse proxy).
- **Sentinel Gate**: tool calls are bucketed cleanly; sending emails, creating external commits/issues, or submitting web forms hits explicit user confirmation (`Tier 2`).
- **On-device Portal Redaction**: when using the Android Portal WebView on websites without an API connector, password/OTP/PIN/CVV fields are stripped to `[REDACTED]` in JavaScript *before* the DOM ever leaves your phone.

---

## Running tests yourself

```bash
# Go relay + e2e suite
cd relay
go test -count=1 ./...

# Android unit tests
cd ../android
./gradlew testDebugUnitTest --no-daemon
```

---

## Want to build `desk/` with me?

The whole point going forward is making your **phone + laptop act like one shared brain** — check `desk/README.md` if you're into Rust/Go/Tauri/Electron/Compose and wanna ship PRs.

Apache 2.0 licensed — fork it, self-host it, break it, build something cooler. Star the repo if it helped you out ⭐
