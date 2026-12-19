package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"duit.company/relay/internal/admin"
	"duit.company/relay/internal/bridge"
	"duit.company/relay/internal/companion"
	"duit.company/relay/internal/config"
	"duit.company/relay/internal/daemon"
	"duit.company/relay/internal/guard"
	"duit.company/relay/internal/sentinel"
	"duit.company/relay/internal/session"
	"duit.company/relay/internal/store"
	_ "github.com/go-sql-driver/mysql"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/store/sqlstore"
	_ "modernc.org/sqlite" // Pure-Go SQLite driver for CGO_ENABLED=0 ARM cross-compilation
)

func init() {
	// Lock process timezone to Indian Standard Time (IST, UTC+05:30)
	time.Local = time.FixedZone("IST", 5*3600+1800)
	_ = os.Setenv("TZ", "Asia/Kolkata")

	// Set SSL_CERT_FILE for Android/Termux if not configured
	if os.Getenv("SSL_CERT_FILE") == "" {
		certPaths := []string{
			"/data/data/com.termux/files/usr/etc/tls/cert.pem",
			"/data/data/com.termux/files/usr/var/lib/proot-distro/containers/debian/rootfs/etc/ssl/certs/ca-certificates.crt",
			"/etc/ssl/certs/ca-certificates.crt",
		}
		for _, cp := range certPaths {
			if _, err := os.Stat(cp); err == nil {
				_ = os.Setenv("SSL_CERT_FILE", cp)
				break
			}
		}
	}

	// Configure resilient UDP -> TCP -> DNS-over-HTTPS (:443) resolver with caching so network switches
	// or Wi-Fi firewalls blocking UDP/TCP port 53 never break TiDB, Meta AI, Google APIs, or WhatsApp.
	config.InstallResilientDNS()
}

func main() {
	for _, arg := range os.Args[1:] {
		if arg == "--help" || arg == "-h" || arg == "help" {
			fmt.Println("DUIT Core - Autonomous WhatsApp AI Chief of Staff (Go/ARMv7)")
			fmt.Println("Usage: duit-core [flags]")
			fmt.Println("  Listens on 0.0.0.0:5122 (Cloudflare Tunnel ingress)")
			fmt.Println("  Health endpoint: GET /health (returns 200 OK)")
			fmt.Println("  Services: WhatsApp Bot Session (whatsmeow), TiDB Cloud Auth Gating, Meta AI")
			os.Exit(0)
		}
	}

	// Ensure working directory is set to app root if .env is found in standard paths
	if exe, err := os.Executable(); err == nil {
		exeDir := filepath.Dir(exe)
		if _, err := os.Stat(filepath.Join(exeDir, ".env")); err == nil {
			_ = os.Chdir(exeDir)
		}
	}
	if _, err := os.Stat("/data/data/com.termux/files/usr/var/lib/proot-distro/containers/debian/rootfs/root/duit_app/.env"); err == nil {
		_ = os.Chdir("/data/data/com.termux/files/usr/var/lib/proot-distro/containers/debian/rootfs/root/duit_app")
	} else if _, err := os.Stat("/root/duit_app/.env"); err == nil {
		_ = os.Chdir("/root/duit_app")
	}

	log.Println("[DUIT Relay] Starting WhatsApp Relay Plane...")
	ensureLocalEnvKeys()

	cfg, err := config.LoadFromEnv()
	if err != nil {
		log.Fatalf("[DUIT Relay] Fatal configuration error: %v", err)
	}

	rateLimiter := guard.NewSlidingWindowLimiter(guard.DefaultRateLimit, guard.DefaultWindow, true)
	defer rateLimiter.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// 1. Initialize TiDB Cloud MySQL Store (or In-Memory fallback if DSN is omitted)
	var userStore *store.Store
	if cfg.TiDBDSN != "" {
		log.Println("[DUIT Relay] Connecting to TiDB Cloud MySQL...")
		db, err := sql.Open("mysql", cfg.TiDBDSN)
		if err != nil {
			log.Fatalf("[DUIT Relay] Failed to open TiDB connection: %v", err)
		}
		db.SetMaxOpenConns(10)
		db.SetMaxIdleConns(5)
		db.SetConnMaxIdleTime(25 * time.Second)
		db.SetConnMaxLifetime(3 * time.Minute)

		pingCtx, pingCancel := context.WithTimeout(ctx, 12*time.Second)
		if err := db.PingContext(pingCtx); err != nil {
			log.Printf("[DUIT Relay] Warning: TiDB Ping failed: %v", err)
		} else {
			log.Println("[DUIT Relay] Connected to TiDB successfully")
		}
		pingCancel()

		userStore = store.NewStore(db, store.DefaultTiDBPoolConfig(cfg.TiDBDSN))
		userStore.SetPrimaryPhone(cfg.PrimaryUserPhone)
	} else {
		log.Println("[DUIT Relay] TIDB_DSN not provided; running with in-memory user store")
		userStore = store.NewInMemoryStore()
		userStore.SetPrimaryPhone(cfg.PrimaryUserPhone)
	}

	// Ensure persistent schemas exist in TiDB Cloud (usage, approvals, vault, turns, fastagent_users)
	schemaCtx, schemaCancel := context.WithTimeout(ctx, 20*time.Second)
	if err := userStore.EnsureSchemas(schemaCtx); err != nil {
		log.Printf("[DUIT Relay] Warning: TiDB schema migration: %v", err)
	} else {
		log.Println("[DUIT Relay] Verified TiDB persistent schemas (usage, approvals, vault, turns, fastagent_users)")
	}
	schemaCancel()

	// Auto-bootstrap ADMIN_PHONE as ACTIVE in fastagent_users
	adminPhone := cfg.AdminPhone
	if adminPhone == "" {
		adminPhone = cfg.PrimaryUserPhone
	}
	bootCtx, bootCancel := context.WithTimeout(ctx, 10*time.Second)
	if err := userStore.BootstrapAdminUser(bootCtx, adminPhone); err != nil {
		log.Printf("[DUIT Relay] Warning: Failed to bootstrap admin user: %v", err)
	} else {
		log.Printf("[DUIT Relay] Bootstrapped admin user %s as ACTIVE in fastagent_users", adminPhone)
	}
	bootCancel()

	// 2. Initialize Pure-Go SQLite Container for whatsmeow Device Storage
	log.Println("[DUIT Relay] Initializing persistent device store (pure-Go SQLite)...")
	container, err := sqlstore.New(ctx, "sqlite", "file:duit_device.db?_pragma=foreign_keys(1)", nil)
	if err != nil {
		log.Fatalf("[DUIT Relay] Failed to initialize device store container: %v", err)
	}

	deviceStore, err := session.MigrateFromBaileysIfAvailable(ctx, container)
	if err != nil {
		log.Fatalf("[DUIT Relay] Failed to load/migrate device store: %v", err)
	}

	client := whatsmeow.NewClient(deviceStore, nil)
	brainClient := bridge.NewBrainClient(cfg.BrainURL, cfg.GatewaySharedSecret, 10*time.Second)

	session.SetPromptBundleVersion(cfg.PromptBundleVersion)
	log.Printf("[DUIT Relay] Active prompt bundle_version=%s", session.GetPromptBundleVersion())
	botSession := session.NewDefaultBotSession(client, brainClient, userStore)
	botSession.SetBundleIdleTTL(cfg.SessionBundleIdleTTL)
	metaClient := session.NewMetaChatClient(cfg.MetaAPIKey, cfg.MetaBaseURL)
	metaClient.SetModels(cfg.MetaModel, cfg.MetaFastModel)
	botSession.SetMetaClient(metaClient)
	botSession.SetBaseURL(cfg.BaseURL)
	botSession.SetAdminPhone(adminPhone)
	botSession.SetGoogleCredentials(cfg.GoogleClientID, cfg.GoogleClientSecret)
	if botSession.GetBudgetManager() != nil && cfg.DefaultUserDailyBudgetUSD > 0 {
		botSession.GetBudgetManager().SetDefaultCap(cfg.DefaultUserDailyBudgetUSD)
		log.Printf("[DUIT Relay] Configured baseline user daily budget cap: $%.2f/day", cfg.DefaultUserDailyBudgetUSD)
	}

	// Load all persistent user budget caps from TiDB
	if userStore != nil && botSession.GetBudgetManager() != nil {
		capCtx, capCancel := context.WithTimeout(ctx, 8*time.Second)
		customCaps, err := userStore.GetAllUserBudgetCaps(capCtx)
		capCancel()
		if err == nil && len(customCaps) > 0 {
			for uid, capVal := range customCaps {
				botSession.GetBudgetManager().SetUserCap(uid, capVal)
				log.Printf("[DUIT Relay] Rehydrated user custom cap: %s = $%.2f/day", uid, capVal)
			}
		}
	}

	// Initialize Sentinel AES-256-GCM Vault if encryption key is configured
	var vault *sentinel.Vault
	if cfg.TokenEncryptionKey != "" {
		v, err := sentinel.NewVaultFromSecret(cfg.TokenEncryptionKey)
		if err != nil {
			log.Fatalf("[DUIT Relay] Failed to initialize Sentinel vault: %v", err)
		}
		vault = v
		log.Println("[DUIT Relay] Initialized Sentinel AES-256-GCM Vault successfully")
		botSession.SetVault(vault)
	}
	if vault == nil && (cfg.GoogleClientID != "" || cfg.LinkedInClientID != "" || cfg.GitHubClientID != "" || cfg.NotionClientID != "" || cfg.SlackClientID != "" || cfg.LinearClientID != "" || cfg.JiraClientID != "" || cfg.ZohoClientID != "") {
		log.Fatalf("[DUIT Relay] TOKEN_ENCRYPTION_KEY is missing/invalid but OAuth providers are configured; refusing to start")
	}
	botSession.GetToolManager().SetEnabledOAuthProviders(map[string]bool{
		"github":      cfg.GitHubClientID != "" && cfg.GitHubClientSecret != "",
		"notion":      cfg.NotionClientID != "" && cfg.NotionClientSecret != "",
		"slack":       cfg.SlackClientID != "" && cfg.SlackClientSecret != "",
		"linear":      cfg.LinearClientID != "" && cfg.LinearClientSecret != "",
		"jira":        cfg.JiraClientID != "" && cfg.JiraClientSecret != "",
		"zoho":        cfg.ZohoClientID != "" && cfg.ZohoClientSecret != "",
		"producthunt": true,
	})
	botSession.GetToolManager().SetExternalOAuthCredentials(map[string][2]string{
		"github": {cfg.GitHubClientID, cfg.GitHubClientSecret},
		"notion": {cfg.NotionClientID, cfg.NotionClientSecret},
		"slack":  {cfg.SlackClientID, cfg.SlackClientSecret},
		"linear": {cfg.LinearClientID, cfg.LinearClientSecret},
		"jira":   {cfg.JiraClientID, cfg.JiraClientSecret},
		"zoho":   {cfg.ZohoClientID, cfg.ZohoClientSecret},
	})
	botSession.GetToolManager().SetTravelCredentials(cfg.AmadeusClientID, cfg.AmadeusClientSecret, cfg.AmadeusBaseURL, cfg.DuffelAPIToken, cfg.SerpAPIKey)

	// Initialize Companion Engine (Phase 5A - Strictly Gated to Owner)
	if cfg.CompanionEnabled {
		botJIDStr := ""
		if deviceStore != nil && deviceStore.ID != nil {
			botJIDStr = deviceStore.ID.String()
		}
		compCfg := companion.EngineConfig{
			Enabled:    cfg.CompanionEnabled,
			OwnerPhone: cfg.CompanionOwnerPhone,
			DBPath:     cfg.CompanionDBPath,
			BotJID:     botJIDStr,
		}
		compEngine := companion.NewEngine(compCfg, userStore, metaClient, botSession)
		if err := compEngine.Start(ctx); err != nil {
			log.Printf("[DUIT Relay] Warning: Failed starting companion engine: %v", err)
		} else {
			botSession.SetCompanionEngine(compEngine)
			log.Printf("[DUIT Relay] Companion Engine initialized for owner %s (DB: %s)", cfg.CompanionOwnerPhone, cfg.CompanionDBPath)
		}
	}

	// Connect bot session in background
	go func() {
		log.Println("[DUIT Relay] Starting WhatsApp Bot Session...")
		if err := botSession.Start(ctx); err != nil {
			log.Printf("[DUIT Relay] WhatsApp Bot Session error: %v", err)
		}
	}()

	// Initialize and start 24/7 Proactive Daemon Scheduler
	proactiveScheduler := daemon.NewScheduler(userStore, vault, botSession, botSession.GetToolManager(), botSession.GetBudgetManager())
	proactiveScheduler.SetBriefingGenerator(metaClient.GenerateProactiveNote)
	proactiveScheduler.SetAgentJobRunner(botSession)
	go proactiveScheduler.Start(ctx)

	mux := SetupMux(cfg, userStore, botSession, vault, rateLimiter)

	bindAddr := strings.TrimSpace(os.Getenv("BIND_ADDR"))
	if bindAddr == "" {
		host := "127.0.0.1"
		if strings.EqualFold(strings.TrimSpace(os.Getenv("ALLOW_LAN")), "true") || strings.TrimSpace(os.Getenv("ALLOW_LAN")) == "1" {
			host = "0.0.0.0"
		}
		bindAddr = fmt.Sprintf("%s:%d", host, cfg.PortRelay)
	}

	server := &http.Server{
		Addr:         bindAddr,
		Handler:      mux,
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 120 * time.Second,
		IdleTimeout:  120 * time.Second,
	}

	// Server shutdown channel
	shutdownChan := make(chan os.Signal, 1)
	signal.Notify(shutdownChan, os.Interrupt, syscall.SIGTERM)

	go func() {
		log.Printf("[Do-it Relay] Listening on http://%s", bindAddr)
		log.Printf("[Do-it Setup] Open http://127.0.0.1:%d/setup to pair your WhatsApp number", cfg.PortRelay)
		if lanIP := detectLocalLANIP(); lanIP != "" && strings.HasPrefix(bindAddr, "0.0.0.0:") {
			log.Printf("[Do-it Setup] LAN URL for /setup: http://%s:%d/setup", lanIP, cfg.PortRelay)
		}
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("[DUIT Relay] HTTP server error: %v", err)
		}
	}()

	<-shutdownChan
	log.Println("[DUIT Relay] Initiating graceful shutdown...")

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer shutdownCancel()

	_ = botSession.Stop(shutdownCtx)

	if err := server.Shutdown(shutdownCtx); err != nil {
		log.Printf("[DUIT Relay] Server shutdown error: %v", err)
	}

	log.Println("[DUIT Relay] Shutdown complete.")
}

// SetupMux configures all HTTP routes with tunnel hardening and OAuth 2.0 connect handlers.
func SetupMux(
	cfg *config.Config,
	userStore *store.Store,
	botSession *session.DefaultBotSession,
	vault *sentinel.Vault,
	rateLimiter *guard.SlidingWindowLimiter,
) *http.ServeMux {
	mux := http.NewServeMux()

	waBotPhone := ""
	if botSession != nil {
		waBotPhone = botSession.GetBotPhone()
	}

	// Ingress hardening: reject any request to internal endpoints if forwarded via external Cloudflare ingress
	isExternalCFRequest := func(r *http.Request) bool {
		return r.Header.Get("CF-Connecting-IP") != "" || r.Header.Get("CF-Ray") != ""
	}

	// Health check endpoints (Port 5122 mandatory per Cloudflare tunnel specification)
	healthHandler := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"status":  "ok",
			"service": "duit",
		})
	}
	mux.HandleFunc("GET /health", healthHandler)

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		status := "ok"
		if botSession != nil && !botSession.IsConnected() {
			status = "connecting"
		}
		resp := bridge.HealthResponse{
			Status:        status,
			Service:       "duit",
			UptimeSeconds: 0,
			Timestamp:     time.Now().Unix(),
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	})

	type pkceEntry struct {
		verifier  string
		expiresAt time.Time
	}
	var googlePKCEVerifiers sync.Map

	// Reviewer-safe OAuth entry route (bypasses WhatsApp phone verification strictly when keyed with OAUTH_REVIEW_SECRET or ADMIN_DASHBOARD_SECRET)
	reviewerLimiter := NewIPRateLimiter(15, 10*time.Minute)
	mux.HandleFunc("GET /auth/google/reviewer", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		if !reviewerLimiter.Allow(getClientIP(r)) {
			http.Error(w, "Too many requests", http.StatusTooManyRequests)
			return
		}
		expectedKey := strings.TrimSpace(os.Getenv("OAUTH_REVIEW_SECRET"))
		if expectedKey == "" {
			expectedKey = strings.TrimSpace(cfg.AdminDashboardSecret)
		}
		providedKey := strings.TrimSpace(r.URL.Query().Get("key"))
		if expectedKey == "" || len(providedKey) != len(expectedKey) ||
			subtle.ConstantTimeCompare([]byte(providedKey), []byte(expectedKey)) != 1 {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		tier := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("tier")))
		if tier != "core" {
			tier = "full"
		}
		linkToken, err := userStore.CreateOAuthLink(r.Context(), "google_reviewer", "google", tier)
		if err != nil {
			http.Error(w, "Failed generating reviewer OAuth link", http.StatusInternalServerError)
			return
		}
		http.Redirect(w, r, fmt.Sprintf("/auth/google/start?t=%s", url.QueryEscape(linkToken)), http.StatusFound)
	})

	// OAuth 2.0 Connect Routes for Google and LinkedIn
	mux.HandleFunc("GET /auth/google/start", func(w http.ResponseWriter, r *http.Request) {
		// Strict defense against account fixation: reject raw ?user= parameter
		if r.URL.Query().Get("user") != "" {
			http.Error(w, "Direct user parameter is forbidden. Please request a fresh connect link in WhatsApp.", http.StatusBadRequest)
			return
		}

		linkToken := strings.TrimSpace(r.URL.Query().Get("t"))
		if linkToken == "" {
			http.Error(w, "Missing connect token parameter (?t=). Please request a new link in WhatsApp.", http.StatusBadRequest)
			return
		}

		// Prevent WhatsApp/social crawlers and prefetch engines from prematurely consuming link tokens
		if isCrawlerOrPrefetch(r) {
			renderOAuthCrawlerPreview(w, "Google Workspace", cfg.BaseURL)
			return
		}

		userID, scopeTier, err := userStore.ResolveOAuthLink(r.Context(), linkToken, "google")
		if err != nil {
			log.Printf("[DUIT OAuth] Invalid or expired link token for google: %v", err)
			http.Error(w, "Invalid or expired connect link. Please request a new link in WhatsApp.", http.StatusBadRequest)
			return
		}
		log.Printf("[DUIT OAuth] Starting Google auth for user %s (scope: %s, UA: %s)", userID, scopeTier, r.UserAgent())

		rawState, err := userStore.CreateOAuthState(r.Context(), userID, "google", scopeTier)
		if err != nil {
			log.Printf("[DUIT OAuth] Failed to generate google state: %v", err)
			http.Error(w, "Internal server error", http.StatusInternalServerError)
			return
		}

		redirectURI := fmt.Sprintf("%s/auth/google/callback", cfg.BaseURL)

		// Configure scopes: incremental authorization via include_granted_scopes=true
		// Narrowed calendar -> calendar.events (least-privilege while supporting list/create/update/delete events).
		var scope string
		if scopeTier == "full" {
			scope = "https://www.googleapis.com/auth/gmail.modify " +
				"https://www.googleapis.com/auth/calendar.events " +
				"https://www.googleapis.com/auth/drive " +
				"https://www.googleapis.com/auth/tasks " +
				"https://www.googleapis.com/auth/documents " +
				"https://www.googleapis.com/auth/spreadsheets " +
				"https://www.googleapis.com/auth/presentations " +
				"https://www.googleapis.com/auth/forms.body " +
				"https://www.googleapis.com/auth/forms.responses.readonly"
		} else {
			scope = "https://www.googleapis.com/auth/gmail.modify " +
				"https://www.googleapis.com/auth/calendar.events " +
				"https://www.googleapis.com/auth/drive " +
				"https://www.googleapis.com/auth/tasks"
		}

		var codeVerifier, codeChallenge string
		verifierBytes := make([]byte, 32)
		if _, rErr := rand.Read(verifierBytes); rErr == nil {
			codeVerifier = base64.RawURLEncoding.EncodeToString(verifierBytes)
			sum := sha256.Sum256([]byte(codeVerifier))
			codeChallenge = base64.RawURLEncoding.EncodeToString(sum[:])
			now := time.Now()
			googlePKCEVerifiers.Range(func(k, v interface{}) bool {
				if entry, ok := v.(pkceEntry); ok && now.After(entry.expiresAt) {
					googlePKCEVerifiers.Delete(k)
				}
				return true
			})
			googlePKCEVerifiers.Store(rawState, pkceEntry{verifier: codeVerifier, expiresAt: now.Add(15 * time.Minute)})
		}

		authURL := fmt.Sprintf("https://accounts.google.com/o/oauth2/v2/auth?client_id=%s&redirect_uri=%s&response_type=code&scope=%s&access_type=offline&prompt=consent&include_granted_scopes=true&state=%s",
			url.QueryEscape(cfg.GoogleClientID),
			url.QueryEscape(redirectURI),
			url.QueryEscape(scope),
			url.QueryEscape(rawState))
		if codeChallenge != "" {
			authURL += "&code_challenge=" + url.QueryEscape(codeChallenge) + "&code_challenge_method=S256"
		}

		http.Redirect(w, r, authURL, http.StatusFound)
	})

	mux.HandleFunc("GET /auth/google/callback", func(w http.ResponseWriter, r *http.Request) {
		if oauthErr := strings.TrimSpace(r.URL.Query().Get("error")); oauthErr != "" {
			http.Error(w, "Google authorization was denied or cancelled. Please try again from WhatsApp.", http.StatusBadRequest)
			return
		}
		code := strings.TrimSpace(r.URL.Query().Get("code"))
		state := strings.TrimSpace(r.URL.Query().Get("state"))
		if code == "" || state == "" {
			http.Error(w, "Missing code or state parameter", http.StatusBadRequest)
			return
		}

		userID, scopeTier, err := userStore.ValidateAndConsumeOAuthState(r.Context(), state, "google")
		if err != nil {
			log.Printf("[DUIT OAuth] Google state validation failed: %v", err)
			http.Error(w, "Invalid, expired, or already used authorization link. Please request a new link in WhatsApp.", http.StatusBadRequest)
			return
		}

		// Exchange authorization code for tokens
		tokenEndpoint := "https://oauth2.googleapis.com/token"
		form := url.Values{
			"code":          {code},
			"client_id":     {cfg.GoogleClientID},
			"client_secret": {cfg.GoogleClientSecret},
			"redirect_uri":  {fmt.Sprintf("%s/auth/google/callback", cfg.BaseURL)},
			"grant_type":    {"authorization_code"},
		}
		if rawEntry, loaded := googlePKCEVerifiers.LoadAndDelete(state); loaded {
			if entry, ok := rawEntry.(pkceEntry); ok && entry.verifier != "" && time.Now().Before(entry.expiresAt) {
				form.Set("code_verifier", entry.verifier)
			}
		}

		tokenReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, tokenEndpoint, strings.NewReader(form.Encode()))
		if err != nil {
			http.Error(w, "Failed to create token request", http.StatusInternalServerError)
			return
		}
		tokenReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")

		client := &http.Client{Timeout: 10 * time.Second}
		resp, err := client.Do(tokenReq)
		if err != nil {
			log.Printf("[DUIT OAuth] Google token exchange request failed: %v", err)
			http.Error(w, "Google token exchange failed", http.StatusInternalServerError)
			return
		}
		defer resp.Body.Close()

		bodyBytes, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			log.Printf("[DUIT OAuth] Google token response (HTTP %d): %s", resp.StatusCode, string(bodyBytes))
			http.Error(w, "Google authorization exchange rejected", http.StatusBadRequest)
			return
		}

		var tokResp struct {
			AccessToken  string `json:"access_token"`
			RefreshToken string `json:"refresh_token"`
			ExpiresIn    int    `json:"expires_in"`
			TokenType    string `json:"token_type"`
			Scope        string `json:"scope"`
		}
		if err := json.Unmarshal(bodyBytes, &tokResp); err != nil {
			http.Error(w, "Failed to parse Google response", http.StatusInternalServerError)
			return
		}

		if vault == nil {
			log.Printf("[DUIT OAuth] Vault not initialized; cannot store Google token for user %s", userID)
			http.Error(w, "Connection failed: server storage unavailable. Please try again later.", http.StatusInternalServerError)
			return
		}
		oauthData := &sentinel.OAuthTokenData{
			AccessToken:  tokResp.AccessToken,
			RefreshToken: tokResp.RefreshToken,
			TokenType:    tokResp.TokenType,
			ExpiresIn:    tokResp.ExpiresIn,
			ExpiresAt:    time.Now().Add(time.Duration(tokResp.ExpiresIn) * time.Second),
			Scope:        tokResp.Scope,
		}
		if err := vault.StoreOAuthToken(r.Context(), userID, "google", oauthData); err != nil {
			log.Printf("[DUIT OAuth] Failed to store encrypted Google token in vault: %v", err)
			http.Error(w, "Connection failed while saving your Google account. Please try again.", http.StatusInternalServerError)
			return
		}
		log.Printf("[DUIT OAuth] Google OAuth token securely stored in Vault for user %s (tier: %s)", userID, scopeTier)

		// Send WhatsApp confirmation & run immediate initial workspace discovery + proactive help check-in
		if botSession != nil && !strings.HasPrefix(userID, "google_reviewer") {
			go func() {
				sendCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				var msg string
				if scopeTier == "full" {
					msg = "Google Workspace (Full) connected successfully. Access enabled for Gmail, Calendar, Drive, Tasks, Docs, Sheets, Slides, and Forms."
				} else {
					msg = "Google Account connected successfully. Access enabled for Gmail, Calendar, Drive, and Tasks."
				}
				_, _ = botSession.SendMessage(sendCtx, userID, msg, "")
				botSession.OnUserOAuthConnected(userID, "google")
			}()
		}

		badge := "Gmail · Calendar · Drive · Tasks"
		if scopeTier == "full" {
			badge = "Gmail · Calendar · Drive · Docs · Sheets · Slides · Forms · Tasks"
		}
		renderAuthSuccessPage(w, AuthPageConfig{
			Title:       "Google Connected",
			ServiceName: "Google Workspace",
			Description: "Your Google Workspace account is now securely connected to DUIT.",
			BadgeText:   badge,
			BotPhone:    waBotPhone,
		})
	})

	mux.HandleFunc("GET /auth/linkedin/start", func(w http.ResponseWriter, r *http.Request) {
		// Strict defense against account fixation: reject raw ?user= parameter
		if r.URL.Query().Get("user") != "" {
			http.Error(w, "Direct user parameter is forbidden. Please request a fresh connect link in WhatsApp.", http.StatusBadRequest)
			return
		}

		linkToken := strings.TrimSpace(r.URL.Query().Get("t"))
		if linkToken == "" {
			http.Error(w, "Missing connect token parameter (?t=). Please request a new link in WhatsApp.", http.StatusBadRequest)
			return
		}

		// Prevent WhatsApp/social crawlers and prefetch engines from prematurely consuming link tokens
		if isCrawlerOrPrefetch(r) {
			renderOAuthCrawlerPreview(w, "LinkedIn", cfg.BaseURL)
			return
		}

		userID, scopeTier, err := userStore.ResolveOAuthLink(r.Context(), linkToken, "linkedin")
		if err != nil {
			log.Printf("[DUIT OAuth] Invalid or expired link token for linkedin: %v", err)
			http.Error(w, "Invalid or expired connect link. Please request a new link in WhatsApp.", http.StatusBadRequest)
			return
		}
		log.Printf("[DUIT OAuth] Starting LinkedIn auth for user %s (scope: %s, UA: %s)", userID, scopeTier, r.UserAgent())

		rawState, err := userStore.CreateOAuthState(r.Context(), userID, "linkedin", scopeTier)
		if err != nil {
			log.Printf("[DUIT OAuth] Failed to generate linkedin state: %v", err)
			http.Error(w, "Internal server error", http.StatusInternalServerError)
			return
		}

		redirectURI := fmt.Sprintf("%s/auth/linkedin/callback", cfg.BaseURL)
		scope := "openid profile email w_member_social"
		authURL := fmt.Sprintf("https://www.linkedin.com/oauth/v2/authorization?response_type=code&client_id=%s&redirect_uri=%s&state=%s&scope=%s",
			url.QueryEscape(cfg.LinkedInClientID),
			url.QueryEscape(redirectURI),
			url.QueryEscape(rawState),
			url.QueryEscape(scope))

		http.Redirect(w, r, authURL, http.StatusFound)
	})

	mux.HandleFunc("GET /auth/linkedin/callback", func(w http.ResponseWriter, r *http.Request) {
		code := strings.TrimSpace(r.URL.Query().Get("code"))
		state := strings.TrimSpace(r.URL.Query().Get("state"))
		if code == "" || state == "" {
			http.Error(w, "Missing code or state parameter", http.StatusBadRequest)
			return
		}

		userID, _, err := userStore.ValidateAndConsumeOAuthState(r.Context(), state, "linkedin")
		if err != nil {
			log.Printf("[DUIT OAuth] LinkedIn state validation failed: %v", err)
			http.Error(w, "Invalid, expired, or already used authorization link. Please request a new link in WhatsApp.", http.StatusBadRequest)
			return
		}

		tokenEndpoint := "https://www.linkedin.com/oauth/v2/accessToken"
		form := url.Values{
			"code":          {code},
			"client_id":     {cfg.LinkedInClientID},
			"client_secret": {cfg.LinkedInClientSecret},
			"redirect_uri":  {fmt.Sprintf("%s/auth/linkedin/callback", cfg.BaseURL)},
			"grant_type":    {"authorization_code"},
		}

		tokenReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, tokenEndpoint, strings.NewReader(form.Encode()))
		if err != nil {
			http.Error(w, "Failed to create token request", http.StatusInternalServerError)
			return
		}
		tokenReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")

		client := &http.Client{Timeout: 10 * time.Second}
		resp, err := client.Do(tokenReq)
		if err != nil {
			log.Printf("[DUIT OAuth] LinkedIn token exchange request failed: %v", err)
			http.Error(w, "LinkedIn token exchange failed", http.StatusInternalServerError)
			return
		}
		defer resp.Body.Close()

		bodyBytes, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			log.Printf("[DUIT OAuth] LinkedIn token response (HTTP %d): %s", resp.StatusCode, string(bodyBytes))
			http.Error(w, "LinkedIn authorization exchange rejected", http.StatusBadRequest)
			return
		}

		var tokResp struct {
			AccessToken  string `json:"access_token"`
			RefreshToken string `json:"refresh_token"`
			ExpiresIn    int    `json:"expires_in"`
			TokenType    string `json:"token_type"`
			Scope        string `json:"scope"`
		}
		if err := json.Unmarshal(bodyBytes, &tokResp); err != nil {
			http.Error(w, "Failed to parse LinkedIn response", http.StatusInternalServerError)
			return
		}

		if vault == nil {
			log.Printf("[DUIT OAuth] Vault not initialized; cannot store LinkedIn token for user %s", userID)
			http.Error(w, "Connection failed: server storage unavailable. Please try again later.", http.StatusInternalServerError)
			return
		}
		oauthData := &sentinel.OAuthTokenData{
			AccessToken:  tokResp.AccessToken,
			RefreshToken: tokResp.RefreshToken,
			TokenType:    tokResp.TokenType,
			ExpiresIn:    tokResp.ExpiresIn,
			ExpiresAt:    time.Now().Add(time.Duration(tokResp.ExpiresIn) * time.Second),
			Scope:        tokResp.Scope,
		}
		if err := vault.StoreOAuthToken(r.Context(), userID, "linkedin", oauthData); err != nil {
			log.Printf("[DUIT OAuth] Failed to store encrypted LinkedIn token in vault: %v", err)
			http.Error(w, "Connection failed while saving your LinkedIn account. Please try again.", http.StatusInternalServerError)
			return
		}
		log.Printf("[DUIT OAuth] LinkedIn OAuth token securely stored in Vault for user %s", userID)

		if botSession != nil {
			go func() {
				sendCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_, _ = botSession.SendMessage(sendCtx, userID, "LinkedIn Account connected successfully. Post publishing enabled.", "")
				botSession.OnUserOAuthConnected(userID, "linkedin")
			}()
		}

		renderAuthSuccessPage(w, AuthPageConfig{
			Title:       "LinkedIn Connected",
			ServiceName: "LinkedIn",
			Description: "Your LinkedIn Account is now connected to DUIT.",
			BadgeText:   "Profile · Content Publishing",
			BotPhone:    waBotPhone,
		})
	})

	registerAdditionalOAuthRoutes(mux, cfg, userStore, vault, botSession, waBotPhone)
	registerSetupRoutes(mux, cfg, userStore, botSession)

	// Internal send handler from Brain (:8000) -> Relay (:5122)
	mux.HandleFunc("POST /internal/send", func(w http.ResponseWriter, r *http.Request) {
		if isExternalCFRequest(r) {
			log.Printf("[DUIT Ingress Guard] Blocked external Cloudflare request to /internal/send from IP: %s", r.Header.Get("CF-Connecting-IP"))
			http.Error(w, "Forbidden: External access to internal endpoints is blocked", http.StatusForbidden)
			return
		}

		secret := r.Header.Get(bridge.HeaderGatewaySecret)
		if subtle.ConstantTimeCompare([]byte(secret), []byte(cfg.GatewaySharedSecret)) != 1 {
			http.Error(w, "Unauthorized: Invalid X-Gateway-Secret", http.StatusUnauthorized)
			return
		}

		var out bridge.OutboundMessage
		if err := json.NewDecoder(r.Body).Decode(&out); err != nil {
			http.Error(w, "Malformed JSON", http.StatusBadRequest)
			return
		}

		// Apply security scrubbing
		scrubbedContent := guard.Scrub(out.Content)

		// Check rate limiter per destination phone
		if rateLimiter != nil {
			allowed, retryAfter := rateLimiter.AllowWithRetry(out.Recipient)
			if !allowed {
				w.Header().Set("Retry-After", fmt.Sprintf("%d", int(retryAfter.Seconds())))
				w.WriteHeader(http.StatusTooManyRequests)
				_ = json.NewEncoder(w).Encode(bridge.SendResponse{
					Success:   false,
					MessageID: "",
					Timestamp: time.Now().Unix(),
					Error:     fmt.Sprintf("Rate limit exceeded for recipient: retry after %v", retryAfter),
				})
				return
			}
		}

		log.Printf("[DUIT Relay] Outbound message queued for %s: %s", out.Recipient, scrubbedContent)

		if botSession == nil {
			http.Error(w, "Bot session unavailable", http.StatusServiceUnavailable)
			return
		}

		msgID, err := botSession.SendMessage(r.Context(), out.Recipient, scrubbedContent, out.ReplyToMessageID)
		if err != nil {
			log.Printf("[DUIT Relay] Send error: %v", err)
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(bridge.SendResponse{
				Success:   false,
				MessageID: "",
				Timestamp: time.Now().Unix(),
				Error:     err.Error(),
			})
			return
		}

		resp := bridge.SendResponse{
			Success:   true,
			MessageID: msgID,
			Timestamp: time.Now().Unix(),
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	})

	// Internal inbound test handler: triggers full Sentinel + Meta Responses API pipeline
	mux.HandleFunc("POST /internal/inbound", func(w http.ResponseWriter, r *http.Request) {
		if isExternalCFRequest(r) {
			log.Printf("[DUIT Ingress Guard] Blocked external Cloudflare request to /internal/inbound from IP: %s", r.Header.Get("CF-Connecting-IP"))
			http.Error(w, "Forbidden: External access to internal endpoints is blocked", http.StatusForbidden)
			return
		}

		secret := r.Header.Get(bridge.HeaderGatewaySecret)
		if subtle.ConstantTimeCompare([]byte(secret), []byte(cfg.GatewaySharedSecret)) != 1 {
			http.Error(w, "Unauthorized: Invalid X-Gateway-Secret", http.StatusUnauthorized)
			return
		}

		var req struct {
			SenderPhone string `json:"sender_phone"`
			Content     string `json:"content"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "Malformed JSON", http.StatusBadRequest)
			return
		}

		if req.SenderPhone == "" {
			req.SenderPhone = cfg.PrimaryUserPhone
			if req.SenderPhone == "" && userStore != nil {
				req.SenderPhone = userStore.GetPrimaryPhone()
			}
		}

		if botSession == nil {
			http.Error(w, "Bot session unavailable", http.StatusServiceUnavailable)
			return
		}

		reply, handled := botSession.ProcessInboundMessage(r.Context(), req.SenderPhone, req.Content)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"handled": handled,
			"reply":   reply,
			"sender":  req.SenderPhone,
		})
	})

	// Public POST /api/waitlist with per-IP rate limiting, CORS, honeypot, and phone validation
	waitlistLimiter := NewIPRateLimiter(5, 10*time.Minute)

	handleWaitlistCORS := func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin != "" && isAllowedWaitlistOrigin(origin) {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Allow-Methods", "POST, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-Requested-With")
			w.Header().Set("Access-Control-Allow-Credentials", "true")
		}
	}

	mux.HandleFunc("OPTIONS /api/waitlist", func(w http.ResponseWriter, r *http.Request) {
		handleWaitlistCORS(w, r)
		w.WriteHeader(http.StatusOK)
	})

	mux.HandleFunc("POST /api/waitlist", func(w http.ResponseWriter, r *http.Request) {
		handleWaitlistCORS(w, r)

		clientIP := getClientIP(r)
		if !waitlistLimiter.Allow(clientIP) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"error": "Too many requests. Please try again later.",
			})
			return
		}

		var payload struct {
			Name           string `json:"name"`
			Email          string `json:"email"`
			Phone          string `json:"phone"`
			Persona        string `json:"persona"`
			UseCase        string `json:"use_case"`
			WebsiteURLTrap string `json:"website_url_trap"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"error": "Malformed request payload",
			})
			return
		}

		// Honeypot check: If website_url_trap is non-empty, silently drop and return 200
		if strings.TrimSpace(payload.WebsiteURLTrap) != "" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"status":  "success",
				"message": "Registration received! We will reach out on WhatsApp.",
			})
			return
		}

		// Strict international phone validation
		normalizedPhone, err := store.ValidateInternationalPhone(payload.Phone)
		if err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"error": "Please provide a valid WhatsApp phone number with country code (e.g., +919876543210).",
			})
			return
		}

		// Field mapping: persona (fallback use_case) -> fastagent_users.use_case
		persona := strings.TrimSpace(payload.Persona)
		useCase := persona
		if useCase == "" {
			useCase = strings.TrimSpace(payload.UseCase)
		} else if payload.UseCase != "" && payload.UseCase != payload.Persona {
			useCase = fmt.Sprintf("%s - %s", payload.Persona, payload.UseCase)
		}
		name := strings.TrimSpace(payload.Name)
		email := strings.TrimSpace(payload.Email)

		// Idempotent upsert in fastagent_users (never downgrades ACTIVE)
		isNew, _, err := userStore.UpsertWaitlistUser(r.Context(), normalizedPhone, name, email, useCase, "web_form")
		if err != nil {
			log.Printf("[DUIT Waitlist API] Upsert error for %s: %v", normalizedPhone, err)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"error": "Internal database error",
			})
			return
		}

		if !isNew {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"status":  "already_registered",
				"message": "You are already on the beta waitlist! We will notify you soon.",
			})
			return
		}

		// Notify ADMIN_PHONE on WhatsApp
		adminPhone := cfg.AdminPhone
		if adminPhone == "" && userStore != nil {
			adminPhone = userStore.GetPrimaryPhone()
		}
		alertMsg := fmt.Sprintf("New web waitlist: %s (%s) | %s | %s. Reply /admin approve %s",
			name, normalizedPhone, persona, email, normalizedPhone)

		log.Printf("[DUIT Waitlist] Web registration received: %s (%s, %s). Alerting admin %s",
			name, normalizedPhone, email, adminPhone)

		if botSession != nil && adminPhone != "" {
			go func() {
				alertCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				msgID, sendErr := botSession.SendMessage(alertCtx, adminPhone, alertMsg, "")
				if sendErr != nil {
					log.Printf("[DUIT Waitlist] Failed to send admin alert to %s: %v", adminPhone, sendErr)
				} else {
					log.Printf("[DUIT Waitlist] Admin alert delivered to %s (msgID: %s)", adminPhone, msgID)
				}
			}()
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"status":  "success",
			"message": "Registration received! We will reach out on WhatsApp.",
		})
	})

	// Embedded Web Admin Dashboard
	adminHandler := admin.NewAdminHandler(cfg, userStore, botSession)
	mux.Handle("/admin", adminHandler)
	mux.Handle("/admin/", adminHandler)

	// Native Android Companion JSON APIs (strictly additive; WhatsApp pipeline untouched)
	registerMobileAPIRoutes(mux, cfg, userStore, botSession, vault)

	return mux
}

// IPRateLimiter tracks requests per IP address using a sliding time window.
type IPRateLimiter struct {
	mu     sync.Mutex
	limits map[string][]time.Time
	maxReq int
	window time.Duration
}

// NewIPRateLimiter creates a new rate limiter.
func NewIPRateLimiter(maxReq int, window time.Duration) *IPRateLimiter {
	return &IPRateLimiter{
		limits: make(map[string][]time.Time),
		maxReq: maxReq,
		window: window,
	}
}

// Allow returns true if the client IP has not exceeded maxReq in window.
func (l *IPRateLimiter) Allow(ip string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := time.Now()
	cutoff := now.Add(-l.window)

	var valid []time.Time
	for _, t := range l.limits[ip] {
		if t.After(cutoff) {
			valid = append(valid, t)
		}
	}

	if len(valid) >= l.maxReq {
		l.limits[ip] = valid
		return false
	}

	l.limits[ip] = append(valid, now)
	return true
}

// Reset clears recorded limits.
func (l *IPRateLimiter) Reset() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.limits = make(map[string][]time.Time)
}

func getClientIP(r *http.Request) string {
	if cfIP := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); cfIP != "" {
		return cfIP
	}
	if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
		parts := strings.Split(xff, ",")
		if len(parts) > 0 && strings.TrimSpace(parts[0]) != "" {
			return strings.TrimSpace(parts[0])
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil && host != "" {
		return host
	}
	return r.RemoteAddr
}

func isAllowedWaitlistOrigin(origin string) bool {
	origin = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(origin), "/"))
	if base := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(os.Getenv("BASE_URL")), "/")); base != "" && origin == base {
		return true
	}
	if strings.HasPrefix(origin, "http://localhost:") || origin == "http://localhost" {
		return true
	}
	if strings.HasPrefix(origin, "http://127.0.0.1:") || origin == "http://127.0.0.1" {
		return true
	}
	return false
}
