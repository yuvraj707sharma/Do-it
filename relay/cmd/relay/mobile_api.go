package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"duit.company/relay/internal/config"
	"duit.company/relay/internal/sentinel"
	"duit.company/relay/internal/session"
	"duit.company/relay/internal/store"
	"duit.company/relay/internal/tools"
)

const mobileTokenTTL = 30 * 24 * time.Hour

var mobileReactTagRegex = regexp.MustCompile(`\[REACT:[^\]]+\]`)

type mobileSessionClaims struct {
	UserID  string `json:"uid"`
	Exp     int64  `json:"exp"`
	IatNano int64  `json:"iat_ns,omitempty"`
}

type mobilePendingCard struct {
	ShortCode    string `json:"short_code"`
	ToolName     string `json:"tool_name"`
	Summary      string `json:"summary"`
	CardText     string `json:"card_text"`
	TrustTainted bool   `json:"trust_tainted"`
	ExpiresAt    int64  `json:"expires_at"`
}

type mobileTurnDTO struct {
	Role     string   `json:"role"`
	Content  string   `json:"content"`
	Bubbles  []string `json:"bubbles,omitempty"`
	Reaction string   `json:"reaction,omitempty"`
}

type mobileConnectionDTO struct {
	Provider       string `json:"provider"`
	Label          string `json:"label"`
	Description    string `json:"description"`
	Category       string `json:"category"`
	AccentHex      string `json:"accent_hex"`
	AuthMode       string `json:"auth_mode"`
	SetupHint      string `json:"setup_hint,omitempty"`
	SetupURL       string `json:"setup_url,omitempty"`
	KeyPlaceholder string `json:"key_placeholder,omitempty"`
	SupportsTier   bool   `json:"supports_tier"`
	Connected      bool   `json:"connected"`
	Enabled        bool   `json:"enabled"`
}

type mobileConnectorSpec struct {
	Provider               string
	Label                  string
	Description            string
	Category               string
	AccentHex              string
	AlwaysCore             bool
	ScopeTier              string
	AuthMode               string // "oauth", "secret", "oauth_or_token"
	SupportsSecretFallback bool
	SupportsTier           bool
	SetupHint              string
	SetupURL               string
	KeyPlaceholder         string
}

// Single source of truth for mobile integrations; adding a connector here exposes it automatically
// in both /api/mobile/state and /api/mobile/connect with no Android client changes required.
var mobileConnectorCatalog = []mobileConnectorSpec{
	{Provider: "google", Label: "Google Workspace", Description: "Gmail, Calendar, Drive, Docs, Sheets, Slides & Tasks", Category: "Workspace", AccentHex: "#4285F4", AlwaysCore: true, ScopeTier: "full", AuthMode: "oauth"},
	{Provider: "linkedin", Label: "LinkedIn", Description: "Publish updates & track post ideas", Category: "Social", AccentHex: "#0A66C2", AlwaysCore: true, ScopeTier: "core", AuthMode: "oauth"},
	{
		Provider: "claude", Label: "Claude", Description: "Anthropic Haiku, Sonnet & Opus coding & deep writing",
		Category: "AI Agents", AccentHex: "#D97757", AlwaysCore: true, AuthMode: "secret", SupportsSecretFallback: true, SupportsTier: true,
		SetupHint: "Paste your Anthropic API key. Simple tasks auto-use fast Haiku; complex ones escalate cleanly.",
		SetupURL: "https://console.anthropic.com/settings/keys", KeyPlaceholder: "sk-ant-...",
	},
	{
		Provider: "codex", Label: "Codex", Description: "OpenAI code generation, diffs, tests & debugging",
		Category: "AI Agents", AccentHex: "#10A37F", AlwaysCore: true, AuthMode: "secret", SupportsSecretFallback: true, SupportsTier: true,
		SetupHint: "Paste your OpenAI API key. Uses low-cost mini models first and escalates only when needed.",
		SetupURL: "https://platform.openai.com/api-keys", KeyPlaceholder: "sk-...",
	},
	{
		Provider: "antigravity", Label: "Antigravity", Description: "Google Gemini 2.5 Flash & Pro long-context agent",
		Category: "AI Agents", AccentHex: "#4285F4", AlwaysCore: true, AuthMode: "secret", SupportsSecretFallback: true, SupportsTier: true,
		SetupHint: "Paste your Google AI Studio (Gemini) API key for ultra-fast Flash & Pro tasks.",
		SetupURL: "https://aistudio.google.com/apikey", KeyPlaceholder: "AIza...",
	},
	{
		Provider: "github", Label: "GitHub", Description: "Repos, code reading, commits, issues & pull requests",
		Category: "Engineering", AccentHex: "#E2E8F0", AlwaysCore: true, ScopeTier: "core", AuthMode: "secret", SupportsSecretFallback: true,
		SetupHint: "Paste a GitHub Personal Access Token (repo + read:user) or authorize via GitHub OAuth.",
		SetupURL: "https://github.com/settings/tokens?type=beta", KeyPlaceholder: "github_pat_... or ghp_...",
	},
	{Provider: "notion", Label: "Notion", Description: "Pages, databases & meeting notes", Category: "Workspace", AccentHex: "#F1F5F9", AlwaysCore: false, ScopeTier: "core", AuthMode: "oauth"},
	{Provider: "slack", Label: "Slack", Description: "Channels, DMs & status updates", Category: "Workspace", AccentHex: "#E01E5A", AlwaysCore: false, ScopeTier: "core", AuthMode: "oauth"},
	{Provider: "linear", Label: "Linear", Description: "Sprints, backlog issues & updates", Category: "Engineering", AccentHex: "#5E6AD2", AlwaysCore: false, ScopeTier: "core", AuthMode: "oauth"},
	{Provider: "jira", Label: "Jira", Description: "Projects, JQL search & tickets", Category: "Engineering", AccentHex: "#2684FF", AlwaysCore: false, ScopeTier: "core", AuthMode: "oauth"},
	{Provider: "zoho", Label: "Zoho Workspace", Description: "Zoho Mail, Calendar, Tasks, WorkDrive, CRM & Books", Category: "Workspace", AccentHex: "#E42527", AlwaysCore: false, ScopeTier: "core", AuthMode: "oauth"},
	{Provider: "producthunt", Label: "Product Hunt", Description: "Daily launches, votes & startups", Category: "Discovery", AccentHex: "#FF6154", AlwaysCore: false, ScopeTier: "core", AuthMode: "oauth"},
}

func findMobileConnectorSpec(provider string) (mobileConnectorSpec, bool) {
	p := strings.ToLower(strings.TrimSpace(provider))
	for _, spec := range mobileConnectorCatalog {
		if spec.Provider == p {
			return spec, true
		}
	}
	return mobileConnectorSpec{}, false
}

type mobileChatRequest struct {
	Message      string                        `json:"message"`
	ImagesB64    []string                      `json:"images_b64"`
	AudioB64     string                        `json:"audio_b64"`
	AudioSeconds uint32                        `json:"audio_seconds"`
	Documents    []session.MobileDocumentInput `json:"documents"`
}

func prepareMobileChatInputs(
	ctx context.Context,
	botSession *session.DefaultBotSession,
	userID string,
	req mobileChatRequest,
	emitStatus func(phase, label string),
) (finalMsg string, cleanImages []string, transcript string, errMsg string, httpCode int) {
	msg := strings.TrimSpace(req.Message)

	if strings.TrimSpace(req.AudioB64) != "" {
		if emitStatus != nil {
			emitStatus("typing", "Listening to voice note")
		}
		tr, trErr := botSession.TranscribeMobileAudio(ctx, userID, req.AudioB64, req.AudioSeconds)
		if trErr != nil {
			return "", nil, "", trErr.Error(), http.StatusBadRequest
		}
		transcript = tr
		if msg != "" {
			msg = tr + "\n\n" + msg
		} else {
			msg = tr
		}
	}

	if len(req.Documents) > 0 {
		if emitStatus != nil {
			emitStatus("typing", "Reading document")
		}
		docText, docErr := botSession.PrepareMobileDocumentsText(req.Documents)
		if docErr != nil {
			return "", nil, transcript, docErr.Error(), http.StatusBadRequest
		}
		if docText != "" {
			if msg != "" {
				msg = msg + "\n\n" + docText
			} else {
				msg = docText
			}
		}
	}

	if len(req.ImagesB64) > 0 {
		imgs, imgErr := botSession.PrepareMobileImagesB64(req.ImagesB64)
		if imgErr != nil {
			return "", nil, transcript, imgErr.Error(), http.StatusBadRequest
		}
		cleanImages = imgs
	}

	if strings.TrimSpace(msg) == "" && len(cleanImages) == 0 {
		return "", nil, transcript, "message, audio, document, or image required", http.StatusBadRequest
	}
	return msg, cleanImages, transcript, "", 0
}

func registerMobileAPIRoutes(
	mux *http.ServeMux,
	cfg *config.Config,
	userStore *store.Store,
	botSession *session.DefaultBotSession,
	vault *sentinel.Vault,
) {
	loginLimiter := NewIPRateLimiter(12, 10*time.Minute)

	setMobileHeaders := func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
	}

	writeMobileError := func(w http.ResponseWriter, status int, msg string) {
		setMobileHeaders(w)
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
	}

	requireMobileUser := func(w http.ResponseWriter, r *http.Request) (string, bool) {
		authHdr := strings.TrimSpace(r.Header.Get("Authorization"))
		if !strings.HasPrefix(strings.ToLower(authHdr), "bearer ") {
			writeMobileError(w, http.StatusUnauthorized, "Missing Bearer token")
			return "", false
		}
		tok := strings.TrimSpace(authHdr[len("bearer "):])
		claims, err := verifyMobileToken(cfg, tok, time.Now())
		if err != nil || claims == nil || claims.UserID == "" {
			writeMobileError(w, http.StatusUnauthorized, "Invalid or expired mobile session token")
			return "", false
		}
		if userStore != nil {
			issuedNs := claims.IatNano
			if issuedNs == 0 && claims.Exp > 0 {
				issuedNs = (claims.Exp - int64(mobileTokenTTL/time.Second)) * int64(time.Second)
			}
			if revoked, revErr := userStore.IsMobileTokenRevoked(r.Context(), claims.UserID, issuedNs); revErr == nil && revoked {
				writeMobileError(w, http.StatusUnauthorized, "Session revoked; please sign in again")
				return "", false
			}
		}
		return claims.UserID, true
	}

	// POST /api/mobile/auth/login — issues a 30-day HMAC-signed Bearer token for the Android app.
	mux.HandleFunc("POST /api/mobile/auth/login", func(w http.ResponseWriter, r *http.Request) {
		if !loginLimiter.Allow(getClientIP(r)) {
			writeMobileError(w, http.StatusTooManyRequests, "Too many login attempts; please wait a few minutes")
			return
		}
		var req struct {
			Secret string `json:"secret"`
			Code   string `json:"code"`
			Phone  string `json:"phone"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&req); err != nil {
			writeMobileError(w, http.StatusBadRequest, "Invalid JSON payload")
			return
		}

		expectedAdmin := strings.TrimSpace(cfg.AdminDashboardSecret)
		expectedGW := strings.TrimSpace(cfg.GatewaySharedSecret)
		secretInput := strings.TrimSpace(req.Secret)
		codeInput := strings.TrimSpace(req.Code)
		if codeInput == "" {
			codeInput = secretInput
		}

		validSecret := false
		if expectedAdmin != "" && subtle.ConstantTimeCompare([]byte(secretInput), []byte(expectedAdmin)) == 1 {
			validSecret = true
		}
		if expectedGW != "" && subtle.ConstantTimeCompare([]byte(secretInput), []byte(expectedGW)) == 1 {
			validSecret = true
		}

		var userID string
		if cfg != nil && cfg.DemoEnabled && strings.TrimSpace(cfg.DemoCode) != "" && codeInput != "" &&
			subtle.ConstantTimeCompare([]byte(codeInput), []byte(strings.TrimSpace(cfg.DemoCode))) == 1 {
			userID = store.DemoReviewerUserID
			if userStore != nil {
				if seedErr := userStore.SeedDemoReviewer(r.Context()); seedErr != nil {
					log.Printf("[DUIT Mobile] Failed seeding demo_reviewer: %v", seedErr)
				}
			}
		} else if validSecret {
			userID = digitsOnlyPhone(req.Phone)
			if userID == "" && cfg != nil {
				userID = digitsOnlyPhone(cfg.AdminPhone)
			}
			if userID == "" && cfg != nil {
				userID = digitsOnlyPhone(cfg.PrimaryUserPhone)
			}
			if userID == "" && userStore != nil {
				userID = digitsOnlyPhone(userStore.GetPrimaryPhone())
			}
			if userID == "" && botSession != nil {
				userID = digitsOnlyPhone(botSession.GetBotPhone())
			}
			if userID == "" {
				writeMobileError(w, http.StatusBadRequest, "Enter your WhatsApp phone number (or configure ADMIN_PHONE) to sign in with an access key")
				return
			}
		} else if userStore != nil && codeInput != "" {
			pairedUID, pairErr := userStore.ConsumeMobilePairingCode(r.Context(), codeInput)
			if pairErr == nil && pairedUID != "" {
				userID = pairedUID
			}
		}

		if userID == "" {
			if expectedAdmin == "" && expectedGW == "" && userStore == nil {
				writeMobileError(w, http.StatusServiceUnavailable, "Mobile login not configured on server")
				return
			}
			writeMobileError(w, http.StatusUnauthorized, "Invalid pairing code or access key")
			return
		}

		now := time.Now().UTC()
		nowNs := now.UnixNano()
		if userStore != nil {
			if revBefore, rErr := userStore.GetMobileRevokedBeforeNs(r.Context(), userID); rErr == nil && nowNs <= revBefore {
				nowNs = revBefore + 1
			}
		}
		expires := now.Add(mobileTokenTTL)
		tok, err := signMobileToken(cfg, mobileSessionClaims{UserID: userID, Exp: expires.Unix(), IatNano: nowNs})
		if err != nil {
			writeMobileError(w, http.StatusInternalServerError, "Failed to issue session token")
			return
		}

		setMobileHeaders(w)
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"token":      tok,
			"user_id":    userID,
			"expires_at": expires.UTC().Format(time.RFC3339),
			"base_url":   resolveMobileBaseURL(cfg, botSession),
		})
	})

	// GET /api/mobile/state — fetches chat history, active Sentinel confirmation cards, connections, and reminders/jobs.
	mux.HandleFunc("GET /api/mobile/state", func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireMobileUser(w, r)
		if !ok {
			return
		}

		var turnDTOs []mobileTurnDTO
		var connections []mobileConnectionDTO
		var tasks []map[string]interface{}
		var jobs []map[string]interface{}
		var unreadNotifs []*store.MobileNotification
		pendingCards := collectMobilePendingCards(botSession, userID)

		var stateWG sync.WaitGroup
		stateWG.Add(1)
		go func() {
			defer stateWG.Done()
			connections = collectMobileConnections(r.Context(), vault, userStore, botSession, userID)
		}()
		if userStore != nil {
			stateWG.Add(4)
			go func() {
				defer stateWG.Done()
				if turns, err := userStore.GetRecentConversationTurns(r.Context(), userID, 40); err == nil {
					for _, t := range turns {
						if t.Role == "user" && strings.HasPrefix(strings.TrimSpace(t.Content), "[SCHEDULED AGENT JOB]") {
							continue
						}
						clean, reaction, bubbles := splitReplyForMobile(t.Content)
						turnDTOs = append(turnDTOs, mobileTurnDTO{
							Role:     t.Role,
							Content:  clean,
							Bubbles:  bubbles,
							Reaction: reaction,
						})
					}
				}
			}()
			go func() {
				defer stateWG.Done()
				if rawTasks, err := userStore.ListScheduledTasks(r.Context(), userID); err == nil {
					for _, t := range rawTasks {
						if t == nil {
							continue
						}
						tasks = append(tasks, map[string]interface{}{
							"id":          t.ID,
							"title":       t.Title,
							"status":      t.Status,
							"repeat_rule": t.RepeatRule,
							"due_at":      t.DueAt.Format(time.RFC3339),
						})
					}
				}
			}()
			go func() {
				defer stateWG.Done()
				if rawJobs, err := userStore.ListAgentJobs(r.Context(), userID); err == nil {
					for _, j := range rawJobs {
						if j == nil {
							continue
						}
						jobs = append(jobs, map[string]interface{}{
							"id":           j.ID,
							"title":        j.Title,
							"status":       j.Status,
							"repeat_rule":  j.RepeatRule,
							"auto_execute": j.AutoExecuteApproved,
							"next_run_at":  j.DueAt.Format(time.RFC3339),
						})
					}
				}
			}()
			go func() {
				defer stateWG.Done()
				if items, err := userStore.ListMobileNotifications(r.Context(), userID, true, 15); err == nil {
					unreadNotifs = items
				}
			}()
		}
		stateWG.Wait()
		if unreadNotifs == nil {
			unreadNotifs = []*store.MobileNotification{}
		}

		waConnected := false
		if botSession != nil {
			waConnected = botSession.IsConnected()
		}

		setMobileHeaders(w)
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"user_id":              userID,
			"whatsapp_connected":   waConnected,
			"turns":                turnDTOs,
			"pending_actions":      pendingCards,
			"connections":          connections,
			"tasks":                tasks,
			"jobs":                 jobs,
			"unread_notifications": unreadNotifs,
		})
	})

	// GET /api/mobile/notifications — returns important proactive DUIT notifications + outbox + schedule_delta for offline alarms.
	mux.HandleFunc("GET /api/mobile/notifications", func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireMobileUser(w, r)
		if !ok {
			return
		}
		if userStore == nil {
			setMobileHeaders(w)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"notifications":  []*store.MobileNotification{},
				"outbox":         []*store.NotificationOutboxItem{},
				"schedule_delta": []store.MobileScheduleItem{},
				"cursor":         time.Now().UTC().Format(time.RFC3339),
			})
			return
		}
		unreadOnly := strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("unread")), "true") || strings.TrimSpace(r.URL.Query().Get("unread")) == "1"
		items, err := userStore.ListMobileNotifications(r.Context(), userID, unreadOnly, 25)
		if err != nil {
			writeMobileError(w, http.StatusInternalServerError, "Failed to load notifications")
			return
		}
		if items == nil {
			items = []*store.MobileNotification{}
		}
		sinceTime := parseMobileSinceCursor(r.URL.Query().Get("since"))
		outboxItems, _ := userStore.ListNotificationOutboxSince(r.Context(), userID, sinceTime, 25)
		if outboxItems == nil {
			outboxItems = []*store.NotificationOutboxItem{}
		}
		scheduleDelta := userStore.CollectMobileScheduleDelta(r.Context(), userID, 25)
		if scheduleDelta == nil {
			scheduleDelta = []store.MobileScheduleItem{}
		}
		setMobileHeaders(w)
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"notifications":  items,
			"outbox":         outboxItems,
			"schedule_delta": scheduleDelta,
			"cursor":         time.Now().UTC().Format(time.RFC3339),
		})
	})

	// POST /api/mobile/notifications/ack — marks delivered mobile notifications/outbox items as acknowledged and syncs local Done taps.
	mux.HandleFunc("POST /api/mobile/notifications/ack", func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireMobileUser(w, r)
		if !ok {
			return
		}
		if userStore == nil {
			setMobileHeaders(w)
			_ = json.NewEncoder(w).Encode(map[string]bool{"acked": true})
			return
		}
		var req struct {
			IDs               []string `json:"ids"`
			DoneCommitmentIDs []string `json:"done_commitment_ids"`
			DoneTaskIDs       []string `json:"done_task_ids"`
		}
		if r.Body != nil {
			_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384)).Decode(&req)
		}
		if err := userStore.AckMobileNotifications(r.Context(), userID, req.IDs); err != nil {
			writeMobileError(w, http.StatusInternalServerError, "Failed to acknowledge notifications")
			return
		}
		_ = userStore.AckNotificationOutbox(r.Context(), userID, req.IDs)
		for _, cid := range req.DoneCommitmentIDs {
			cid = strings.TrimSpace(cid)
			if cid != "" {
				_ = userStore.UpdateCommitmentStatus(r.Context(), userID, cid, "COMPLETED")
			}
		}
		if len(req.DoneTaskIDs) > 0 {
			if userTasks, tErr := userStore.ListScheduledTasks(r.Context(), userID); tErr == nil {
				owned := make(map[string]bool, len(userTasks))
				for _, t := range userTasks {
					if t != nil {
						owned[t.ID] = true
					}
				}
				for _, tid := range req.DoneTaskIDs {
					tid = strings.TrimSpace(tid)
					if owned[tid] {
						_ = userStore.MarkTaskCompleted(r.Context(), tid)
					}
				}
			}
		}
		setMobileHeaders(w)
		_ = json.NewEncoder(w).Encode(map[string]bool{"acked": true})
	})

	// POST /api/mobile/chat — runs the full DUIT ReAct + Sentinel + Workspace pipeline without touching WhatsApp delivery.
	mux.HandleFunc("POST /api/mobile/chat", func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireMobileUser(w, r)
		if !ok {
			return
		}
		if botSession == nil {
			writeMobileError(w, http.StatusServiceUnavailable, "DUIT bot session unavailable")
			return
		}
		var req mobileChatRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 12<<20)).Decode(&req); err != nil {
			writeMobileError(w, http.StatusBadRequest, "Request too large or invalid JSON")
			return
		}
		msg, imgs, transcript, errMsg, code := prepareMobileChatInputs(r.Context(), botSession, userID, req, nil)
		if errMsg != "" {
			writeMobileError(w, code, errMsg)
			return
		}

		var clientActions []session.MobileClientAction
		var actionMu sync.Mutex
		chatCtx := session.WithMobileClientActionCallback(r.Context(), func(act session.MobileClientAction) {
			actionMu.Lock()
			clientActions = append(clientActions, act)
			actionMu.Unlock()
		})
		reply, handled := botSession.ProcessInboundMessageExtended(chatCtx, userID, msg, imgs, "", "")
		clean, reaction, bubbles := splitReplyForMobile(reply)

		actionMu.Lock()
		acts := append([]session.MobileClientAction(nil), clientActions...)
		actionMu.Unlock()

		var schedule []store.MobileScheduleItem
		if userStore != nil {
			schedule = userStore.CollectMobileScheduleDelta(r.Context(), userID, 15)
		}
		if schedule == nil {
			schedule = []store.MobileScheduleItem{}
		}

		setMobileHeaders(w)
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"handled":         handled,
			"reply":           clean,
			"bubbles":         bubbles,
			"reaction":        reaction,
			"transcript":      transcript,
			"pending_actions": collectMobilePendingCards(botSession, userID),
			"client_actions":  acts,
			"schedule":        schedule,
		})
	})

	// POST /api/mobile/chat/stream — Server-Sent Events stream with live thinking/tool phases and final response.
	mux.HandleFunc("POST /api/mobile/chat/stream", func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireMobileUser(w, r)
		if !ok {
			return
		}
		if botSession == nil {
			writeMobileError(w, http.StatusServiceUnavailable, "DUIT bot session unavailable")
			return
		}
		var req mobileChatRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 12<<20)).Decode(&req); err != nil {
			writeMobileError(w, http.StatusBadRequest, "Request too large or invalid JSON")
			return
		}

		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store, no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(http.StatusOK)

		rc := http.NewResponseController(w)
		var sseMu sync.Mutex
		closed := false
		emitEvent := func(eventName string, payload interface{}) {
			data, err := json.Marshal(payload)
			if err != nil {
				return
			}
			sseMu.Lock()
			defer sseMu.Unlock()
			if closed {
				return
			}
			_ = rc.SetWriteDeadline(time.Now().Add(90 * time.Second))
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", eventName, data)
			_ = rc.Flush()
		}

		emitEvent("status", map[string]string{
			"phase": "typing",
			"label": "Typing",
		})

		doneCh := make(chan struct{})
		go func() {
			ticker := time.NewTicker(10 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-doneCh:
					return
				case <-r.Context().Done():
					return
				case <-ticker.C:
					sseMu.Lock()
					if !closed {
						_, _ = fmt.Fprint(w, ": ping\n\n")
						_ = rc.Flush()
					}
					sseMu.Unlock()
				}
			}
		}()

		msg, imgs, transcript, errMsg, _ := prepareMobileChatInputs(r.Context(), botSession, userID, req, func(phase, label string) {
			emitEvent("status", map[string]string{"phase": phase, "label": label})
		})
		if errMsg != "" {
			close(doneCh)
			emitEvent("done", map[string]interface{}{
				"handled":         true,
				"reply":           errMsg,
				"bubbles":         []string{errMsg},
				"reaction":        "",
				"transcript":      transcript,
				"pending_actions": collectMobilePendingCards(botSession, userID),
			})
			sseMu.Lock()
			closed = true
			sseMu.Unlock()
			return
		}

		var clientActions []session.MobileClientAction
		var actionMu sync.Mutex
		streamCtx := session.WithMobileStatusCallback(r.Context(), func(phase, label string) {
			emitEvent("status", map[string]string{
				"phase": phase,
				"label": label,
			})
		})
		streamCtx = session.WithMobileClientActionCallback(streamCtx, func(act session.MobileClientAction) {
			actionMu.Lock()
			clientActions = append(clientActions, act)
			actionMu.Unlock()
		})
		reply, handled := botSession.ProcessInboundMessageExtended(streamCtx, userID, msg, imgs, "", "")
		close(doneCh)

		actionMu.Lock()
		acts := append([]session.MobileClientAction(nil), clientActions...)
		actionMu.Unlock()

		var schedule []store.MobileScheduleItem
		if userStore != nil {
			schedule = userStore.CollectMobileScheduleDelta(r.Context(), userID, 15)
		}
		if schedule == nil {
			schedule = []store.MobileScheduleItem{}
		}

		clean, reaction, bubbles := splitReplyForMobile(reply)
		emitEvent("done", map[string]interface{}{
			"handled":         handled,
			"reply":           clean,
			"bubbles":         bubbles,
			"reaction":        reaction,
			"transcript":      transcript,
			"pending_actions": collectMobilePendingCards(botSession, userID),
			"client_actions":  acts,
			"schedule":        schedule,
		})

		sseMu.Lock()
		closed = true
		sseMu.Unlock()
	})

	// GET /app/portal — lightweight app-handoff landing page opening duit://portal on phones (for WhatsApp links).
	mux.HandleFunc("GET /app/portal", func(w http.ResponseWriter, r *http.Request) {
		rawURL := strings.TrimSpace(r.URL.Query().Get("url"))
		goal := strings.TrimSpace(r.URL.Query().Get("goal"))
		cleanURL, err := tools.ValidatePortalURL(rawURL)
		if err != nil {
			http.Error(w, "Invalid portal URL", http.StatusBadRequest)
			return
		}
		deep := "duit://portal?url=" + url.QueryEscape(cleanURL) + "&goal=" + url.QueryEscape(goal)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, `<!doctype html><html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Open in DUIT App</title><meta http-equiv="refresh" content="0;url=%s"></head><body style="font-family:system-ui;background:#0a0a0a;color:#fff;padding:32px;text-align:center"><h2>Open Portal in DUIT</h2><p>Continue securely on your phone — DUIT never sees your password.</p><p><a href="%s" style="display:inline-block;padding:12px 24px;background:#FF9500;color:#000;border-radius:10px;text-decoration:none;font-weight:700">Open DUIT Portal</a></p></body></html>`,
			html.EscapeString(deep), html.EscapeString(deep))
	})

	// POST /api/mobile/confirm — one-tap Approve or Cancel for a Sentinel PendingAction card.
	mux.HandleFunc("POST /api/mobile/confirm", func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireMobileUser(w, r)
		if !ok {
			return
		}
		if botSession == nil {
			writeMobileError(w, http.StatusServiceUnavailable, "DUIT bot session unavailable")
			return
		}
		var req struct {
			ShortCode string `json:"short_code"`
			Decision  string `json:"decision"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
			writeMobileError(w, http.StatusBadRequest, "Invalid JSON payload")
			return
		}
		decision := strings.ToLower(strings.TrimSpace(req.Decision))
		shortCode := strings.TrimSpace(req.ShortCode)
		if decision != "approve" && decision != "cancel" && decision != "yes" && decision != "no" {
			writeMobileError(w, http.StatusBadRequest, "decision must be 'approve' or 'cancel'")
			return
		}

		verb := "yes"
		if decision == "cancel" || decision == "no" {
			verb = "no"
		}
		cmd := verb
		if shortCode != "" {
			cmd = fmt.Sprintf("%s %s", verb, shortCode)
		}

		reply, handled := botSession.ProcessInboundMessage(r.Context(), userID, cmd)
		clean, reaction, bubbles := splitReplyForMobile(reply)

		setMobileHeaders(w)
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"handled":         handled,
			"reply":           clean,
			"bubbles":         bubbles,
			"reaction":        reaction,
			"pending_actions": collectMobilePendingCards(botSession, userID),
		})
	})

	// POST /api/mobile/connect — returns a single-use OAuth start URL for Chrome Custom Tabs.
	mux.HandleFunc("POST /api/mobile/connect", func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireMobileUser(w, r)
		if !ok {
			return
		}
		if userID == store.DemoReviewerUserID {
			writeMobileError(w, http.StatusForbidden, "External connectors are disabled in Demo Reviewer mode")
			return
		}
		if userStore == nil {
			writeMobileError(w, http.StatusServiceUnavailable, "User store unavailable")
			return
		}
		var req struct {
			Provider string `json:"provider"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
			writeMobileError(w, http.StatusBadRequest, "Invalid JSON payload")
			return
		}
		provider := strings.ToLower(strings.TrimSpace(req.Provider))
		spec, known := findMobileConnectorSpec(provider)
		tier := "core"
		if known {
			if spec.ScopeTier != "" {
				tier = spec.ScopeTier
			}
			oauthConfigured := botSession != nil && botSession.GetToolManager() != nil && botSession.GetToolManager().OAuthProviderEnabled(provider)
			if !spec.AlwaysCore && !spec.SupportsSecretFallback && !oauthConfigured {
				writeMobileError(w, http.StatusPreconditionFailed, fmt.Sprintf("%s credentials are not configured on this server yet", spec.Label))
				return
			}
		} else if botSession != nil && botSession.GetToolManager() != nil && botSession.GetToolManager().OAuthProviderEnabled(provider) {
			// Dynamically allow newly wired backend OAuth connectors automatically
			tier = "core"
		} else {
			writeMobileError(w, http.StatusBadRequest, "Unsupported integration provider")
			return
		}

		linkToken, err := userStore.CreateOAuthLink(r.Context(), userID, provider, tier)
		if err != nil {
			writeMobileError(w, http.StatusInternalServerError, "Failed to generate OAuth connect link")
			return
		}

		base := resolveMobileBaseURL(cfg, botSession)
		connectURL := fmt.Sprintf("%s/auth/%s/start?t=%s", base, provider, linkToken)

		setMobileHeaders(w)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"provider": provider,
			"url":      connectURL,
		})
	})

	// POST /api/mobile/connect/secret — verifies & encrypts API keys / PATs directly into Sentinel Vault.
	mux.HandleFunc("POST /api/mobile/connect/secret", func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireMobileUser(w, r)
		if !ok {
			return
		}
		if userID == store.DemoReviewerUserID {
			writeMobileError(w, http.StatusForbidden, "External connectors are disabled in Demo Reviewer mode")
			return
		}
		if vault == nil {
			writeMobileError(w, http.StatusServiceUnavailable, "Encrypted vault is unavailable")
			return
		}
		var req struct {
			Provider string `json:"provider"`
			Secret   string `json:"secret"`
			Tier     string `json:"tier"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&req); err != nil {
			writeMobileError(w, http.StatusBadRequest, "Invalid JSON payload")
			return
		}
		provider := strings.ToLower(strings.TrimSpace(req.Provider))
		secret := strings.TrimSpace(req.Secret)
		tier := strings.ToLower(strings.TrimSpace(req.Tier))
		spec, known := findMobileConnectorSpec(provider)
		isDynamicOrTemplate := false
		var customLabel string
		if !known {
			if tpl, ok := tools.FindBuiltinConnectorTemplate(provider); ok {
				isDynamicOrTemplate = true
				customLabel = tpl.Name
			} else if userStore != nil {
				if customSpec, cErr := userStore.GetCustomConnector(r.Context(), userID, provider); cErr == nil && customSpec != nil {
					isDynamicOrTemplate = true
					customLabel = customSpec.Name
				}
			}
			if !isDynamicOrTemplate {
				writeMobileError(w, http.StatusBadRequest, "Unsupported integration provider")
				return
			}
		} else if !spec.SupportsSecretFallback {
			writeMobileError(w, http.StatusBadRequest, "This integration connects via browser OAuth")
			return
		}
		if secret == "" {
			writeMobileError(w, http.StatusBadRequest, "Please enter a valid token or API key")
			return
		}

		vaultKey := provider
		accountLabel := spec.Label + " connected"
		if isDynamicOrTemplate {
			vaultKey = tools.CustomVaultProviderKey(provider)
			accountLabel = customLabel + " connected"
			if botSession != nil && botSession.GetToolManager() != nil {
				verifiedLabel, vErr := botSession.GetToolManager().VerifyCustomConnectorSecret(r.Context(), userID, provider, secret)
				if vErr != nil {
					writeMobileError(w, http.StatusBadRequest, vErr.Error())
					return
				}
				if verifiedLabel != "" {
					accountLabel = verifiedLabel
				}
			}
		} else if botSession != nil && botSession.GetToolManager() != nil {
			verifiedLabel, vErr := botSession.GetToolManager().VerifyConnectorSecret(r.Context(), provider, secret)
			if vErr != nil {
				writeMobileError(w, http.StatusBadRequest, vErr.Error())
				return
			}
			if verifiedLabel != "" {
				accountLabel = verifiedLabel
			}
		}

		tokType := "api_key"
		scopeVal := tier
		if provider == "github" {
			tokType = "pat"
			scopeVal = accountLabel
		} else if isDynamicOrTemplate {
			scopeVal = accountLabel
		} else if scopeVal != "economy" && scopeVal != "max" {
			scopeVal = "balanced"
		}

		if err := vault.StoreOAuthToken(r.Context(), userID, vaultKey, &sentinel.OAuthTokenData{
			AccessToken: secret,
			TokenType:   tokType,
			Scope:       scopeVal,
		}); err != nil {
			writeMobileError(w, http.StatusInternalServerError, "Failed to save encrypted credential")
			return
		}
		if botSession != nil && !isDynamicOrTemplate {
			go botSession.OnUserOAuthConnected(userID, provider)
		}

		setMobileHeaders(w)
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"provider":      provider,
			"connected":     true,
			"account_label": accountLabel,
			"tier":          scopeVal,
		})
	})

	// POST /api/mobile/disconnect — removes stored connector credentials from Sentinel Vault.
	mux.HandleFunc("POST /api/mobile/disconnect", func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireMobileUser(w, r)
		if !ok {
			return
		}
		if vault == nil {
			writeMobileError(w, http.StatusServiceUnavailable, "Encrypted vault is unavailable")
			return
		}
		var req struct {
			Provider string `json:"provider"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
			writeMobileError(w, http.StatusBadRequest, "Invalid JSON payload")
			return
		}
		provider := strings.ToLower(strings.TrimSpace(req.Provider))
		vaultKey := provider
		if _, known := findMobileConnectorSpec(provider); !known {
			_, isTpl := tools.FindBuiltinConnectorTemplate(provider)
			var isCustom bool
			if !isTpl && userStore != nil {
				if cSpec, cErr := userStore.GetCustomConnector(r.Context(), userID, provider); cErr == nil && cSpec != nil {
					isCustom = true
				}
			}
			if !isTpl && !isCustom {
				writeMobileError(w, http.StatusBadRequest, "Unknown provider")
				return
			}
			vaultKey = tools.CustomVaultProviderKey(provider)
		}
		if err := vault.StoreOAuthToken(r.Context(), userID, vaultKey, &sentinel.OAuthTokenData{}); err != nil {
			writeMobileError(w, http.StatusInternalServerError, "Failed to disconnect integration")
			return
		}
		setMobileHeaders(w)
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"provider":  provider,
			"connected": false,
		})
	})

	// POST /api/mobile/web/step — decides one lightweight DOM/hybrid action for Android's on-device WebView agent.
	mux.HandleFunc("POST /api/mobile/web/step", func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireMobileUser(w, r)
		if !ok {
			return
		}
		if botSession == nil {
			writeMobileError(w, http.StatusServiceUnavailable, "DUIT bot session unavailable")
			return
		}
		var req session.WebAgentStepRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20)).Decode(&req); err != nil {
			writeMobileError(w, http.StatusBadRequest, "Invalid JSON payload")
			return
		}
		dec, err := botSession.PlanWebAgentStep(r.Context(), userID, req)
		if err != nil {
			writeMobileError(w, http.StatusBadRequest, err.Error())
			return
		}
		setMobileHeaders(w)
		_ = json.NewEncoder(w).Encode(dec)
	})

	// POST /api/mobile/account/delete — permanently wipes the authenticated user's data and revokes active tokens.
	// Special case: demo_reviewer is wiped + revoked (old tokens 401), then re-seeded so subsequent Play reviews work.
	mux.HandleFunc("POST /api/mobile/account/delete", func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireMobileUser(w, r)
		if !ok {
			return
		}
		log.Printf("[DUIT Mobile] Deleting account user_id=%s", userID)
		if userStore != nil {
			_, _ = userStore.RevokeMobileTokens(r.Context(), userID, time.Now().UTC())
			if err := userStore.DeleteUserAccount(r.Context(), userID); err != nil {
				writeMobileError(w, http.StatusInternalServerError, "Failed to delete user data")
				return
			}
			if userID == store.DemoReviewerUserID {
				if err := userStore.SeedDemoReviewer(r.Context()); err != nil {
					log.Printf("[DUIT Mobile] Failed reseeding demo_reviewer after delete: %v", err)
				}
			}
		}
		if botSession != nil {
			botSession.ClearUserRuntimeState(userID)
		}
		setMobileHeaders(w)
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"deleted": true,
			"user_id": userID,
		})
	})
}

func parseMobileSinceCursor(raw string) time.Time {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC()
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UTC()
	}
	return time.Time{}
}

func resolveMobileBaseURL(cfg *config.Config, botSession *session.DefaultBotSession) string {
	if botSession != nil {
		if u := strings.TrimRight(strings.TrimSpace(botSession.GetBaseURL()), "/"); u != "" {
			return u
		}
	}
	if cfg != nil && strings.TrimSpace(cfg.BaseURL) != "" {
		return strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	}
	if cfg != nil && cfg.PortRelay > 0 {
		return fmt.Sprintf("http://127.0.0.1:%d", cfg.PortRelay)
	}
	return "http://127.0.0.1:5122"
}

func digitsOnlyPhone(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func mobileSigningKey(cfg *config.Config) ([]byte, error) {
	if cfg == nil {
		return nil, fmt.Errorf("config missing")
	}
	parts := []string{
		strings.TrimSpace(cfg.SessionEncryptionKey),
		strings.TrimSpace(cfg.AdminDashboardSecret),
		strings.TrimSpace(cfg.GatewaySharedSecret),
	}
	joined := strings.Join(parts, "|")
	if strings.Trim(joined, "|") == "" {
		return nil, fmt.Errorf("no signing secret configured")
	}
	sum := sha256.Sum256([]byte("duit-mobile-v1:" + joined))
	return sum[:], nil
}

func signMobileToken(cfg *config.Config, claims mobileSessionClaims) (string, error) {
	key, err := mobileSigningKey(cfg)
	if err != nil {
		return "", err
	}
	payloadBytes, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	payloadEnc := base64.RawURLEncoding.EncodeToString(payloadBytes)
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(payloadEnc))
	sigEnc := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return payloadEnc + "." + sigEnc, nil
}

func verifyMobileToken(cfg *config.Config, token string, now time.Time) (*mobileSessionClaims, error) {
	key, err := mobileSigningKey(cfg)
	if err != nil {
		return nil, err
	}
	parts := strings.Split(token, ".")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return nil, fmt.Errorf("malformed token")
	}
	sigBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, fmt.Errorf("invalid signature encoding")
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(parts[0]))
	if !hmac.Equal(sigBytes, mac.Sum(nil)) {
		return nil, fmt.Errorf("invalid signature")
	}
	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, fmt.Errorf("invalid payload encoding")
	}
	var claims mobileSessionClaims
	if err := json.Unmarshal(payloadBytes, &claims); err != nil {
		return nil, fmt.Errorf("invalid claims json")
	}
	if claims.Exp > 0 && now.Unix() > claims.Exp {
		return nil, fmt.Errorf("token expired")
	}
	return &claims, nil
}

func collectMobilePendingCards(botSession *session.DefaultBotSession, userID string) []mobilePendingCard {
	if botSession == nil || botSession.GetConfirmationManager() == nil {
		return []mobilePendingCard{}
	}
	cm := botSession.GetConfirmationManager()
	raw := cm.ListPendingActions(userID)
	out := make([]mobilePendingCard, 0, len(raw))
	for _, act := range raw {
		if act == nil || act.Consumed {
			continue
		}
		out = append(out, mobilePendingCard{
			ShortCode:    act.ShortCode,
			ToolName:     act.ToolName,
			Summary:      sentinel.FormatPendingActionSummary(act),
			CardText:     cm.FormatConfirmationCard(act),
			TrustTainted: act.TrustTainted,
			ExpiresAt:    act.ExpiresAt.Unix(),
		})
	}
	return out
}

func collectMobileConnections(ctx context.Context, vault *sentinel.Vault, userStore *store.Store, botSession *session.DefaultBotSession, userID string) []mobileConnectionDTO {
	isDemo := userID == store.DemoReviewerUserID
	var tm = func() interface{ OAuthProviderEnabled(string) bool } {
		if botSession != nil && botSession.GetToolManager() != nil {
			return botSession.GetToolManager()
		}
		return nil
	}()

	out := make([]mobileConnectionDTO, 0, len(mobileConnectorCatalog)+12)
	seen := make(map[string]bool)
	for _, spec := range mobileConnectorCatalog {
		seen[spec.Provider] = true
		connected := false
		if !isDemo && vault != nil {
			if tok, err := vault.RetrieveOAuthToken(ctx, userID, spec.Provider); err == nil && tok != nil && tok.AccessToken != "" {
				connected = true
			}
		}
		oauthConfigured := !isDemo && tm != nil && tm.OAuthProviderEnabled(spec.Provider)
		enabled := !isDemo && (spec.AlwaysCore || oauthConfigured)
		authMode := spec.AuthMode
		if authMode == "" {
			authMode = "oauth"
		}
		if spec.Provider == "github" && oauthConfigured {
			authMode = "oauth"
		}
		out = append(out, mobileConnectionDTO{
			Provider:       spec.Provider,
			Label:          spec.Label,
			Description:    spec.Description,
			Category:       spec.Category,
			AccentHex:      spec.AccentHex,
			AuthMode:       authMode,
			SetupHint:      spec.SetupHint,
			SetupURL:       spec.SetupURL,
			KeyPlaceholder: spec.KeyPlaceholder,
			SupportsTier:   spec.SupportsTier,
			Connected:      connected,
			Enabled:        enabled,
		})
	}

	// Merge dynamic user-described connectors first so custom workflows appear immediately in Integrations.
	if userStore != nil {
		if customSpecs, err := userStore.ListCustomConnectors(ctx, userID); err == nil {
			for _, cs := range customSpecs {
				if cs == nil || seen[cs.ID] {
					continue
				}
				seen[cs.ID] = true
				connected := cs.AuthType == "none"
				if vault != nil && cs.AuthType != "none" {
					if tok, tErr := vault.RetrieveOAuthToken(ctx, userID, tools.CustomVaultProviderKey(cs.ID)); tErr == nil && tok != nil && tok.AccessToken != "" {
						connected = true
					}
				}
				hint := cs.SecretKeyHint
				if hint == "" {
					hint = "Paste your API key or token for " + cs.Name
				}
				desc := cs.Description
				if desc == "" {
					desc = cs.BaseURL
				}
				out = append(out, mobileConnectionDTO{
					Provider:       cs.ID,
					Label:          cs.Name,
					Description:    desc,
					Category:       "Custom",
					AccentHex:      "#F59E0B",
					AuthMode:       "secret",
					SetupHint:      hint,
					KeyPlaceholder: "API key or token...",
					Connected:      connected && !isDemo,
					Enabled:        !isDemo,
				})
			}
		}
	}

	// Merge curated instant templates (Discord, Stripe, HubSpot, Airtable, Asana, Figma, Vercel, Cloudflare, Resend).
	templateColors := map[string]struct{ cat, hex string }{
		"discord":    {"Community", "#5865F2"},
		"stripe":     {"Commerce", "#635BFF"},
		"hubspot":    {"CRM", "#FF7A59"},
		"airtable":   {"Workspace", "#FCB400"},
		"asana":      {"Workspace", "#F06A6A"},
		"figma":      {"Design", "#A259FF"},
		"vercel":     {"Engineering", "#E2E8F0"},
		"cloudflare": {"Engineering", "#F38020"},
		"resend":     {"Communication", "#10B981"},
	}
	for _, tpl := range tools.BuiltinConnectorTemplates() {
		if seen[tpl.ID] {
			continue
		}
		seen[tpl.ID] = true
		connected := false
		if !isDemo && vault != nil {
			if tok, tErr := vault.RetrieveOAuthToken(ctx, userID, tools.CustomVaultProviderKey(tpl.ID)); tErr == nil && tok != nil && tok.AccessToken != "" {
				connected = true
			}
		}
		meta := templateColors[tpl.ID]
		if meta.cat == "" {
			meta.cat = "Apps"
			meta.hex = "#F59E0B"
		}
		out = append(out, mobileConnectionDTO{
			Provider:       tpl.ID,
			Label:          tpl.Name,
			Description:    tpl.Description,
			Category:       meta.cat,
			AccentHex:      meta.hex,
			AuthMode:       "secret",
			SetupHint:      tpl.SetupHint,
			SetupURL:       tpl.SetupURL,
			KeyPlaceholder: tpl.Placeholder,
			Connected:      connected,
			Enabled:        !isDemo,
		})
	}
	return out
}

func splitReplyForMobile(raw string) (clean string, reaction string, bubbles []string) {
	if matches := mobileReactTagRegex.FindStringSubmatch(raw); len(matches) > 0 {
		reaction = strings.TrimSuffix(strings.TrimPrefix(matches[0], "[REACT:"), "]")
		raw = mobileReactTagRegex.ReplaceAllString(raw, "")
	}
	parts := strings.Split(raw, "|||")
	for _, p := range parts {
		t := strings.TrimSpace(p)
		if t != "" {
			bubbles = append(bubbles, t)
		}
	}
	clean = strings.TrimSpace(strings.Join(bubbles, "\n\n"))
	return clean, reaction, bubbles
}
