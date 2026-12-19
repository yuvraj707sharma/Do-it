package admin

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"duit.company/relay/internal/config"
	"duit.company/relay/internal/session"
	"duit.company/relay/internal/store"
)

//go:embed dashboard.html
var dashboardHTML []byte

//go:embed login.html
var loginHTML []byte

const (
	SessionCookieName = "duit_admin_session"
	SessionDuration   = 7 * 24 * time.Hour
)

// AdminHandler serves the embedded mobile-responsive admin dashboard and backing APIs.
type AdminHandler struct {
	cfg           *config.Config
	store         *store.Store
	bot           *session.DefaultBotSession
	mu            sync.RWMutex
	sessions      map[string]time.Time // sessionToken -> expiresAt
	loginAttempts map[string][]time.Time
}

// NewAdminHandler creates an instance of AdminHandler.
func NewAdminHandler(cfg *config.Config, s *store.Store, bot *session.DefaultBotSession) *AdminHandler {
	return &AdminHandler{
		cfg:           cfg,
		store:         s,
		bot:           bot,
		sessions:      make(map[string]time.Time),
		loginAttempts: make(map[string][]time.Time),
	}
}

func adminClientIP(r *http.Request) string {
	if cf := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); cf != "" {
		return cf
	}
	if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
		if parts := strings.Split(xff, ","); len(parts) > 0 && strings.TrimSpace(parts[0]) != "" {
			return strings.TrimSpace(parts[0])
		}
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil && host != "" {
		return host
	}
	return r.RemoteAddr
}

func (h *AdminHandler) allowLoginAttempt(ip string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := time.Now()
	cutoff := now.Add(-10 * time.Minute)
	var kept []time.Time
	for _, ts := range h.loginAttempts[ip] {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	if len(kept) >= 8 {
		h.loginAttempts[ip] = kept
		return false
	}
	h.loginAttempts[ip] = append(kept, now)
	return true
}

// ServeHTTP routes admin requests for the dashboard UI, login/logout, and JSON APIs.
func (h *AdminHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cache-Control", "no-store")

	path := strings.TrimRight(r.URL.Path, "/")
	if path == "" {
		path = "/admin"
	}

	switch path {
	case "/admin":
		if r.Method == http.MethodGet {
			h.handleDashboardOrLogin(w, r)
			return
		}
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)

	case "/admin/login":
		if r.Method == http.MethodPost {
			h.handleLogin(w, r)
			return
		}
		http.Redirect(w, r, "/admin", http.StatusSeeOther)

	case "/admin/logout":
		if r.Method == http.MethodPost {
			h.handleLogout(w, r)
			return
		}
		http.Redirect(w, r, "/admin", http.StatusSeeOther)

	case "/admin/api/users":
		if r.Method == http.MethodGet {
			h.handleAPIUsers(w, r)
			return
		}
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)

	case "/admin/api/approve":
		if r.Method == http.MethodPost {
			h.handleAPIApprove(w, r)
			return
		}
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)

	case "/admin/api/user/rename":
		if r.Method == http.MethodPost {
			h.handleAPIRenameUser(w, r)
			return
		}
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)

	case "/admin/api/revoke":
		if r.Method == http.MethodPost {
			h.handleAPIRevoke(w, r)
			return
		}
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)

	case "/admin/api/reset-budget":
		if r.Method == http.MethodPost {
			h.handleAPIResetBudget(w, r)
			return
		}
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)

	case "/admin/api/user/turns":
		if r.Method == http.MethodGet {
			h.handleAPIUserTurns(w, r)
			return
		}
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)

	case "/admin/api/user/preference":
		if r.Method == http.MethodPost {
			h.handleAPIUserPreference(w, r)
			return
		}
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)

	default:
		http.NotFound(w, r)
	}
}

func (h *AdminHandler) handleDashboardOrLogin(w http.ResponseWriter, r *http.Request) {
	if h.isAuthenticated(r) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(dashboardHTML)
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(loginHTML)
}

func (h *AdminHandler) handleLogin(w http.ResponseWriter, r *http.Request) {
	if !h.validateCSRF(r) {
		http.Error(w, "Forbidden: CSRF validation failed", http.StatusForbidden)
		return
	}
	if !h.allowLoginAttempt(adminClientIP(r)) {
		http.Error(w, "Too many login attempts. Try again later.", http.StatusTooManyRequests)
		return
	}

	if err := r.ParseForm(); err != nil {
		http.Redirect(w, r, "/admin?error=invalid_secret", http.StatusSeeOther)
		return
	}

	submittedSecret := strings.TrimSpace(r.FormValue("secret"))
	if submittedSecret == "" {
		submittedSecret = strings.TrimSpace(r.FormValue("password"))
	}

	expectedSecret := h.getAdminSecret()
	if expectedSecret == "" || subtle.ConstantTimeCompare([]byte(submittedSecret), []byte(expectedSecret)) != 1 {
		log.Printf("[DUIT Admin Auth] Invalid login attempt from IP: %s", r.RemoteAddr)
		http.Redirect(w, r, "/admin?error=invalid_secret", http.StatusSeeOther)
		return
	}

	// Generate 32-byte secure random session token
	tokenBytes := make([]byte, 32)
	_, _ = io.ReadFull(rand.Reader, tokenBytes)
	sessionToken := hex.EncodeToString(tokenBytes)

	h.mu.Lock()
	h.sessions[sessionToken] = time.Now().Add(SessionDuration)
	h.mu.Unlock()

	isSecure := r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https"
	cookie := &http.Cookie{
		Name:     SessionCookieName,
		Value:    sessionToken,
		Path:     "/admin",
		HttpOnly: true,
		Secure:   isSecure,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   int(SessionDuration.Seconds()),
	}
	http.SetCookie(w, cookie)
	http.Redirect(w, r, "/admin", http.StatusSeeOther)
}

func (h *AdminHandler) handleLogout(w http.ResponseWriter, r *http.Request) {
	if !h.validateCSRF(r) {
		http.Error(w, "Forbidden: CSRF validation failed", http.StatusForbidden)
		return
	}

	if c, err := r.Cookie(SessionCookieName); err == nil && c.Value != "" {
		h.mu.Lock()
		delete(h.sessions, c.Value)
		h.mu.Unlock()
	}

	isSecure := r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https"
	cookie := &http.Cookie{
		Name:     SessionCookieName,
		Value:    "",
		Path:     "/admin",
		HttpOnly: true,
		Secure:   isSecure,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   -1,
	}
	http.SetCookie(w, cookie)
	http.Redirect(w, r, "/admin", http.StatusSeeOther)
}

func (h *AdminHandler) handleAPIUsers(w http.ResponseWriter, r *http.Request) {
	if !h.isAuthenticated(r) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "Unauthorized"})
		return
	}

	istDate := store.GetISTDate()
	records, stats, err := h.store.ListUsersForAdmin(r.Context(), istDate)
	if err != nil {
		log.Printf("[DUIT Admin API] ListUsers error: %v", err)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "Failed to fetch users"})
		return
	}

	// Resolve and backfill unpopulated user names from whatsmeow contact store
	for i := range records {
		if (records[i].Name == "" || records[i].Name == "Anonymous") && h.bot != nil {
			if contactName := h.bot.GetContactName(records[i].Phone); contactName != "" {
				records[i].Name = contactName
				go func(ph, nm string) {
					_ = h.store.UpdateUserName(context.Background(), ph, nm)
				}(records[i].Phone, contactName)
			}
		}
	}

	resp := map[string]interface{}{
		"users":       records,
		"stats":       stats,
		"cache_stats": session.GetPromptCacheStats(),
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func (h *AdminHandler) handleAPIApprove(w http.ResponseWriter, r *http.Request) {
	if !h.isAuthenticated(r) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "Unauthorized"})
		return
	}
	if !h.validateCSRF(r) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "CSRF validation failed"})
		return
	}

	var req struct {
		Phone string `json:"phone"`
		Name  string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "Malformed request"})
		return
	}

	phone := store.NormalizePhone(req.Phone)
	if phone == "" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "Invalid phone number"})
		return
	}

	contactName := strings.TrimSpace(req.Name)
	if contactName == "" && h.bot != nil {
		contactName = h.bot.GetContactName(phone)
	}
	if contactName == "" && h.store != nil {
		if u, err := h.store.GetUserRecord(r.Context(), phone); err == nil && u != nil && u.Name != "" && u.Name != "Anonymous" {
			contactName = u.Name
		}
	}

	if err := h.store.ApproveUserWithName(r.Context(), phone, contactName); err != nil {
		log.Printf("[DUIT Admin API] Failed approving user %s: %v", phone, err)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": fmt.Sprintf("Failed to approve: %v", err)})
		return
	}

	if contactName != "" && h.bot != nil {
		h.bot.SetContactName(phone, contactName)
	}

	// Send organic AI-crafted WhatsApp onboarding welcome message
	if h.bot != nil {
		go func(targetPhone, name string) {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			h.bot.SendOnboardingWelcome(ctx, targetPhone, name)
		}(phone, contactName)
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{
		"status":  "success",
		"message": fmt.Sprintf("User +%s approved and welcome notification sent.", phone),
	})
}

func (h *AdminHandler) handleAPIRenameUser(w http.ResponseWriter, r *http.Request) {
	if !h.isAuthenticated(r) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "Unauthorized"})
		return
	}
	if !h.validateCSRF(r) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "CSRF validation failed"})
		return
	}

	var req struct {
		Phone string `json:"phone"`
		Name  string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "Malformed request"})
		return
	}

	phone := store.NormalizePhone(req.Phone)
	name := strings.TrimSpace(req.Name)
	if phone == "" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "Invalid phone number"})
		return
	}

	if err := h.store.UpdateUserName(r.Context(), phone, name); err != nil {
		log.Printf("[DUIT Admin API] Failed updating name for %s: %v", phone, err)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": fmt.Sprintf("Failed to update name: %v", err)})
		return
	}

	if h.bot != nil && name != "" {
		h.bot.SetContactName(phone, name)
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{
		"status":  "success",
		"message": fmt.Sprintf("Name for +%s updated to %q.", phone, name),
	})
}

func (h *AdminHandler) handleAPIRevoke(w http.ResponseWriter, r *http.Request) {
	if !h.isAuthenticated(r) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "Unauthorized"})
		return
	}
	if !h.validateCSRF(r) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "CSRF validation failed"})
		return
	}

	var req struct {
		Phone string `json:"phone"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "Malformed request"})
		return
	}

	phone := store.NormalizePhone(req.Phone)
	if phone == "" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "Invalid phone number"})
		return
	}

	if err := h.store.RevokeUser(r.Context(), phone); err != nil {
		log.Printf("[DUIT Admin API] Failed revoking user %s: %v", phone, err)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": fmt.Sprintf("Failed to revoke: %v", err)})
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{
		"status":  "success",
		"message": fmt.Sprintf("User +%s access revoked.", phone),
	})
}

func (h *AdminHandler) handleAPIResetBudget(w http.ResponseWriter, r *http.Request) {
	if !h.isAuthenticated(r) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "Unauthorized"})
		return
	}
	if !h.validateCSRF(r) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "CSRF validation failed"})
		return
	}

	var req struct {
		Phone string `json:"phone"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "Malformed request"})
		return
	}

	phone := store.NormalizePhone(req.Phone)
	if phone == "" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "Invalid phone number"})
		return
	}

	istDate := store.GetISTDate()
	if err := h.store.ResetUserBudget(r.Context(), phone, istDate); err != nil {
		log.Printf("[DUIT Admin API] Failed resetting budget for %s: %v", phone, err)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": fmt.Sprintf("Failed to reset budget: %v", err)})
		return
	}

	if h.bot != nil && h.bot.GetBudgetManager() != nil {
		h.bot.GetBudgetManager().ResetBudget(phone)
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{
		"status":  "success",
		"message": fmt.Sprintf("Today's budget for +%s reset to $0.00.", phone),
	})
}

// isAuthenticated validates either Bearer token or HttpOnly session cookie.
func (h *AdminHandler) isAuthenticated(r *http.Request) bool {
	expectedSecret := h.getAdminSecret()
	if expectedSecret == "" {
		return false
	}

	// 1. Check Bearer token in Authorization header
	authHeader := r.Header.Get("Authorization")
	if strings.HasPrefix(authHeader, "Bearer ") {
		token := strings.TrimPrefix(authHeader, "Bearer ")
		if subtle.ConstantTimeCompare([]byte(token), []byte(expectedSecret)) == 1 {
			return true
		}
	}

	// 2. Check session cookie
	cookie, err := r.Cookie(SessionCookieName)
	if err != nil || cookie.Value == "" {
		return false
	}

	h.mu.RLock()
	expiresAt, exists := h.sessions[cookie.Value]
	h.mu.RUnlock()

	if !exists || time.Now().After(expiresAt) {
		return false
	}

	return true
}

func (h *AdminHandler) validateCSRF(r *http.Request) bool {
	// Bearer authorization from API clients does not require browser CSRF check
	authHeader := r.Header.Get("Authorization")
	if strings.HasPrefix(authHeader, "Bearer ") {
		return true
	}

	origin := r.Header.Get("Origin")
	if origin == "" {
		origin = r.Header.Get("Referer")
	}
	if origin == "" {
		// Non-browser or direct curl request
		return true
	}

	u, err := url.Parse(origin)
	if err != nil {
		return false
	}

	reqHost := r.Host
	if strings.Contains(reqHost, ":") {
		reqHost = strings.Split(reqHost, ":")[0]
	}
	originHost := u.Hostname()

	if originHost == reqHost || originHost == "localhost" || originHost == "127.0.0.1" {
		return true
	}
	if h.cfg != nil && strings.TrimSpace(h.cfg.BaseURL) != "" {
		if baseParsed, parseErr := url.Parse(strings.TrimSpace(h.cfg.BaseURL)); parseErr == nil && baseParsed.Hostname() != "" && originHost == baseParsed.Hostname() {
			return true
		}
	}
	return false
}

func (h *AdminHandler) getAdminSecret() string {
	if h.cfg != nil && h.cfg.AdminDashboardSecret != "" {
		return h.cfg.AdminDashboardSecret
	}
	return ""
}

func (h *AdminHandler) handleAPIUserTurns(w http.ResponseWriter, r *http.Request) {
	if !h.isAuthenticated(r) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "Unauthorized"})
		return
	}

	phone := store.NormalizePhone(r.URL.Query().Get("phone"))
	if phone == "" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "Missing or invalid phone parameter"})
		return
	}

	limit := 30
	if l := r.URL.Query().Get("limit"); l != "" {
		if val, err := strconv.Atoi(l); err == nil && val > 0 && val <= 50 {
			limit = val
		}
	}

	turns, err := h.store.GetRecentConversationTurns(r.Context(), phone, limit)
	if err != nil {
		log.Printf("[DUIT Admin API] Failed loading turns for %s: %v", phone, err)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "Failed loading chat turns"})
		return
	}

	memories, _ := h.store.GetUserMemories(r.Context(), phone, 15)
	profile, _ := h.store.GetUserProfile(r.Context(), phone)

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"phone":    phone,
		"turns":    turns,
		"memories": memories,
		"profile":  profile,
	})
}

func (h *AdminHandler) handleAPIUserPreference(w http.ResponseWriter, r *http.Request) {
	if !h.isAuthenticated(r) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "Unauthorized"})
		return
	}
	if !h.validateCSRF(r) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "CSRF validation failed"})
		return
	}
	var req struct {
		Phone string `json:"phone"`
		Key   string `json:"key"`
		Value bool   `json:"value"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "Malformed request"})
		return
	}
	phone := store.NormalizePhone(req.Phone)
	key := strings.TrimSpace(req.Key)
	if phone == "" || key == "" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "Missing phone or key"})
		return
	}
	if err := h.store.SetPreferenceBool(r.Context(), phone, key, req.Value); err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": fmt.Sprintf("Failed updating preference: %v", err)})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"status": "success",
		"phone":  phone,
		"key":    key,
		"value":  req.Value,
	})
}
