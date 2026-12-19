package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"duit.company/relay/internal/config"
	"duit.company/relay/internal/sentinel"
	"duit.company/relay/internal/session"
	"duit.company/relay/internal/store"
	"duit.company/relay/internal/tools"
)

type externalOAuthProvider struct {
	id, name, clientID, clientSecret, authorizeURL, tokenURL string
	registrationURL, resource                                string
	scopes, userScopes                                       string
	pkce, publicClient                                       bool
	secretOnly, supportsSecretFallback, supportsTier         bool
	setupHint, setupURL, placeholder                         string
}

var (
	dcrClientMu    sync.Mutex
	dcrClientCache = make(map[string]string) // key: providerID|redirectURI -> clientID
)

func resolveDynamicClientID(ctx context.Context, p externalOAuthProvider, redirectURI string) (string, error) {
	if p.clientID != "" {
		return p.clientID, nil
	}
	if p.registrationURL == "" {
		return "", fmt.Errorf("%s client_id is not configured", p.name)
	}
	cacheKey := p.id + "|" + redirectURI
	dcrClientMu.Lock()
	if cached := dcrClientCache[cacheKey]; cached != "" {
		dcrClientMu.Unlock()
		return cached, nil
	}
	dcrClientMu.Unlock()

	regBody, _ := json.Marshal(map[string]interface{}{
		"client_name":                "DUIT AI Companion",
		"redirect_uris":              []string{redirectURI},
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": "none",
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.registrationURL, strings.NewReader(string(regBody)))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := (&http.Client{Timeout: 12 * time.Second}).Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("%s dynamic client registration failed (HTTP %d)", p.name, resp.StatusCode)
	}
	var regResp struct {
		ClientID string `json:"client_id"`
	}
	if err := json.Unmarshal(raw, &regResp); err != nil || strings.TrimSpace(regResp.ClientID) == "" {
		return "", fmt.Errorf("%s dynamic client registration returned no client_id", p.name)
	}
	dcrClientMu.Lock()
	dcrClientCache[cacheKey] = regResp.ClientID
	dcrClientMu.Unlock()
	return regResp.ClientID, nil
}

func registerAdditionalOAuthRoutes(mux *http.ServeMux, cfg *config.Config, users *store.Store, vault *sentinel.Vault, bot *session.DefaultBotSession, botPhone string) {
	phRegURL := strings.TrimSpace(os.Getenv("PRODUCTHUNT_OAUTH_REGISTER_URL"))
	if phRegURL == "" {
		phRegURL = "https://www.producthunt.com/mcp/oauth/register"
	}
	phAuthURL := strings.TrimSpace(os.Getenv("PRODUCTHUNT_OAUTH_AUTHORIZE_URL"))
	if phAuthURL == "" {
		phAuthURL = "https://www.producthunt.com/mcp/oauth/authorize"
	}
	phTokenURL := strings.TrimSpace(os.Getenv("PRODUCTHUNT_OAUTH_TOKEN_URL"))
	if phTokenURL == "" {
		phTokenURL = tools.DefaultProductHuntTokenURL
	}

	providers := map[string]externalOAuthProvider{
		"github": {
			id: "github", name: "GitHub", clientID: cfg.GitHubClientID, clientSecret: cfg.GitHubClientSecret,
			authorizeURL: "https://github.com/login/oauth/authorize", tokenURL: "https://github.com/login/oauth/access_token", scopes: cfg.GitHubOAuthScopes,
			supportsSecretFallback: true, setupHint: "Paste a GitHub Personal Access Token (repo + read:user).", setupURL: "https://github.com/settings/tokens?type=beta", placeholder: "github_pat_... or ghp_...",
		},
		"claude": {
			id: "claude", name: "Claude", secretOnly: true, supportsTier: true,
			setupHint: "Paste your Anthropic API key. DUIT auto-routes trivial tasks to Haiku and complex ones to Sonnet/Opus.", setupURL: "https://console.anthropic.com/settings/keys", placeholder: "sk-ant-...",
		},
		"codex": {
			id: "codex", name: "Codex", secretOnly: true, supportsTier: true,
			setupHint: "Paste your OpenAI API key for cost-efficient coding, diffs & debugging.", setupURL: "https://platform.openai.com/api-keys", placeholder: "sk-...",
		},
		"antigravity": {
			id: "antigravity", name: "Antigravity", secretOnly: true, supportsTier: true,
			setupHint: "Paste your Google AI Studio (Gemini) API key for ultra-fast Flash & Pro execution.", setupURL: "https://aistudio.google.com/apikey", placeholder: "AIza...",
		},
		"notion": {id: "notion", name: "Notion", clientID: cfg.NotionClientID, clientSecret: cfg.NotionClientSecret, authorizeURL: "https://api.notion.com/v1/oauth/authorize", tokenURL: "https://api.notion.com/v1/oauth/token"},
		"slack":  {id: "slack", name: "Slack", clientID: cfg.SlackClientID, clientSecret: cfg.SlackClientSecret, authorizeURL: "https://slack.com/oauth/v2/authorize", tokenURL: "https://slack.com/api/oauth.v2.access", scopes: cfg.SlackBotScopes, userScopes: cfg.SlackUserScopes},
		"linear": {id: "linear", name: "Linear", clientID: cfg.LinearClientID, clientSecret: cfg.LinearClientSecret, authorizeURL: "https://linear.app/oauth/authorize", tokenURL: "https://api.linear.app/oauth/token", scopes: "read,write", pkce: true},
		"jira":   {id: "jira", name: "Jira", clientID: cfg.JiraClientID, clientSecret: cfg.JiraClientSecret, authorizeURL: "https://auth.atlassian.com/authorize", tokenURL: "https://auth.atlassian.com/oauth/token", scopes: "read:jira-work write:jira-work read:jira-user offline_access"},
		"zoho": {
			id: "zoho", name: "Zoho Workspace", clientID: cfg.ZohoClientID, clientSecret: cfg.ZohoClientSecret,
			authorizeURL: cfg.ZohoAccountsDomain + "/oauth/v2/auth", tokenURL: cfg.ZohoAccountsDomain + "/oauth/v2/token",
			scopes: cfg.ZohoOAuthScopes,
		},
		"producthunt": {
			id:              "producthunt",
			name:            "Product Hunt",
			clientID:        strings.TrimSpace(os.Getenv("PRODUCTHUNT_CLIENT_ID")),
			authorizeURL:    phAuthURL,
			tokenURL:        phTokenURL,
			registrationURL: phRegURL,
			resource:        tools.DefaultProductHuntMCPURL,
			scopes:          "mcp:account launches:read launches:write",
			pkce:            true,
			publicClient:    true,
		},
	}

	type pkceEntry struct {
		verifier  string
		clientID  string
		expiresAt time.Time
	}
	var externalPKCE sync.Map

	mux.HandleFunc("GET /auth/{provider}/start", func(w http.ResponseWriter, r *http.Request) {
		provider, ok := providers[r.PathValue("provider")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		useSecretForm := provider.secretOnly || (provider.supportsSecretFallback && (provider.clientID == "" || provider.clientSecret == ""))
		if !useSecretForm && !provider.publicClient && (provider.clientID == "" || provider.clientSecret == "") {
			http.Error(w, provider.name+" OAuth is not configured on this server", http.StatusServiceUnavailable)
			return
		}
		if r.URL.Query().Get("user") != "" {
			http.Error(w, "Direct user parameter is forbidden. Request a fresh connect link in WhatsApp.", http.StatusBadRequest)
			return
		}
		link := strings.TrimSpace(r.URL.Query().Get("t"))
		if link == "" {
			http.Error(w, "Missing connect token. Request a new link in WhatsApp.", http.StatusBadRequest)
			return
		}
		if isCrawlerOrPrefetch(r) {
			renderOAuthCrawlerPreview(w, provider.name, cfg.BaseURL)
			return
		}
		if users == nil {
			http.Error(w, "Account storage is unavailable", http.StatusServiceUnavailable)
			return
		}
		userID, scope, err := users.ResolveOAuthLink(r.Context(), link, provider.id)
		if err != nil {
			http.Error(w, "Invalid or expired connect link. Request a new one in WhatsApp.", http.StatusBadRequest)
			return
		}
		state, err := users.CreateOAuthState(r.Context(), userID, provider.id, scope)
		if err != nil {
			log.Printf("[DUIT OAuth] %s state creation failed: %v", provider.id, err)
			http.Error(w, "Could not start connection", http.StatusInternalServerError)
			return
		}
		if useSecretForm {
			renderSecretConnectPage(w, provider, state, "")
			return
		}
		callback := cfg.BaseURL + "/auth/" + provider.id + "/callback"
		clientID := provider.clientID
		if provider.publicClient && clientID == "" {
			var regErr error
			clientID, regErr = resolveDynamicClientID(r.Context(), provider, callback)
			if regErr != nil {
				log.Printf("[DUIT OAuth] %s DCR failed: %v", provider.id, regErr)
				http.Error(w, "Could not register "+provider.name+" OAuth client. Try again shortly.", http.StatusBadGateway)
				return
			}
		}
		q := url.Values{"client_id": {clientID}, "redirect_uri": {callback}, "response_type": {"code"}, "state": {state}}
		if provider.scopes != "" {
			q.Set("scope", provider.scopes)
		}
		if provider.userScopes != "" {
			q.Set("user_scope", provider.userScopes)
		}
		if provider.resource != "" {
			q.Set("resource", provider.resource)
		}
		if provider.id == "notion" {
			q.Set("owner", "user")
		}
		if provider.id == "jira" {
			q.Set("audience", "api.atlassian.com")
			q.Set("prompt", "consent")
		}
		if provider.id == "linear" {
			q.Set("prompt", "consent")
		}
		if provider.id == "zoho" {
			q.Set("access_type", "offline")
			q.Set("prompt", "consent")
		}
		if provider.pkce {
			vBytes := make([]byte, 32)
			if _, rErr := rand.Read(vBytes); rErr == nil {
				verifier := base64.RawURLEncoding.EncodeToString(vBytes)
				sum := sha256.Sum256([]byte(verifier))
				challenge := base64.RawURLEncoding.EncodeToString(sum[:])
				now := time.Now()
				externalPKCE.Range(func(k, v interface{}) bool {
					if ent, ok := v.(pkceEntry); ok && now.After(ent.expiresAt) {
						externalPKCE.Delete(k)
					}
					return true
				})
				externalPKCE.Store(state, pkceEntry{verifier: verifier, clientID: clientID, expiresAt: now.Add(15 * time.Minute)})
				q.Set("code_challenge", challenge)
				q.Set("code_challenge_method", "S256")
			}
		}
		http.Redirect(w, r, provider.authorizeURL+"?"+q.Encode(), http.StatusFound)
	})

	mux.HandleFunc("GET /auth/{provider}/callback", func(w http.ResponseWriter, r *http.Request) {
		provider, ok := providers[r.PathValue("provider")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if !provider.publicClient && (provider.clientID == "" || provider.clientSecret == "") {
			http.Error(w, provider.name+" OAuth is not configured", http.StatusServiceUnavailable)
			return
		}
		if oauthErr := r.URL.Query().Get("error"); oauthErr != "" {
			http.Error(w, "Connection was not authorized. You can try again from WhatsApp.", http.StatusBadRequest)
			return
		}
		code, state := strings.TrimSpace(r.URL.Query().Get("code")), strings.TrimSpace(r.URL.Query().Get("state"))
		if code == "" || state == "" {
			http.Error(w, "Missing authorization code or state", http.StatusBadRequest)
			return
		}
		if users == nil || vault == nil {
			http.Error(w, "Secure account storage is unavailable", http.StatusServiceUnavailable)
			return
		}
		userID, _, err := users.ValidateAndConsumeOAuthState(r.Context(), state, provider.id)
		if err != nil {
			http.Error(w, "Invalid, expired, or already used authorization state", http.StatusBadRequest)
			return
		}
		var codeVerifier string
		if rawEntry, loaded := externalPKCE.LoadAndDelete(state); loaded {
			if ent, ok := rawEntry.(pkceEntry); ok && time.Now().Before(ent.expiresAt) {
				codeVerifier = ent.verifier
				if ent.clientID != "" {
					provider.clientID = ent.clientID
				}
			}
		}
		callback := cfg.BaseURL + "/auth/" + provider.id + "/callback"
		if provider.publicClient && provider.clientID == "" {
			if cid, regErr := resolveDynamicClientID(r.Context(), provider, callback); regErr == nil {
				provider.clientID = cid
			}
		}
		var zohoDC string
		if provider.id == "zoho" {
			dc, tokenBase := tools.ResolveZohoDC(r.URL.Query().Get("accounts-server"), r.URL.Query().Get("location"))
			zohoDC = dc
			provider.tokenURL = tokenBase + "/oauth/v2/token"
		}
		token, err := exchangeExternalOAuthCode(r.Context(), provider, callback, code, codeVerifier)
		if err != nil {
			log.Printf("[DUIT OAuth] %s token exchange failed for user %s: %v", provider.id, userID, err)
			http.Error(w, "Could not finish the connection. Try again from WhatsApp.", http.StatusBadGateway)
			return
		}
		if provider.id == "zoho" {
			token.Scope = tools.EncodeZohoTokenScope(zohoDC, token.Scope)
		}
		if err := vault.StoreOAuthToken(r.Context(), userID, provider.id, token); err != nil {
			log.Printf("[DUIT OAuth] %s token storage failed for user %s: %v", provider.id, userID, err)
			http.Error(w, "Could not securely save this connection", http.StatusInternalServerError)
			return
		}
		if bot != nil {
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_, _ = bot.SendMessage(ctx, userID, provider.name+" connected to DUIT.", "")
			}()
		}
		renderAuthSuccessPage(w, AuthPageConfig{Title: provider.name + " Connected", ServiceName: provider.name, Description: "Your account is now securely connected to DUIT.", BadgeText: provider.name + " connector", BotPhone: botPhone})
	})

	mux.HandleFunc("POST /auth/{provider}/token", func(w http.ResponseWriter, r *http.Request) {
		provider, ok := providers[r.PathValue("provider")]
		if !ok || (!provider.secretOnly && !provider.supportsSecretFallback) {
			http.NotFound(w, r)
			return
		}
		if users == nil || vault == nil {
			http.Error(w, "Secure account storage is unavailable", http.StatusServiceUnavailable)
			return
		}
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Invalid form submission", http.StatusBadRequest)
			return
		}
		state := strings.TrimSpace(r.FormValue("state"))
		secret := strings.TrimSpace(r.FormValue("secret"))
		tier := strings.ToLower(strings.TrimSpace(r.FormValue("tier")))
		if state == "" {
			http.Error(w, "Missing authorization state. Request a new link.", http.StatusBadRequest)
			return
		}
		userID, _, err := users.ValidateAndConsumeOAuthState(r.Context(), state, provider.id)
		if err != nil {
			http.Error(w, "Invalid or expired connect link. Request a new one.", http.StatusBadRequest)
			return
		}
		if secret == "" {
			newState, sErr := users.CreateOAuthState(r.Context(), userID, provider.id, "core")
			if sErr != nil {
				http.Error(w, "Please provide a valid token or key.", http.StatusBadRequest)
				return
			}
			renderSecretConnectPage(w, provider, newState, "Please paste a valid token or key.")
			return
		}
		accountLabel := provider.name + " connected"
		if bot != nil && bot.GetToolManager() != nil {
			verifiedLabel, vErr := bot.GetToolManager().VerifyConnectorSecret(r.Context(), provider.id, secret)
			if vErr != nil {
				newState, sErr := users.CreateOAuthState(r.Context(), userID, provider.id, "core")
				if sErr != nil {
					http.Error(w, vErr.Error(), http.StatusBadRequest)
					return
				}
				renderSecretConnectPage(w, provider, newState, vErr.Error())
				return
			}
			if verifiedLabel != "" {
				accountLabel = verifiedLabel
			}
		}
		tokType := "api_key"
		scopeVal := tier
		if provider.id == "github" {
			tokType = "pat"
			scopeVal = accountLabel
		} else if scopeVal != "economy" && scopeVal != "max" {
			scopeVal = "balanced"
		}
		if err := vault.StoreOAuthToken(r.Context(), userID, provider.id, &sentinel.OAuthTokenData{
			AccessToken: secret,
			TokenType:   tokType,
			Scope:       scopeVal,
		}); err != nil {
			http.Error(w, "Could not securely store credential", http.StatusInternalServerError)
			return
		}
		if bot != nil {
			go func() {
				sendCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_, _ = bot.SendMessage(sendCtx, userID, provider.name+" connected to DUIT.", "")
				bot.OnUserOAuthConnected(userID, provider.id)
			}()
		}
		renderAuthSuccessPage(w, AuthPageConfig{
			Title:       provider.name + " Connected",
			ServiceName: provider.name,
			Description: "Encrypted and saved in DUIT Sentinel Vault.",
			BadgeText:   accountLabel,
			BotPhone:    botPhone,
		})
	})
}

func renderSecretConnectPage(w http.ResponseWriter, p externalOAuthProvider, state, errMsg string) {
	tierHTML := ""
	if p.supportsTier {
		tierHTML = `<label class="lbl">Cost Efficiency Mode</label>
<select name="tier" class="inp">
  <option value="balanced" selected>Balanced (Cheap fast model first, auto-escalate)</option>
  <option value="economy">Economy (Lowest cost fast models only)</option>
  <option value="max">Max (Prefer flagship reasoning on heavy tasks)</option>
</select>`
	}
	errHTML := ""
	if errMsg != "" {
		errHTML = fmt.Sprintf(`<div class="err">%s</div>`, html.EscapeString(errMsg))
	}
	linkHTML := ""
	if p.setupURL != "" {
		linkHTML = fmt.Sprintf(`<a class="link" href="%s" target="_blank" rel="noopener noreferrer">Open %s Keys Page &rarr;</a>`, html.EscapeString(p.setupURL), html.EscapeString(p.name))
	}
	page := fmt.Sprintf(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="UTF-8"><meta name="viewport" content="width=device-width,initial-scale=1.0">
<title>Connect %s - DUIT</title>
<style>
  body{margin:0;min-height:100vh;display:flex;align-items:center;justify-content:center;background:#000;color:#f5f7fa;font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',Roboto,sans-serif;padding:1.25rem}
  .card{width:100%%;max-width:430px;background:#0d0d10;border:1px solid rgba(255,255,255,.1);border-radius:22px;padding:1.75rem}
  h1{margin:0 0 .5rem;font-size:1.35rem} p{margin:0 0 1.25rem;color:#94a3b8;font-size:.9rem;line-height:1.45}
  .lbl{display:block;font-size:.82rem;color:#cbd5e1;margin:.85rem 0 .35rem;font-weight:600}
  .inp{width:100%%;box-sizing:border-box;background:#16161b;color:#f8fafc;border:1px solid rgba(255,255,255,.14);border-radius:12px;padding:.75rem .9rem;font-size:.92rem}
  .btn{width:100%%;margin-top:1.1rem;background:#ff9500;color:#1a0b00;border:none;border-radius:14px;padding:.85rem;font-weight:700;font-size:.95rem;cursor:pointer}
  .err{background:rgba(239,68,68,.15);border:1px solid rgba(239,68,68,.35);color:#fca5a5;padding:.65rem .8rem;border-radius:10px;font-size:.85rem;margin-bottom:.75rem}
  .link{display:inline-block;margin-bottom:.75rem;color:#38bdf8;font-size:.85rem;text-decoration:none}
  .foot{margin-top:1rem;font-size:.75rem;color:#64748b;text-align:center}
</style>
</head>
<body>
<div class="card">
  <h1>Connect %s</h1>
  <p>%s</p>
  %s
  %s
  <form method="POST" action="/auth/%s/token">
    <input type="hidden" name="state" value="%s" />
    <label class="lbl">Token / API Key</label>
    <input class="inp" type="password" name="secret" placeholder="%s" required autocomplete="off" />
    %s
    <button class="btn" type="submit">Verify &amp; Connect</button>
  </form>
  <div class="foot">Encrypted with AES-256-GCM inside DUIT Sentinel Vault</div>
</div>
</body></html>`,
		html.EscapeString(p.name),
		html.EscapeString(p.name),
		html.EscapeString(p.setupHint),
		linkHTML,
		errHTML,
		html.EscapeString(p.id),
		html.EscapeString(state),
		html.EscapeString(p.placeholder),
		tierHTML,
	)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(page))
}

func exchangeExternalOAuthCode(ctx context.Context, p externalOAuthProvider, redirectURI, code, codeVerifier string) (*sentinel.OAuthTokenData, error) {
	form := url.Values{"code": {code}, "redirect_uri": {redirectURI}, "grant_type": {"authorization_code"}}
	if p.id != "notion" {
		form.Set("client_id", p.clientID)
		if !p.publicClient && p.clientSecret != "" {
			form.Set("client_secret", p.clientSecret)
		}
	}
	if codeVerifier != "" {
		form.Set("code_verifier", codeVerifier)
	}
	if p.resource != "" {
		form.Set("resource", p.resource)
	}
	var req *http.Request
	var err error
	if p.id == "notion" {
		payload, _ := json.Marshal(map[string]string{"grant_type": "authorization_code", "code": code, "redirect_uri": redirectURI})
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, p.tokenURL, strings.NewReader(string(payload)))
	} else if p.id == "jira" {
		payload, _ := json.Marshal(map[string]string{
			"grant_type":    "authorization_code",
			"client_id":     p.clientID,
			"client_secret": p.clientSecret,
			"code":          code,
			"redirect_uri":  redirectURI,
		})
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, p.tokenURL, strings.NewReader(string(payload)))
	} else {
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, p.tokenURL, strings.NewReader(form.Encode()))
	}
	if err != nil {
		return nil, err
	}
	if p.id == "notion" {
		req.SetBasicAuth(p.clientID, p.clientSecret)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Notion-Version", "2022-06-28")
	} else if p.id == "jira" {
		req.Header.Set("Content-Type", "application/json")
	} else {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	req.Header.Set("Accept", "application/json")
	resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("failed reading OAuth response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("provider rejected token exchange (HTTP %d)", resp.StatusCode)
	}
	var payload struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		TokenType    string `json:"token_type"`
		ExpiresIn    int    `json:"expires_in"`
		Scope        string `json:"scope"`
		OK           bool   `json:"ok"`
		Error        string `json:"error"`
		AuthedUser   struct {
			AccessToken  string `json:"access_token"`
			RefreshToken string `json:"refresh_token"`
			ExpiresIn    int    `json:"expires_in"`
			Scope        string `json:"scope"`
		} `json:"authed_user"`
	}
	if err := json.Unmarshal(bodyBytes, &payload); err != nil {
		return nil, fmt.Errorf("invalid OAuth response")
	}
	if p.id == "slack" && !payload.OK {
		if payload.Error != "" {
			return nil, fmt.Errorf("provider rejected token exchange: %s", payload.Error)
		}
		return nil, fmt.Errorf("provider rejected token exchange")
	}
	access := payload.AccessToken
	refresh := payload.RefreshToken
	expiresIn := payload.ExpiresIn
	if access == "" && p.id == "slack" && payload.AuthedUser.AccessToken != "" {
		access = payload.AuthedUser.AccessToken
		if refresh == "" {
			refresh = payload.AuthedUser.RefreshToken
		}
		if expiresIn == 0 {
			expiresIn = payload.AuthedUser.ExpiresIn
		}
	}
	if access == "" {
		return nil, fmt.Errorf("provider returned no access token")
	}
	tok := &sentinel.OAuthTokenData{AccessToken: access, RefreshToken: refresh, TokenType: payload.TokenType, ExpiresIn: expiresIn, Scope: payload.Scope, UserAccessToken: payload.AuthedUser.AccessToken, ClientID: p.clientID}
	if tok.ExpiresIn > 0 {
		tok.ExpiresAt = time.Now().Add(time.Duration(tok.ExpiresIn) * time.Second)
	}
	return tok, nil
}
