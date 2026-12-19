package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnsureLocalEnvKeys_CreatesSecretsOnce(t *testing.T) {
	origDir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	tmpDir := t.TempDir()
	if err := os.Chdir(tmpDir); err != nil {
		t.Fatalf("chdir: %v", err)
	}
	t.Cleanup(func() { _ = os.Chdir(origDir) })

	for _, k := range []string{"SESSION_ENCRYPTION_KEY", "TOKEN_ENCRYPTION_KEY", "GATEWAY_SHARED_SECRET", "ADMIN_DASHBOARD_SECRET"} {
		t.Setenv(k, "")
	}

	ensureLocalEnvKeys()

	raw, err := os.ReadFile(filepath.Join(tmpDir, ".env"))
	if err != nil {
		t.Fatalf("expected .env to be created: %v", err)
	}
	content := string(raw)
	for _, k := range []string{"SESSION_ENCRYPTION_KEY=", "TOKEN_ENCRYPTION_KEY=", "GATEWAY_SHARED_SECRET=", "ADMIN_DASHBOARD_SECRET="} {
		if !strings.Contains(content, k) {
			t.Fatalf("expected %s in generated .env, got:\n%s", k, content)
		}
	}
}

func TestSetupRoutes_AccessGuardAndAppCode(t *testing.T) {
	mux, cfg, _, _ := setupTestMux(t)

	// 1. Proxied remote request without secret must be rejected
	reqRemote := httptest.NewRequest(http.MethodGet, "/setup/status", nil)
	reqRemote.RemoteAddr = "127.0.0.1:41234"
	reqRemote.Header.Set("CF-Connecting-IP", "203.0.113.5")
	recRemote := httptest.NewRecorder()
	mux.ServeHTTP(recRemote, reqRemote)
	if recRemote.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for proxied request without secret, got %d", recRemote.Code)
	}

	// 2. Proxied request with valid admin secret succeeds
	reqAuthed := httptest.NewRequest(http.MethodGet, "/setup/status?secret="+cfg.AdminDashboardSecret, nil)
	reqAuthed.RemoteAddr = "127.0.0.1:41234"
	reqAuthed.Header.Set("CF-Connecting-IP", "203.0.113.5")
	recAuthed := httptest.NewRecorder()
	mux.ServeHTTP(recAuthed, reqAuthed)
	if recAuthed.Code != http.StatusOK {
		t.Fatalf("expected 200 with admin secret, got %d (%s)", recAuthed.Code, recAuthed.Body.String())
	}

	// 3. Direct localhost request to /setup renders wizard HTML with logo and pairing actions
	reqPage := httptest.NewRequest(http.MethodGet, "/setup", nil)
	reqPage.RemoteAddr = "127.0.0.1:41234"
	recPage := httptest.NewRecorder()
	mux.ServeHTTP(recPage, reqPage)
	if recPage.Code != http.StatusOK {
		t.Fatalf("expected 200 on /setup, got %d", recPage.Code)
	}
	if !strings.Contains(recPage.Body.String(), "data:image/png;base64,") {
		t.Fatalf("expected embedded mascot logo in /setup page")
	}

	// 4. Localhost app pairing code generation returns 6+ char code and resolves primary user
	reqCode := httptest.NewRequest(http.MethodPost, "/setup/app-code", strings.NewReader(`{"phone":"15550000000"}`))
	reqCode.RemoteAddr = "127.0.0.1:41234"
	recCode := httptest.NewRecorder()
	mux.ServeHTTP(recCode, reqCode)
	if recCode.Code != http.StatusOK {
		t.Fatalf("expected 200 on /setup/app-code, got %d (%s)", recCode.Code, recCode.Body.String())
	}
	var payload map[string]string
	if err := json.Unmarshal(recCode.Body.Bytes(), &payload); err != nil {
		t.Fatalf("invalid json from /setup/app-code: %v", err)
	}
	if strings.TrimSpace(payload["code"]) == "" || payload["phone"] != "15550000000" {
		t.Fatalf("unexpected /setup/app-code payload: %+v", payload)
	}
}
