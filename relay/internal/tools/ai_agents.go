package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const aiAgentStaticSystemPrompt = `You are a specialist AI execution backend invoked by DUIT on behalf of an authenticated user.
Deliver accurate, concise, production-grade work with minimal filler.
- For coding/debugging tasks: give concrete patches, exact symbol names, commands, or root-cause analysis.
- Never invent file contents, test results, or external outputs you did not observe in the prompt context.
- Keep responses tight and high-signal to respect latency and token budgets.`

type agentModelPlan struct {
	Tier       string
	Candidates []string
	MaxTokens  int
	LowThink   bool
}

// VerifyConnectorSecret performs a lightweight read-only API call to verify a user's
// API key or Personal Access Token before encrypting it into Sentinel Vault.
func (m *ToolManager) VerifyConnectorSecret(ctx context.Context, provider, secret string) (string, error) {
	p := strings.ToLower(strings.TrimSpace(provider))
	tok := strings.TrimSpace(secret)
	if tok == "" {
		return "", fmt.Errorf("credential token cannot be empty")
	}
	client := m.connectorHTTPClient(8 * time.Second)

	var req *http.Request
	var err error
	switch p {
	case "github":
		req, err = http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.com/user", nil)
		if err == nil {
			req.Header.Set("Authorization", "Bearer "+tok)
			req.Header.Set("Accept", "application/vnd.github+json")
			req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
		}
	case "claude":
		req, err = http.NewRequestWithContext(ctx, http.MethodGet, "https://api.anthropic.com/v1/models?limit=1", nil)
		if err == nil {
			req.Header.Set("x-api-key", tok)
			req.Header.Set("anthropic-version", "2023-06-01")
			req.Header.Set("Accept", "application/json")
		}
	case "codex":
		req, err = http.NewRequestWithContext(ctx, http.MethodGet, "https://api.openai.com/v1/models", nil)
		if err == nil {
			req.Header.Set("Authorization", "Bearer "+tok)
			req.Header.Set("Accept", "application/json")
		}
	case "antigravity":
		req, err = http.NewRequestWithContext(ctx, http.MethodGet, "https://generativelanguage.googleapis.com/v1beta/models?pageSize=1", nil)
		if err == nil {
			req.Header.Set("x-goog-api-key", tok)
			req.Header.Set("Accept", "application/json")
		}
	default:
		return "", fmt.Errorf("direct credential connection is not supported for %s", provider)
	}
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "Do-it-Relay/1.0 (+https://github.com/yuvraj707sharma/Do-it)")

	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("couldn't reach %s verification endpoint: %w", p, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 128<<10))

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return "", fmt.Errorf("invalid %s key or insufficient permissions (HTTP %d)", p, resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("%s verification failed (HTTP %d)", p, resp.StatusCode)
	}

	switch p {
	case "github":
		var u struct {
			Login string `json:"login"`
		}
		if json.Unmarshal(body, &u) == nil && u.Login != "" {
			return "@" + u.Login, nil
		}
		return "GitHub account", nil
	case "claude":
		return "Anthropic API verified", nil
	case "codex":
		return "OpenAI Codex API verified", nil
	case "antigravity":
		return "Google Gemini / Antigravity verified", nil
	default:
		return "Verified", nil
	}
}

func (m *ToolManager) connectorHTTPClient(timeout time.Duration) *http.Client {
	m.mu.RLock()
	c := m.httpClient
	m.mu.RUnlock()
	if c != nil {
		return c
	}
	return &http.Client{Timeout: timeout}
}

func resolveCostTier(requestedMode, savedTier, task, contextStr string) string {
	req := strings.ToLower(strings.TrimSpace(requestedMode))
	saved := strings.ToLower(strings.TrimSpace(savedTier))
	switch req {
	case "quick", "economy", "fast", "cheap":
		return "economy"
	case "deep", "max", "heavy", "opus", "pro":
		return "deep"
	}
	if saved == "economy" {
		return "economy"
	}

	// Smart auto-downgrade: keep trivial questions on the fast cheap tier even in balanced/max profiles.
	lowerTask := strings.ToLower(task)
	needsHeavy := len(task) > 180 || len(contextStr) > 500
	for _, kw := range []string{"architect", "refactor", "debug", "audit", "security", "review", "pull request", "migration", "bug", "full implementation", "complex"} {
		if strings.Contains(lowerTask, kw) {
			needsHeavy = true
			break
		}
	}
	if !needsHeavy {
		return "economy"
	}
	if saved == "max" || saved == "deep" {
		return "deep"
	}
	return "balanced"
}

func planAgentModels(provider, tier string) agentModelPlan {
	switch provider {
	case "claude":
		switch tier {
		case "economy":
			return agentModelPlan{Tier: "economy", Candidates: []string{"claude-haiku-4-5-20251001", "claude-3-5-haiku-latest"}, MaxTokens: 1400}
		case "deep":
			return agentModelPlan{Tier: "deep", Candidates: []string{"claude-opus-4-1-20250805", "claude-sonnet-4-5-20250929", "claude-haiku-4-5-20251001"}, MaxTokens: 4096}
		default:
			return agentModelPlan{Tier: "balanced", Candidates: []string{"claude-sonnet-4-5-20250929", "claude-haiku-4-5-20251001"}, MaxTokens: 2600}
		}
	case "codex":
		switch tier {
		case "economy":
			return agentModelPlan{Tier: "economy", Candidates: []string{"gpt-4.1-mini", "gpt-4o-mini"}, MaxTokens: 1400}
		case "deep":
			return agentModelPlan{Tier: "deep", Candidates: []string{"gpt-5-codex", "o4-mini", "gpt-4.1"}, MaxTokens: 4096}
		default:
			return agentModelPlan{Tier: "balanced", Candidates: []string{"codex-mini-latest", "o4-mini", "gpt-4.1-mini"}, MaxTokens: 2600}
		}
	default: // antigravity
		switch tier {
		case "economy":
			return agentModelPlan{Tier: "economy", Candidates: []string{"gemini-2.5-flash"}, MaxTokens: 1600, LowThink: true}
		case "deep":
			return agentModelPlan{Tier: "deep", Candidates: []string{"gemini-2.5-pro", "gemini-2.5-flash"}, MaxTokens: 4096}
		default:
			return agentModelPlan{Tier: "balanced", Candidates: []string{"gemini-2.5-flash", "gemini-2.5-pro"}, MaxTokens: 2800}
		}
	}
}

// ExecuteAIAgent delegates a task to Claude, Codex, or Antigravity using encrypted per-user
// credentials and cost-efficient cheap-first model selection.
func (m *ToolManager) ExecuteAIAgent(ctx context.Context, userID string, params map[string]interface{}) (string, error) {
	if m.vault == nil {
		return "", fmt.Errorf("vault is unavailable; connect Claude, Codex, or Antigravity first")
	}

	task := paramString(params, "task")
	if task == "" {
		task = paramString(params, "prompt")
	}
	if task == "" {
		return "", fmt.Errorf("task is required for ai_agent_action")
	}

	contextStr := paramString(params, "context")
	repo := strings.Trim(paramString(params, "repo"), "/")
	if len(contextStr) > 16000 {
		contextStr = contextStr[:16000] + "\n...[context trimmed to save tokens]"
	}

	requestedAgent := strings.ToLower(strings.TrimSpace(paramString(params, "agent")))
	if requestedAgent == "" {
		requestedAgent = strings.ToLower(strings.TrimSpace(paramString(params, "provider")))
	}
	requestedMode := paramString(params, "mode")

	provider, token, savedTier, err := m.resolveConnectedAgent(ctx, userID, requestedAgent, task, contextStr)
	if err != nil {
		return "", err
	}

	tier := resolveCostTier(requestedMode, savedTier, task, contextStr)
	plan := planAgentModels(provider, tier)

	var userPrompt strings.Builder
	if repo != "" {
		fmt.Fprintf(&userPrompt, "Target repository: %s\n", repo)
	}
	userPrompt.WriteString("Task:\n")
	userPrompt.WriteString(task)
	if contextStr != "" {
		userPrompt.WriteString("\n\nProvided context:\n")
		userPrompt.WriteString(contextStr)
	}

	var answer, usedModel, usageSummary string
	switch provider {
	case "claude":
		answer, usedModel, usageSummary, err = m.callClaudeAgent(ctx, token, plan, userPrompt.String())
	case "codex":
		answer, usedModel, usageSummary, err = m.callCodexAgent(ctx, token, plan, userPrompt.String())
	case "antigravity":
		answer, usedModel, usageSummary, err = m.callAntigravityAgent(ctx, token, plan, userPrompt.String())
	default:
		return "", fmt.Errorf("unsupported AI agent: %s", provider)
	}
	if err != nil {
		return "", err
	}

	answer = strings.TrimSpace(answer)
	if len(answer) > 12000 {
		answer = answer[:12000] + "\n...[response trimmed]"
	}
	return fmt.Sprintf("[Agent: %s | Model: %s (%s) | %s]\n\n%s", strings.Title(provider), usedModel, plan.Tier, usageSummary, answer), nil
}

func (m *ToolManager) resolveConnectedAgent(ctx context.Context, userID, requested, task, contextStr string) (provider, accessToken, savedTier string, err error) {
	hasCred := func(p string) (string, string, bool) {
		tok, e := m.vault.RetrieveOAuthToken(ctx, userID, p)
		if e == nil && tok != nil && strings.TrimSpace(tok.AccessToken) != "" {
			return strings.TrimSpace(tok.AccessToken), strings.TrimSpace(tok.Scope), true
		}
		return "", "", false
	}

	switch requested {
	case "claude", "anthropic":
		tok, tier, ok := hasCred("claude")
		if !ok {
			return "", "", "", fmt.Errorf("Claude is not connected yet; ask the user to tap Connect on Claude in Apps (or send 'connect claude')")
		}
		return "claude", tok, tier, nil
	case "codex", "openai":
		tok, tier, ok := hasCred("codex")
		if !ok {
			return "", "", "", fmt.Errorf("Codex is not connected yet; ask the user to tap Connect on Codex in Apps (or send 'connect codex')")
		}
		return "codex", tok, tier, nil
	case "antigravity", "gemini":
		tok, tier, ok := hasCred("antigravity")
		if !ok {
			return "", "", "", fmt.Errorf("Antigravity is not connected yet; ask the user to tap Connect on Antigravity in Apps (or send 'connect antigravity')")
		}
		return "antigravity", tok, tier, nil
	case "", "auto":
		lower := strings.ToLower(task)
		var order []string
		switch {
		case strings.Contains(lower, "diff") || strings.Contains(lower, "patch") || strings.Contains(lower, "unit test") || strings.Contains(lower, "sql") || strings.Contains(lower, "regex") || strings.Contains(lower, "script"):
			order = []string{"codex", "claude", "antigravity"}
		case len(contextStr) > 6000 || strings.Contains(lower, "summarize") || strings.Contains(lower, "gemini") || strings.Contains(lower, "multi"):
			order = []string{"antigravity", "claude", "codex"}
		default:
			order = []string{"claude", "codex", "antigravity"}
		}
		for _, cand := range order {
			if tok, tier, ok := hasCred(cand); ok {
				return cand, tok, tier, nil
			}
		}
		return "", "", "", fmt.Errorf("none of Claude, Codex, or Antigravity are connected yet; connect at least one in Apps")
	default:
		return "", "", "", fmt.Errorf("unknown AI agent '%s' (supported: claude, codex, antigravity, auto)", requested)
	}
}

func (m *ToolManager) callClaudeAgent(ctx context.Context, apiKey string, plan agentModelPlan, userPrompt string) (string, string, string, error) {
	client := m.connectorHTTPClient(75 * time.Second)
	var lastErr error
	for _, model := range plan.Candidates {
		payload := map[string]interface{}{
			"model":      model,
			"max_tokens": plan.MaxTokens,
			"system": []map[string]interface{}{
				{
					"type":          "text",
					"text":          aiAgentStaticSystemPrompt,
					"cache_control": map[string]string{"type": "ephemeral"},
				},
			},
			"messages": []map[string]string{
				{"role": "user", "content": userPrompt},
			},
		}
		bodyBytes, _ := json.Marshal(payload)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.anthropic.com/v1/messages", bytes.NewReader(bodyBytes))
		if err != nil {
			return "", "", "", err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("x-api-key", apiKey)
		req.Header.Set("anthropic-version", "2023-06-01")
		req.Header.Set("User-Agent", "DUIT-Relay/1.0")

		resp, err := client.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		resp.Body.Close()

		if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusBadRequest {
			lastErr = fmt.Errorf("Claude %s returned HTTP %d: %s", model, resp.StatusCode, strings.TrimSpace(string(raw)))
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return "", "", "", fmt.Errorf("Claude returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
		}
		var out struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
			Usage struct {
				InputTokens         int `json:"input_tokens"`
				CacheReadInputTokens int `json:"cache_read_input_tokens"`
				OutputTokens        int `json:"output_tokens"`
			} `json:"usage"`
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			return "", "", "", err
		}
		var text strings.Builder
		for _, c := range out.Content {
			if c.Text != "" {
				if text.Len() > 0 {
					text.WriteString("\n")
				}
				text.WriteString(c.Text)
			}
		}
		if text.Len() == 0 {
			return "", "", "", fmt.Errorf("Claude returned an empty response")
		}
		usage := fmt.Sprintf("%d in (%d cached) / %d out", out.Usage.InputTokens, out.Usage.CacheReadInputTokens, out.Usage.OutputTokens)
		return text.String(), model, usage, nil
	}
	return "", "", "", lastErr
}

func (m *ToolManager) callCodexAgent(ctx context.Context, apiKey string, plan agentModelPlan, userPrompt string) (string, string, string, error) {
	client := m.connectorHTTPClient(75 * time.Second)
	var lastErr error
	for _, model := range plan.Candidates {
		payload := map[string]interface{}{
			"model":             model,
			"instructions":      aiAgentStaticSystemPrompt,
			"input":             userPrompt,
			"max_output_tokens": plan.MaxTokens,
			"prompt_cache_key":  "duit_codex_" + plan.Tier,
		}
		bodyBytes, _ := json.Marshal(payload)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.openai.com/v1/responses", bytes.NewReader(bodyBytes))
		if err != nil {
			return "", "", "", err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+apiKey)
		req.Header.Set("User-Agent", "DUIT-Relay/1.0")

		resp, err := client.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		resp.Body.Close()

		if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusBadRequest {
			lastErr = fmt.Errorf("Codex %s returned HTTP %d: %s", model, resp.StatusCode, strings.TrimSpace(string(raw)))
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return "", "", "", fmt.Errorf("Codex returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
		}

		var out struct {
			OutputText string `json:"output_text"`
			Output     []struct {
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			} `json:"output"`
			Usage struct {
				InputTokens  int `json:"input_tokens"`
				OutputTokens int `json:"output_tokens"`
				InputDetails struct {
					CachedTokens int `json:"cached_tokens"`
				} `json:"input_tokens_details"`
			} `json:"usage"`
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			return "", "", "", err
		}
		text := strings.TrimSpace(out.OutputText)
		if text == "" {
			var sb strings.Builder
			for _, item := range out.Output {
				for _, c := range item.Content {
					if c.Text != "" {
						if sb.Len() > 0 {
							sb.WriteString("\n")
						}
						sb.WriteString(c.Text)
					}
				}
			}
			text = sb.String()
		}
		if text == "" {
			return "", "", "", fmt.Errorf("Codex returned an empty response")
		}
		usage := fmt.Sprintf("%d in (%d cached) / %d out", out.Usage.InputTokens, out.Usage.InputDetails.CachedTokens, out.Usage.OutputTokens)
		return text, model, usage, nil
	}
	return "", "", "", lastErr
}

func (m *ToolManager) callAntigravityAgent(ctx context.Context, apiKey string, plan agentModelPlan, userPrompt string) (string, string, string, error) {
	client := m.connectorHTTPClient(75 * time.Second)
	var lastErr error
	for _, model := range plan.Candidates {
		genCfg := map[string]interface{}{
			"maxOutputTokens": plan.MaxTokens,
		}
		if plan.LowThink && strings.Contains(model, "2.5-flash") {
			genCfg["thinkingConfig"] = map[string]int{"thinkingBudget": 0}
		}
		payload := map[string]interface{}{
			"systemInstruction": map[string]interface{}{
				"parts": []map[string]string{{"text": aiAgentStaticSystemPrompt}},
			},
			"contents": []map[string]interface{}{
				{"role": "user", "parts": []map[string]string{{"text": userPrompt}}},
			},
			"generationConfig": genCfg,
		}
		bodyBytes, _ := json.Marshal(payload)
		endpoint := fmt.Sprintf("https://generativelanguage.googleapis.com/v1beta/models/%s:generateContent", url.PathEscape(model))
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
		if err != nil {
			return "", "", "", err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("x-goog-api-key", apiKey)
		req.Header.Set("User-Agent", "DUIT-Relay/1.0")

		resp, err := client.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		resp.Body.Close()

		if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusBadRequest {
			lastErr = fmt.Errorf("Antigravity %s returned HTTP %d: %s", model, resp.StatusCode, strings.TrimSpace(string(raw)))
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return "", "", "", fmt.Errorf("Antigravity returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
		}
		var out struct {
			Candidates []struct {
				Content struct {
					Parts []struct {
						Text string `json:"text"`
					} `json:"parts"`
				} `json:"content"`
			} `json:"candidates"`
			UsageMetadata struct {
				PromptTokenCount     int `json:"promptTokenCount"`
				CandidatesTokenCount int `json:"candidatesTokenCount"`
				CachedContentTokens  int `json:"cachedContentTokenCount"`
			} `json:"usageMetadata"`
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			return "", "", "", err
		}
		var sb strings.Builder
		if len(out.Candidates) > 0 {
			for _, p := range out.Candidates[0].Content.Parts {
				if p.Text != "" {
					if sb.Len() > 0 {
						sb.WriteString("\n")
					}
					sb.WriteString(p.Text)
				}
			}
		}
		text := strings.TrimSpace(sb.String())
		if text == "" {
			return "", "", "", fmt.Errorf("Antigravity returned an empty response")
		}
		usage := fmt.Sprintf("%d in (%d cached) / %d out", out.UsageMetadata.PromptTokenCount, out.UsageMetadata.CachedContentTokens, out.UsageMetadata.CandidatesTokenCount)
		return text, model, usage, nil
	}
	return "", "", "", lastErr
}
