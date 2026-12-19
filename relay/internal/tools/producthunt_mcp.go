package tools

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"duit.company/relay/internal/sentinel"
)

const (
	DefaultProductHuntMCPURL   = "https://mcp.producthunt.com/mcp"
	DefaultProductHuntTokenURL = "https://www.producthunt.com/mcp/oauth/token"
	ProductHuntMCPProtocol     = "2025-03-26"
)

var productHuntPublicReadActions = map[string]bool{
	"search_products":         true,
	"get_product_leaderboard": true,
	"get_product_profile":     true,
	"get_alternatives":        true,
	"get_categories":          true,
	"search_mcp_servers":      true,
	"list_comments":           true,
	"get_comment_thread":      true,
}

var productHuntAuthReadActions = map[string]bool{
	"get_my_account":           true,
	"find_investable_startups": true,
	"get_launch_context":       true,
	"list_my_launches":         true,
	"get_launch":               true,
}

var productHuntGatedWriteActions = map[string]bool{
	"start_launch":         true,
	"update_launch":        true,
	"submit_launch":        true,
	"prepare_launch_asset": true,
	"submit_feedback":      true,
}

// ProductHuntService calls Product Hunt's Streamable HTTP MCP server using Vault OAuth tokens when available.
type ProductHuntService struct {
	mu          sync.Mutex
	vault       *sentinel.Vault
	httpClient  *http.Client
	mcpURL      string
	tokenURL    string
	userLocksMu sync.Mutex
	userLocks   map[string]*sync.Mutex
}

// NewProductHuntService creates a Product Hunt MCP service backed by Vault for OAuth tokens.
func NewProductHuntService(vault *sentinel.Vault) *ProductHuntService {
	return &ProductHuntService{
		vault:      vault,
		httpClient: DefaultGoogleHTTPClient(),
		mcpURL:     DefaultProductHuntMCPURL,
		tokenURL:   DefaultProductHuntTokenURL,
		userLocks:  make(map[string]*sync.Mutex),
	}
}

func (s *ProductHuntService) SetHTTPClient(client *http.Client) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if client == nil {
		s.httpClient = DefaultGoogleHTTPClient()
		return
	}
	s.httpClient = client
}

func (s *ProductHuntService) SetEndpoints(mcpURL, tokenURL string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if strings.TrimSpace(mcpURL) != "" {
		s.mcpURL = strings.TrimRight(strings.TrimSpace(mcpURL), "/")
	}
	if strings.TrimSpace(tokenURL) != "" {
		s.tokenURL = strings.TrimSpace(tokenURL)
	}
}

func (s *ProductHuntService) lockUser(userID string) func() {
	s.userLocksMu.Lock()
	mu, ok := s.userLocks[userID]
	if !ok {
		mu = &sync.Mutex{}
		s.userLocks[userID] = mu
	}
	s.userLocksMu.Unlock()
	mu.Lock()
	return mu.Unlock
}

// ProductHuntReadAction returns true when action is a non-mutating Product Hunt MCP tool.
func ProductHuntReadAction(action string) bool {
	act := strings.ToLower(strings.TrimSpace(action))
	return productHuntPublicReadActions[act] || productHuntAuthReadActions[act]
}

// Execute invokes a Product Hunt MCP tool via Streamable HTTP JSON-RPC.
func (s *ProductHuntService) Execute(ctx context.Context, userID string, params map[string]interface{}) (string, error) {
	action := strings.ToLower(strings.TrimSpace(paramString(params, "action")))
	if action == "" {
		action = strings.ToLower(strings.TrimSpace(paramString(params, "tool")))
	}
	if action == "" {
		action = "get_product_leaderboard"
	}

	isPublic := productHuntPublicReadActions[action]
	isAuthRead := productHuntAuthReadActions[action]
	isWrite := productHuntGatedWriteActions[action]
	if !isPublic && !isAuthRead && !isWrite {
		return "", fmt.Errorf("unsupported Product Hunt action %q", action)
	}

	var accessToken string
	if s.vault != nil && userID != "" {
		tok, err := s.getValidToken(ctx, userID, !isPublic)
		if err != nil && !isPublic {
			return "", err
		}
		if tok != nil {
			accessToken = tok.AccessToken
		}
	} else if !isPublic {
		return "", fmt.Errorf("Product Hunt account not connected. Run 'connect producthunt' first")
	}

	if !isPublic && accessToken == "" {
		return "", fmt.Errorf("Product Hunt account not connected. Run 'connect producthunt' first")
	}

	args := buildProductHuntMCPArgs(action, params)
	text, unauthorized, err := s.callTool(ctx, accessToken, action, args)
	if unauthorized && !isPublic {
		return "", fmt.Errorf("Product Hunt authorization expired or missing. Run 'connect producthunt' to reconnect")
	}
	if err != nil {
		return "", err
	}
	return text, nil
}

func (s *ProductHuntService) getValidToken(ctx context.Context, userID string, required bool) (*sentinel.OAuthTokenData, error) {
	unlock := s.lockUser(userID)
	defer unlock()

	token, err := s.vault.RetrieveOAuthToken(ctx, userID, "producthunt")
	if err != nil || token == nil || token.AccessToken == "" {
		if required {
			return nil, fmt.Errorf("Product Hunt account not connected. Run 'connect producthunt' first")
		}
		return nil, nil
	}

	if token.ExpiresAt.IsZero() || time.Now().Add(time.Minute).Before(token.ExpiresAt) {
		return token, nil
	}
	if token.RefreshToken == "" || token.ClientID == "" {
		if required {
			return nil, fmt.Errorf("Product Hunt session expired. Run 'connect producthunt' to reconnect")
		}
		return nil, nil
	}

	s.mu.Lock()
	client := s.httpClient
	tokenURL := s.tokenURL
	s.mu.Unlock()
	if client == nil {
		client = DefaultGoogleHTTPClient()
	}

	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {token.RefreshToken},
		"client_id":     {token.ClientID},
		"resource":      {DefaultProductHuntMCPURL},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if required {
			return nil, fmt.Errorf("Product Hunt token refresh failed; run 'connect producthunt' again")
		}
		return nil, nil
	}

	var refreshed struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		TokenType    string `json:"token_type"`
		ExpiresIn    int    `json:"expires_in"`
		Scope        string `json:"scope"`
	}
	if err := json.Unmarshal(bodyBytes, &refreshed); err != nil || refreshed.AccessToken == "" {
		if required {
			return nil, fmt.Errorf("Product Hunt token refresh failed; run 'connect producthunt' again")
		}
		return nil, nil
	}
	token.AccessToken = refreshed.AccessToken
	if refreshed.RefreshToken != "" {
		token.RefreshToken = refreshed.RefreshToken
	}
	if refreshed.TokenType != "" {
		token.TokenType = refreshed.TokenType
	}
	if refreshed.Scope != "" {
		token.Scope = refreshed.Scope
	}
	if refreshed.ExpiresIn > 0 {
		token.ExpiresIn = refreshed.ExpiresIn
		token.ExpiresAt = time.Now().Add(time.Duration(refreshed.ExpiresIn) * time.Second)
	}
	_ = s.vault.StoreOAuthToken(ctx, userID, "producthunt", token)
	return token, nil
}

func (s *ProductHuntService) callTool(ctx context.Context, accessToken, toolName string, arguments map[string]interface{}) (text string, unauthorized bool, err error) {
	s.mu.Lock()
	client := s.httpClient
	mcpURL := s.mcpURL
	s.mu.Unlock()
	if client == nil {
		client = DefaultGoogleHTTPClient()
	}

	payload := map[string]interface{}{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]interface{}{
			"name":      toolName,
			"arguments": arguments,
		},
	}
	rawReq, err := json.Marshal(payload)
	if err != nil {
		return "", false, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, mcpURL, bytes.NewReader(rawReq))
	if err != nil {
		return "", false, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", ProductHuntMCPProtocol)
	req.Header.Set("User-Agent", "Do-it-Relay/1.0 (+https://github.com/yuvraj707sharma/Do-it)")
	if accessToken != "" {
		req.Header.Set("Authorization", "Bearer "+accessToken)
	}

	resp, err := client.Do(req)
	if err != nil {
		return "", false, fmt.Errorf("Product Hunt MCP request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusUnauthorized {
		return "", true, fmt.Errorf("Product Hunt unauthorized (HTTP 401)")
	}

	bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return "", false, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", false, fmt.Errorf("Product Hunt MCP returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(bodyBytes)))
	}

	rpcBytes := extractJSONRPCBody(resp.Header.Get("Content-Type"), bodyBytes)
	var rpcResp struct {
		Error *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
		Result struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
			IsError           bool `json:"isError"`
			StructuredContent struct {
				Status string `json:"status"`
				Error  *struct {
					Code    string `json:"code"`
					Message string `json:"message"`
				} `json:"error"`
			} `json:"structuredContent"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rpcBytes, &rpcResp); err != nil {
		return "", false, fmt.Errorf("invalid Product Hunt MCP response: %w", err)
	}
	if rpcResp.Error != nil {
		return "", false, fmt.Errorf("Product Hunt MCP error %d: %s", rpcResp.Error.Code, rpcResp.Error.Message)
	}
	if rpcResp.Result.StructuredContent.Status == "error" && rpcResp.Result.StructuredContent.Error != nil {
		code := rpcResp.Result.StructuredContent.Error.Code
		msg := rpcResp.Result.StructuredContent.Error.Message
		if code == "unauthorized" {
			return "", true, fmt.Errorf("Product Hunt unauthorized: %s", msg)
		}
		return "", false, fmt.Errorf("Product Hunt error (%s): %s", code, msg)
	}

	// Collect readable text blocks; skip redundant raw JSON mirrors if human text is present.
	var readable []string
	var fallback []string
	for _, block := range rpcResp.Result.Content {
		t := strings.TrimSpace(block.Text)
		if t == "" {
			continue
		}
		if strings.HasPrefix(t, "{") && strings.Contains(t, `"status":`) {
			fallback = append(fallback, t)
			continue
		}
		readable = append(readable, t)
	}
	if len(readable) == 0 {
		readable = fallback
	}
	combined := strings.TrimSpace(strings.Join(readable, "\n\n"))
	if rpcResp.Result.IsError {
		if combined == "" {
			combined = "Product Hunt returned an unspecified error"
		}
		return "", false, fmt.Errorf("%s", combined)
	}
	if len(combined) > 12000 {
		combined = combined[:11997] + "..."
	}
	if combined == "" {
		combined = "Product Hunt request completed."
	}
	return combined, false, nil
}

// extractJSONRPCBody handles both application/json and Streamable HTTP text/event-stream responses.
func extractJSONRPCBody(contentType string, raw []byte) []byte {
	if !strings.Contains(strings.ToLower(contentType), "text/event-stream") && !bytes.HasPrefix(bytes.TrimSpace(raw), []byte("event:")) && !bytes.HasPrefix(bytes.TrimSpace(raw), []byte("data:")) {
		return raw
	}
	var lastData []byte
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 64*1024), 2<<20)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if strings.HasPrefix(line, "data:") {
			payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if payload != "" && payload != "[DONE]" && strings.HasPrefix(payload, "{") {
				lastData = []byte(payload)
			}
		}
	}
	if len(lastData) > 0 {
		return lastData
	}
	return raw
}

// buildProductHuntMCPArgs maps DUIT flat/nested tool arguments cleanly into the exact Product Hunt MCP input schema.
func buildProductHuntMCPArgs(action string, params map[string]interface{}) map[string]interface{} {
	if nested, ok := params["arguments"].(map[string]interface{}); ok && len(nested) > 0 {
		out := make(map[string]interface{}, len(nested))
		for k, v := range nested {
			out[k] = v
		}
		return out
	}

	out := make(map[string]interface{})
	copyIfSet := func(keys ...string) {
		for _, k := range keys {
			if v, ok := params[k]; ok && v != nil {
				if s, isStr := v.(string); isStr && strings.TrimSpace(s) == "" {
					continue
				}
				out[k] = v
			}
		}
	}

	switch action {
	case "search_products":
		copyIfSet("query", "category", "launched_within_days", "launched_after", "launched_before", "pricing", "open_source", "yc", "platform", "has_mcp_server", "sort", "facets", "limit", "cursor")
	case "get_product_leaderboard":
		copyIfSet("date", "limit", "cursor")
	case "get_product_profile":
		copyIfSet("product", "include_reviews")
		if _, ok := out["product"]; !ok {
			if slug := paramString(params, "slug"); slug != "" {
				out["product"] = slug
			} else if q := paramString(params, "query"); q != "" {
				out["product"] = q
			} else if u := paramString(params, "url"); u != "" {
				out["product"] = u
			}
		}
	case "get_alternatives":
		copyIfSet("product", "limit")
		if _, ok := out["product"]; !ok {
			if slug := paramString(params, "slug"); slug != "" {
				out["product"] = slug
			} else if q := paramString(params, "query"); q != "" {
				out["product"] = q
			}
		}
	case "search_mcp_servers":
		copyIfSet("query", "tools_used", "category", "pricing", "open_source", "limit", "cursor")
	case "get_categories":
		copyIfSet("limit", "cursor")
	case "list_comments":
		copyIfSet("type", "id", "filter", "order", "limit", "cursor")
	case "get_comment_thread":
		copyIfSet("comment_id")
	case "find_investable_startups":
		copyIfSet("category", "limit", "cursor")
	case "get_launch_context":
		copyIfSet("url", "product_id", "launch_date", "topic", "category", "maker", "funding_backer", "shoutout_product")
	case "list_my_launches":
		copyIfSet("product_id", "status", "limit", "cursor")
	case "get_launch":
		copyIfSet("launch_id")
	case "start_launch":
		copyIfSet("url", "product_choice", "product_id", "values")
		// Allow flat tagline/name/description helpers if model passed them flat instead of under values.
		if _, hasValues := out["values"]; !hasValues {
			vals := map[string]interface{}{}
			for _, vk := range []string{"name", "tagline", "description", "commentBody", "launchDate", "pricingType", "openSource"} {
				if v, ok := params[vk]; ok && v != nil {
					vals[vk] = v
				}
			}
			if len(vals) > 0 {
				out["values"] = vals
			}
		}
	case "update_launch":
		copyIfSet("launch_id", "expected_revision", "values")
	case "submit_launch":
		copyIfSet("launch_id", "expected_revision", "confirmation_token")
	case "prepare_launch_asset":
		copyIfSet("launch_id", "url", "asset_kind")
	case "submit_feedback":
		copyIfSet("message", "category")
	}
	return out
}
