package tools

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"duit.company/relay/internal/sentinel"
	"duit.company/relay/internal/store"
)

func TestAIAgents_CostRoutingAndExecution(t *testing.T) {
	ctx := context.Background()
	vault, err := sentinel.NewVault(make([]byte, 32))
	if err != nil {
		t.Fatalf("NewVault failed: %v", err)
	}
	tokenStore := store.NewInMemoryStore()
	vault.SetStore(tokenStore)
	userID := "15550000000"

	_ = vault.StoreOAuthToken(ctx, userID, "claude", &sentinel.OAuthTokenData{AccessToken: "sk-ant-test", Scope: "balanced"})
	_ = vault.StoreOAuthToken(ctx, userID, "codex", &sentinel.OAuthTokenData{AccessToken: "sk-openai-test", Scope: "economy"})
	_ = vault.StoreOAuthToken(ctx, userID, "antigravity", &sentinel.OAuthTokenData{AccessToken: "AIza-test", Scope: "balanced"})

	var seenClaudeModel, seenCodexModel, seenGeminiPath string

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body []byte
		if r.Body != nil {
			body, _ = io.ReadAll(r.Body)
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Host == "api.anthropic.com" && r.URL.Path == "/v1/messages":
			var req struct {
				Model string `json:"model"`
			}
			_ = json.Unmarshal(body, &req)
			seenClaudeModel = req.Model
			_, _ = w.Write([]byte(`{"content":[{"type":"text","text":"Fixed null check."}],"usage":{"input_tokens":80,"cache_read_input_tokens":50,"output_tokens":12}}`))
		case r.Host == "api.openai.com" && r.URL.Path == "/v1/responses":
			var req struct {
				Model string `json:"model"`
			}
			_ = json.Unmarshal(body, &req)
			seenCodexModel = req.Model
			_, _ = w.Write([]byte(`{"output_text":"func Add(a, b int) int { return a + b }","usage":{"input_tokens":45,"output_tokens":18,"input_tokens_details":{"cached_tokens":20}}}`))
		case r.Host == "generativelanguage.googleapis.com" && strings.Contains(r.URL.Path, ":generateContent"):
			seenGeminiPath = r.URL.Path
			_, _ = w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":"Summary complete."}]}}],"usageMetadata":{"promptTokenCount":90,"candidatesTokenCount":14}}`))
		case r.Host == "api.anthropic.com" && r.URL.Path == "/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"claude-haiku-4-5-20251001"}]}`))
		case r.Host == "api.github.com" && r.URL.Path == "/user":
			_, _ = w.Write([]byte(`{"login":"yuvraj707sharma"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	mgr := NewToolManager(vault)
	mgr.SetHTTPClient(&http.Client{Transport: &rewriteTransport{handler: handler}})

	// 1. Verify secret checks
	ghLabel, err := mgr.VerifyConnectorSecret(ctx, "github", "ghp_demo")
	if err != nil || ghLabel != "@yuvraj707sharma" {
		t.Fatalf("VerifyConnectorSecret github failed: label=%q err=%v", ghLabel, err)
	}
	if _, err := mgr.VerifyConnectorSecret(ctx, "claude", "sk-ant-test"); err != nil {
		t.Fatalf("VerifyConnectorSecret claude failed: %v", err)
	}

	// 2. Short balanced Claude prompt auto-downgrades to fast Haiku model
	resClaude, err := mgr.ExecuteAction(ctx, userID, "ai_agent_action", map[string]interface{}{
		"agent": "claude",
		"task":  "Explain mutex contention in 2 lines",
	})
	if err != nil {
		t.Fatalf("claude quick auto-downgrade failed: %v", err)
	}
	if !strings.Contains(seenClaudeModel, "haiku") || !strings.Contains(resClaude, "Fixed null check.") {
		t.Fatalf("expected cheap haiku routing for trivial prompt, model=%q out=%q", seenClaudeModel, resClaude)
	}

	// 3. Complex architecture prompt on balanced Claude uses Sonnet
	if _, err := mgr.ExecuteAction(ctx, userID, "ai_agent_action", map[string]interface{}{
		"agent": "claude",
		"task":  "Refactor and debug our distributed lock acquisition sequence and security edge cases",
	}); err != nil {
		t.Fatalf("claude complex prompt failed: %v", err)
	}
	if !strings.Contains(seenClaudeModel, "sonnet") {
		t.Fatalf("expected sonnet routing for complex task, got %q", seenClaudeModel)
	}

	// 4. Codex auto-selection on diff/unit test respects economy scope
	resCodex, err := mgr.ExecuteAction(ctx, userID, "ai_agent_action", map[string]interface{}{
		"agent": "auto",
		"task":  "Write a Go unit test diff for Add(a, b)",
	})
	if err != nil || !strings.Contains(seenCodexModel, "mini") || !strings.Contains(resCodex, "func Add") {
		t.Fatalf("expected auto->codex mini routing, model=%q err=%v out=%q", seenCodexModel, err, resCodex)
	}

	// 5. Antigravity uses Gemini 2.5 Pro only when deep mode is requested
	resAnti, err := mgr.ExecuteAction(ctx, userID, "ai_agent_action", map[string]interface{}{
		"agent": "antigravity",
		"mode":  "deep",
		"task":  "Analyze entire architecture",
	})
	if err != nil || !strings.Contains(seenGeminiPath, "gemini-2.5-pro") || !strings.Contains(resAnti, "Summary complete.") {
		t.Fatalf("expected gemini-2.5-pro deep routing, path=%q err=%v out=%q", seenGeminiPath, err, resAnti)
	}
}
