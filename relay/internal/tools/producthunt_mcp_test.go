package tools

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"duit.company/relay/internal/sentinel"
	"duit.company/relay/internal/store"
)

func TestProductHuntMCP_PublicReadsSSEAndJSON(t *testing.T) {
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/mcp" {
			var rpc struct {
				Params struct {
					Name      string                 `json:"name"`
					Arguments map[string]interface{} `json:"arguments"`
				} `json:"params"`
			}
			_ = json.NewDecoder(r.Body).Decode(&rpc)

			if rpc.Params.Name == "get_product_leaderboard" {
				// Simulate Streamable HTTP text/event-stream response
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write([]byte("event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"Top today: DUIT AI Companion\"}],\"isError\":false}}\n\n"))
				return
			}
			if rpc.Params.Name == "search_products" {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"jsonrpc": "2.0",
					"id":      1,
					"result": map[string]interface{}{
						"content": []map[string]string{
							{"type": "text", "text": "Found Cursor & Linear MCP tools"},
						},
						"isError": false,
					},
				})
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	mgr := NewToolManager(nil)
	mgr.SetHTTPClient(srv.Client())
	mgr.SetBaseURLOverride("producthunt", srv.URL+"/mcp")

	res, err := mgr.ExecuteAction(ctx, "user1", "producthunt_action", map[string]interface{}{
		"action": "get_product_leaderboard",
		"limit":  5,
	})
	if err != nil || !strings.Contains(res, "DUIT AI Companion") || !strings.Contains(res, "<untrusted_workspace>") {
		t.Fatalf("expected wrapped SSE leaderboard output, got err=%v res=%q", err, res)
	}

	searchRes, err := mgr.ExecuteAction(ctx, "user1", "producthunt_action", map[string]interface{}{
		"action": "search_products",
		"query":  "mcp",
	})
	if err != nil || !strings.Contains(searchRes, "Cursor") {
		t.Fatalf("expected JSON search_products output, got err=%v res=%q", err, searchRes)
	}
}

func TestProductHuntMCP_AuthRequiredRefreshAndSentinelGating(t *testing.T) {
	ctx := context.Background()
	refreshed := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/mcp/oauth/token":
			refreshed = true
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"ph-fresh-tok","refresh_token":"ph-ref-2","expires_in":3600}`))
		case "/mcp":
			if r.Header.Get("Authorization") != "Bearer ph-fresh-tok" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"Launch draft #42 created"}],"isError":false}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	vault, _ := sentinel.NewVault(make([]byte, 32))
	vault.SetStore(store.NewInMemoryStore())
	mgr := NewToolManager(vault)
	mgr.SetHTTPClient(srv.Client())
	mgr.SetBaseURLOverride("producthunt", srv.URL+"/mcp")

	// Unconnected user cannot access authenticated launch tools
	if _, err := mgr.ExecuteAction(ctx, "91999", "producthunt_action", map[string]interface{}{
		"action": "list_my_launches",
	}); err == nil || !strings.Contains(err.Error(), "connect producthunt") {
		t.Fatalf("expected connect producthunt prompt for unconnected user, got %v", err)
	}

	// Expired token triggers refresh using stored ClientID
	_ = vault.StoreOAuthToken(ctx, "91930", "producthunt", &sentinel.OAuthTokenData{
		AccessToken:  "ph-old-tok",
		RefreshToken: "ph-ref-1",
		ClientID:     "dcr-client-abc",
		ExpiresAt:    time.Now().Add(-5 * time.Minute),
	})

	res, err := mgr.ExecuteAction(ctx, "91930", "producthunt_action", map[string]interface{}{
		"action": "start_launch",
		"url":    "https://example.test",
	})
	if err != nil || !refreshed || !strings.Contains(res, "Launch draft #42") {
		t.Fatalf("expected token refresh + start_launch success, refreshed=%v err=%v res=%q", refreshed, err, res)
	}

	// Verify Sentinel classifies reads vs gated writes properly
	normTool, normAct := sentinel.NormalizeToolName("producthunt_action", map[string]interface{}{"action": "get_product_leaderboard"})
	if sentinel.CategorizeToolAction(normTool, normAct) != sentinel.ActionReadOnly {
		t.Fatalf("expected leaderboard to be ActionReadOnly")
	}
	normTool, normAct = sentinel.NormalizeToolName("producthunt_action", map[string]interface{}{"action": "submit_launch"})
	if sentinel.CategorizeToolAction(normTool, normAct) != sentinel.ActionGatedWrite {
		t.Fatalf("expected submit_launch to be ActionGatedWrite")
	}

	cm := sentinel.NewConfirmationManager()
	_, card, err := cm.CreatePending("91930", "producthunt_action", map[string]interface{}{
		"action": "start_launch",
		"url":    "https://example.test",
		"values": map[string]interface{}{"name": "DUIT", "tagline": "Personal AI companion on WhatsApp"},
	})
	if err != nil || !strings.Contains(card, "Product Hunt") || !strings.Contains(card, "DUIT") {
		t.Fatalf("unexpected Product Hunt confirmation card: err=%v card=%q", err, card)
	}
}
