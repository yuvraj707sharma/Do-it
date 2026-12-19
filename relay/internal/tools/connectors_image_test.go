package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"duit.company/relay/internal/sentinel"
	"duit.company/relay/internal/store"
)

func makeTinyPNGBytes(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			img.Set(x, y, color.RGBA{R: 25, G: 180, B: 90, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png encode failed: %v", err)
	}
	return buf.Bytes()
}

type rewriteTransport struct {
	base    http.RoundTripper
	handler http.Handler
}

func (rt *rewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	rt.handler.ServeHTTP(rec, req)
	return rec.Result(), nil
}

func TestExternalConnectors_SlackRefreshPreservesUserTokenAndNotionDatabaseRetry(t *testing.T) {
	ctx := context.Background()
	st := store.NewInMemoryStore()
	vault, _ := sentinel.NewVault(make([]byte, 32))
	vault.SetStore(st)

	userID := "15550000000"
	// Store expired Slack bot token WITH existing UserAccessToken
	_ = vault.StoreOAuthToken(ctx, userID, "slack", &sentinel.OAuthTokenData{
		AccessToken:     "old-bot-token",
		RefreshToken:    "slack-refresh-tok",
		UserAccessToken: "xoxp-user-search-token",
		ExpiresAt:       time.Now().Add(-10 * time.Minute),
	})
	_ = vault.StoreOAuthToken(ctx, userID, "notion", &sentinel.OAuthTokenData{
		AccessToken: "notion-tok",
	})
	_ = vault.StoreOAuthToken(ctx, userID, "github", &sentinel.OAuthTokenData{
		AccessToken: "gh-tok",
	})

	notionCalls := 0
	mockHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Host == "slack.com" && r.URL.Path == "/api/oauth.v2.access":
			w.Header().Set("Content-Type", "application/json")
			// Slack refresh omits authed_user.access_token
			_, _ = w.Write([]byte(`{"ok":true,"access_token":"new-bot-token","refresh_token":"new-refresh","expires_in":43200}`))
		case r.Host == "slack.com" && r.URL.Path == "/api/search.messages":
			if r.Header.Get("Authorization") != "Bearer xoxp-user-search-token" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"messages":{"matches":[{"text":"Standup at 10","permalink":"https://slack.test/p1","user_name":"yuvraj","channel":{"name":"eng"}}]}}`))
		case r.Host == "api.notion.com" && r.URL.Path == "/v1/pages":
			notionCalls++
			body, _ := io.ReadAll(r.Body)
			if strings.Contains(string(body), `"page_id"`) {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"message":"parent is a database"}`))
				return
			}
			if !strings.Contains(string(body), `"database_id"`) {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"url":"https://notion.so/page-abc"}`))
		case r.Host == "api.github.com" && r.URL.Path == "/repos/org/app/issues":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{}`)) // Missing URL & number must fail!
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	mgr := NewToolManager(vault)
	mgr.SetHTTPClient(&http.Client{Transport: &rewriteTransport{handler: mockHandler}})
	mgr.SetExternalOAuthCredentials(map[string][2]string{
		"slack": {"cid", "csec"},
	})

	// 1. Slack search refreshes bot token while preserving UserAccessToken
	slackRes, err := mgr.ExecuteAction(ctx, userID, "slack_action", map[string]interface{}{
		"action": "search_messages",
		"query":  "standup",
	})
	if err != nil || !strings.Contains(slackRes, "Standup at 10") {
		t.Fatalf("expected slack search to succeed with preserved user token, got err=%v res=%q", err, slackRes)
	}
	storedSlack, _ := vault.RetrieveOAuthToken(ctx, userID, "slack")
	if storedSlack == nil || storedSlack.AccessToken != "new-bot-token" || storedSlack.UserAccessToken != "xoxp-user-search-token" {
		t.Fatalf("expected refreshed bot token and preserved user token, got: %+v", storedSlack)
	}

	// 2. Notion create_page retries cleanly as database_id on 400
	notionRes, err := mgr.ExecuteAction(ctx, userID, "notion_action", map[string]interface{}{
		"action":    "create_page",
		"parent_id": "db-999",
		"title":     "Sprint Notes",
	})
	if err != nil || notionCalls != 2 || !strings.Contains(notionRes, "https://notion.so/page-abc") {
		t.Fatalf("expected Notion database parent retry to succeed in 2 calls, calls=%d err=%v res=%q", notionCalls, err, notionRes)
	}

	// 3. GitHub create_issue fails honestly when API returns no URL/number
	if _, err := mgr.ExecuteAction(ctx, userID, "github_action", map[string]interface{}{
		"action": "create_issue",
		"repo":   "org/app",
		"title":  "Broken issue",
	}); err == nil {
		t.Fatalf("expected github create_issue error when response lacks URL and number")
	}
}

func TestWorkspaceStatus_HidesUnconfiguredExternalConnectors(t *testing.T) {
	ctx := context.Background()
	vault, _ := sentinel.NewVault(make([]byte, 32))
	mgr := NewToolManager(vault)
	mgr.SetEnabledOAuthProviders(map[string]bool{
		"github": true,
		"notion": false,
		"slack":  false,
	})

	statusOut, err := mgr.ExecuteAction(ctx, "15550000000", "workspace_status", nil)
	if err != nil {
		t.Fatalf("workspace_status failed: %v", err)
	}
	if !strings.Contains(statusOut, "GitHub: Not connected") {
		t.Fatalf("expected enabled GitHub connector in status, got:\n%s", statusOut)
	}
	if strings.Contains(statusOut, "Notion: Not connected") || strings.Contains(statusOut, "Slack: Not connected") {
		t.Fatalf("did not expect unconfigured Notion/Slack connectors in status:\n%s", statusOut)
	}
	if !strings.Contains(statusOut, "Image Search") {
		t.Fatalf("expected Image Search capability in status:\n%s", statusOut)
	}
}

func TestImageSearchService_VerifiesDownloadAndBlocksPrivateSSRF(t *testing.T) {
	pngBytes := makeTinyPNGBytes(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/":
			_, _ = w.Write([]byte(`<html><script>vqd='4-123456';</script></html>`))
		case r.URL.Path == "/i.js":
			w.Header().Set("Content-Type", "application/json")
			payload := map[string]interface{}{
				"results": []map[string]interface{}{
					{"title": "Broken link", "image": "http://" + r.Host + "/img/broken.jpg", "url": "https://example.com/1"},
					{"title": "Golden Temple", "image": "http://" + r.Host + "/img/valid.png", "url": "https://example.com/2"},
				},
			}
			_ = json.NewEncoder(w).Encode(payload)
		case r.URL.Path == "/img/broken.jpg":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("<html>not an image</html>"))
		case r.URL.Path == "/img/valid.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(pngBytes)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	mgr := NewToolManager(nil)
	mgr.SetHTTPClient(srv.Client())
	mgr.SetBaseURLOverride("image_search", srv.URL)

	res, err := mgr.ExecuteAction(context.Background(), "u1", "image_search", map[string]interface{}{
		"query":        "Golden Temple",
		"count":        3,
		"send_to_chat": true,
	})
	if err != nil {
		t.Fatalf("image_search failed: %v", err)
	}
	if strings.Contains(res, "broken.jpg") {
		t.Fatalf("expected broken HTML image URL to be filtered out, got:\n%s", res)
	}
	if !strings.Contains(res, "/img/valid.png") || !strings.Contains(res, "[IMAGE:") {
		t.Fatalf("expected verified PNG URL and chat image marker, got:\n%s", res)
	}

	// SSRF protection must block loopback downloads when using production DownloadImageSSRFSafe
	if _, _, err := DownloadImageSSRFSafe(context.Background(), srv.URL+"/img/valid.png"); err == nil {
		t.Fatalf("expected DownloadImageSSRFSafe to block loopback 127.0.0.1 URL")
	}
}
