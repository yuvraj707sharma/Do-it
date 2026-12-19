# DUIT Beta Readiness & Architecture Changelog

**Date**: December 2, 2026  
**Scope**: All changes since commit `e08a46f` across `relay/cmd/relay`, `relay/internal/*`, `relay/e2e`, and `docs/`.

---

## 1. New Integrations & Autonomous Capabilities

### Product Hunt MCP Integration (`internal/tools/producthunt_mcp.go`, `cmd/relay/external_oauth.go`)
- Added native MCP JSON-RPC client for `https://mcp.producthunt.com/mcp` exposed as `producthunt_action` (`search_products`, `get_product_leaderboard`, `get_product_profile`, `get_alternatives`, `get_categories`, `search_mcp_servers`, `list_comments`, `find_investable_startups`, `list_my_launches`, `get_launch_context`, `start_launch`, `update_launch`, `submit_launch`, `prepare_launch_asset`, `raw`).
- Public leaderboard/research tools work without OAuth; personal/launch tools require `connect producthunt` via OAuth 2.0 Dynamic Client Registration (DCR) + PKCE stored per-user in the Sentinel Vault. Write launch actions (`start_launch`, `update_launch`, `submit_launch`, `prepare_launch_asset`) are gated by Sentinel confirmation cards.

### Recurring Autonomous Agent Jobs (`internal/tools/workspace_jobs.go`, `internal/daemon/scheduler.go`, `internal/store/tidb.go`)
- Added `duit_agent_jobs` schema and `jobs_manage` tool (`create`, `list`, `pause`, `resume`, `delete`, `run_now`) supporting `daily`, `every_2d`, `every_3d`, `weekly`, `hourly`, and `weekdays` schedules.
- Unlike `reminders_manage` (text pings only), `processDueAgentJobs` executes a bounded tool-enabled Meta AI agent turn via `AgentJobRunner` (`RunScheduledAgentJob`) with `MaxConcurrentAgentJobs = 2`, exponential backoff retries (up to 5 attempts), and automatic rescheduling.

### Capability Gap Logging & Ship Notifications (`internal/tools/workspace_features.go`, `internal/daemon/scheduler.go`)
- Added `duit_feature_requests` schema, `feature_request` tool (`create`, `list`), `DetectUnsupportedCapabilityHints` + `FormatCapabilityGuardNote` in `internal/session/tool_filter.go`, and admin inspection/notification commands (`/admin features`, `/admin ship <capability_key>`).
- Tracks unimplemented workflows honestly (e.g. `whatsapp_group_send`, `ticket_booking`, `tax_filing_submission`, `government_portal_automation`, `ai_image_generation`, `voice_reply`) so the assistant never fakes unsupported actions and notifies requesters when a capability ships.

---

## 2. Persistence, Confirmation & LinkedIn Reliability

- **Durable Pending Confirmations (`internal/store/tidb.go`, `internal/sentinel/confirm.go`)**:
  - Upgraded `duit_approvals.params` from `TEXT` to `MEDIUMTEXT` so base64 image payloads (such as LinkedIn image posts) persist without truncation.
  - Added `LoadActiveApprovals` and automatic `ConfirmationManager.SetStore` rehydration on startup, plus `PersistPending` updates in `BindLatestPendingForUser` (`ON DUPLICATE KEY UPDATE params = VALUES(params)`).
- **LinkedIn Image Upload & Auth Recovery (`internal/tools/tools.go`, `internal/session/bot.go`)**:
  - Added 5-minute `recentInboundImages` cache in `bot.go` so an image sent prior to `"Post this on LinkedIn"` attaches cleanly on two-turn flows.
  - Extended `uploadLinkedInImage` to fall back to legacy UGC asset upload on HTTP `400` (`NONEXISTENT_VERSION` / `VERSION_MISSING`).
  - Updated `executeConfirmedAction` so missing or expired LinkedIn OAuth credentials (including `sql: no rows in result set`, HTTP `401`, `unauthorized`, `revoked`, `expired`) return a one-tap `/auth/linkedin/start` link instead of a raw SQL error.

---

## 3. Scheduler, Morning Briefings & Email Push Controls

- **Per-User Gmail VIP Push Mute (`internal/store/tidb.go`, `internal/tools/workspace_memory.go`, `internal/session/bot.go`, `internal/daemon/scheduler.go`)**:
  - Added `PrefEmailPushAlerts` (`"email_push_alerts"`) stored in `duit_user_profiles.preferences_json` (`GetPreferenceBool` / `SetPreferenceBool`).
  - Deterministic English/Hinglish mute/unmute handling (`stop email alerts`, `enable email alerts`, etc.) in `bot.go` plus automatic sync when `memory_manage` saves or updates email notification preferences.
  - `Scheduler.isEmailPushAllowed` also inspects existing `duit_user_memories` for legacy mute preferences (e.g. `"on demand"`, `"do not auto-push"`) and auto-backfills `email_push_alerts = false` (evaluating mute indicators before enable indicators).
- **Persistent VIP Email Deduplication (`internal/daemon/scheduler.go`)**:
  - Added durable `vip_email:<messageID>` markers in `duit_proactive_markers` (`HasProactiveMarker` / `SetProactiveMarker`) so restarts no longer re-send already delivered or automated unread emails.
- **No Duplicate Morning Briefings (`internal/daemon/scheduler.go`)**:
  - When a user schedules an explicit morning/quote task (`isUserRequestedMorningOrQuoteTask`), `processDueTasks` sets today's `morning_briefing:<date>` marker and `processMorningBriefings` skips sending an extra automatic briefing/quote at `WakeTime`.

---

## 4. Onboarding, Media/PDF Guard & Admin Hardening

- **Spaced Phone Admin Commands (`internal/session/bot.go`)**:
  - Added `splitPhoneAndRemainder` across natural-language admin commands (`approve`, `revoke`, `ignore`, `block`, `name`, `budget`, `reset budget`, `chat`) so inputs like `Approve +1 55500 01113` merge cleanly into `15550001113`; `/admin approve` rejects numbers under 8 digits.
- **Conversational Onboarding Breakout (`internal/session/bot.go`)**:
  - Expanded `isNonOnboardingConversationalTurn` with question starters without `?` (`which `, `where `, `when `, `can you`, `are you`, `which model`, etc.) and pushback phrases (`not studying`, `not working`, `i am not`, `skip this`, etc.), transitioning `OnboardingStage` to `DONE` once the user pivots away from the scripted interview so Meta AI responds organically.
- **Vision Token Headroom & PDF Gibberish Guard (`internal/session/meta.go`, `internal/session/document.go`, `internal/session/bot.go`)**:
  - Raised `MaxOutputTokens` to `4096` for `"medium"` reasoning effort (`maxOutputTokensForEffort`), flagged empty/reasoning-exhausted payloads via `MetaExecutionResult.EmptyOutput`, added an automatic `"low"`-effort retry on vision token exhaustion, and replaced silent loop exhaustion fallbacks with explicit continuation prompts.
  - Added `IsMostlyGibberishDocument` to catch corrupted binary and CID-shifted printable-ASCII PDF extracts before feeding garbage to the model while keeping spaced resume text intact.
- **Intent Tool Filter & Prompt Honesty (`internal/session/tool_filter.go`, `internal/session/meta.go`)**:
  - Added resume/CV terms (`resume`, `cv`, `biodata`) to `drive_docs` intent matching and explicit anti-hallucination constraints in `DefaultDuitSystemPrompt`.
- **Admin API Updates (`internal/admin/admin.go`)**:
  - Included user `memories` and `profile` in `GET /admin/api/user/turns` and added `POST /admin/api/user/preference`.

---

## 5. Evaluation & End-to-End Test Coverage

- Added `docs/REFERENCE_EVALUATION.md` and tiered offline integration suite in `relay/e2e/` (`harness_test.go`, `tier1_*`, `tier2_*`, `tier3_*`, `tier4_*`) plus unit/regression tests across all 12 Go packages (`go vet ./...` and `go test -count=1 ./...`).
