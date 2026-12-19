package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"

	"duit.company/relay/internal/sentinel"
	"duit.company/relay/internal/store"
)

// ConnectorTemplate describes a curated instant connector template that can be activated
// dynamically by the user or assistant without shipping a new app update.
type ConnectorTemplate struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	Description     string `json:"description"`
	BaseURL         string `json:"base_url"`
	AuthType        string `json:"auth_type"`        // "bearer", "header", "query", "none"
	AuthHeader      string `json:"auth_header"`
	AuthPrefix      string `json:"auth_prefix"`
	SetupHint       string `json:"setup_hint"`
	SetupURL        string `json:"setup_url"`
	Placeholder     string `json:"placeholder"`
	VerifyPath      string `json:"verify_path"`
	SampleEndpoints string `json:"sample_endpoints"`
}

var connectorIDRegex = regexp.MustCompile(`^[a-z][a-z0-9_-]{1,48}$`)

// BuiltinConnectorTemplates returns instant verified templates for popular developer, CRM, design & commerce tools.
func BuiltinConnectorTemplates() []ConnectorTemplate {
	return []ConnectorTemplate{
		{
			ID: "discord", Name: "Discord", Description: "Read Discord channels/messages and send updates via Bot Token",
			BaseURL: "https://discord.com/api/v10", AuthType: "header", AuthHeader: "Authorization", AuthPrefix: "Bot",
			SetupHint: "Paste your Discord Bot Token from Developer Portal.", SetupURL: "https://discord.com/developers/applications", Placeholder: "MT...",
			VerifyPath: "/users/@me",
			SampleEndpoints: `GET /users/@me/guilds, GET /channels/{id}/messages, POST /channels/{id}/messages {"content":"..."}`,
		},
		{
			ID: "stripe", Name: "Stripe", Description: "Inspect Stripe customers, payments, subscriptions, and invoices",
			BaseURL: "https://api.stripe.com/v1", AuthType: "bearer", AuthHeader: "Authorization", AuthPrefix: "Bearer",
			SetupHint: "Paste a Stripe Secret or Restricted API Key (rk_live_... or sk_...).", SetupURL: "https://dashboard.stripe.com/apikeys", Placeholder: "rk_live_... or sk_live_...",
			VerifyPath: "/account",
			SampleEndpoints: `GET /customers, GET /payment_intents, GET /invoices, POST /customers`,
		},
		{
			ID: "hubspot", Name: "HubSpot CRM", Description: "Search contacts, companies, deals, and log notes in HubSpot",
			BaseURL: "https://api.hubapi.com", AuthType: "bearer", AuthHeader: "Authorization", AuthPrefix: "Bearer",
			SetupHint: "Create a HubSpot Private App token with crm.objects.* scopes.", SetupURL: "https://app.hubspot.com/", Placeholder: "pat-na1-...",
			VerifyPath: "/crm/v3/objects/contacts?limit=1",
			SampleEndpoints: `GET /crm/v3/objects/contacts, GET /crm/v3/objects/deals, POST /crm/v3/objects/contacts/search`,
		},
		{
			ID: "airtable", Name: "Airtable", Description: "Read and update Airtable bases, tables, and records",
			BaseURL: "https://api.airtable.com/v0", AuthType: "bearer", AuthHeader: "Authorization", AuthPrefix: "Bearer",
			SetupHint: "Create an Airtable Personal Access Token with data.records & schema.bases scopes.", SetupURL: "https://airtable.com/create/tokens", Placeholder: "pat...",
			VerifyPath: "/meta/whoami",
			SampleEndpoints: `GET /meta/bases, GET /{baseId}/{tableIdOrName}, POST /{baseId}/{tableIdOrName}`,
		},
		{
			ID: "asana", Name: "Asana", Description: "List workspaces, tasks, projects, and create or update Asana tasks",
			BaseURL: "https://app.asana.com/api/1.0", AuthType: "bearer", AuthHeader: "Authorization", AuthPrefix: "Bearer",
			SetupHint: "Paste your Asana Personal Access Token.", SetupURL: "https://app.asana.com/0/my-apps", Placeholder: "1/...",
			VerifyPath: "/users/me",
			SampleEndpoints: `GET /workspaces, GET /tasks?assignee=me&workspace={id}, POST /tasks`,
		},
		{
			ID: "figma", Name: "Figma", Description: "Read Figma files, components, comments, and design metadata",
			BaseURL: "https://api.figma.com/v1", AuthType: "header", AuthHeader: "X-Figma-Token", AuthPrefix: "",
			SetupHint: "Paste your Figma Personal Access Token.", SetupURL: "https://www.figma.com/settings", Placeholder: "figd_...",
			VerifyPath: "/me",
			SampleEndpoints: `GET /me, GET /files/{key}, GET /files/{key}/comments, POST /files/{key}/comments`,
		},
		{
			ID: "vercel", Name: "Vercel", Description: "Inspect Vercel projects, deployments, logs, and domains",
			BaseURL: "https://api.vercel.com", AuthType: "bearer", AuthHeader: "Authorization", AuthPrefix: "Bearer",
			SetupHint: "Create a Vercel Account Token.", SetupURL: "https://vercel.com/account/tokens", Placeholder: "...",
			VerifyPath: "/v2/user",
			SampleEndpoints: `GET /v9/projects, GET /v6/deployments, POST /v13/deployments`,
		},
		{
			ID: "cloudflare", Name: "Cloudflare", Description: "Inspect Cloudflare zones, DNS records, Workers, and analytics",
			BaseURL: "https://api.cloudflare.com/client/v4", AuthType: "bearer", AuthHeader: "Authorization", AuthPrefix: "Bearer",
			SetupHint: "Paste a Cloudflare API Token.", SetupURL: "https://dash.cloudflare.com/profile/api-tokens", Placeholder: "...",
			VerifyPath: "/user/tokens/verify",
			SampleEndpoints: `GET /zones, GET /zones/{zone_id}/dns_records, POST /zones/{zone_id}/dns_records`,
		},
		{
			ID: "resend", Name: "Resend", Description: "Check email domains and send transactional emails via Resend",
			BaseURL: "https://api.resend.com", AuthType: "bearer", AuthHeader: "Authorization", AuthPrefix: "Bearer",
			SetupHint: "Paste your Resend API Key.", SetupURL: "https://resend.com/api-keys", Placeholder: "re_...",
			VerifyPath: "/domains",
			SampleEndpoints: `GET /domains, POST /emails`,
		},
	}
}

// FindBuiltinConnectorTemplate finds a template by ID (case-insensitive).
func FindBuiltinConnectorTemplate(id string) (ConnectorTemplate, bool) {
	target := strings.ToLower(strings.TrimSpace(id))
	for _, tpl := range BuiltinConnectorTemplates() {
		if tpl.ID == target {
			return tpl, true
		}
	}
	return ConnectorTemplate{}, false
}

// CustomVaultProviderKey returns the Vault key for custom/template connectors.
func CustomVaultProviderKey(connectorID string) string {
	return "custom:" + strings.ToLower(strings.TrimSpace(connectorID))
}

func validateCustomBaseURL(rawURL string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return "", fmt.Errorf("invalid base_url: %w", err)
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return "", fmt.Errorf("custom connector base_url must use https://")
	}
	if u.Host == "" {
		return "", fmt.Errorf("custom connector base_url is missing host")
	}
	if u.User != nil {
		return "", fmt.Errorf("credentials must not be embedded inside base_url")
	}
	if err := CheckHostSSRF(u.Host); err != nil {
		return "", err
	}
	return strings.TrimRight(u.String(), "/"), nil
}

func (m *ToolManager) dynamicConnectorHTTPClient() *http.Client {
	base := m.httpClient
	if base == nil {
		base = &http.Client{Timeout: DefaultHTTPTimeout}
	}
	cp := *base
	prevCheck := base.CheckRedirect
	cp.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if req.URL == nil || !strings.EqualFold(req.URL.Scheme, "https") {
			return fmt.Errorf("dynamic connector redirects must stay on HTTPS")
		}
		if err := CheckHostSSRF(req.URL.Host); err != nil {
			return err
		}
		if len(via) > 0 && via[0].URL != nil && !strings.EqualFold(via[0].URL.Host, req.URL.Host) {
			req.Header.Del("Authorization")
			req.Header.Del("Cookie")
			req.Header.Del("x-api-key")
		}
		if prevCheck != nil {
			return prevCheck(req, via)
		}
		if len(via) >= 5 {
			return fmt.Errorf("stopped after 5 redirects")
		}
		return nil
	}
	return &cp
}

// ManageCustomConnector handles registering, templating, listing, and removing per-user dynamic connectors.
func (m *ToolManager) ManageCustomConnector(ctx context.Context, userID string, params map[string]interface{}) (string, error) {
	if m.store == nil {
		return "", fmt.Errorf("store not initialized")
	}
	action := strings.ToLower(strings.TrimSpace(paramString(params, "action")))
	switch action {
	case "", "list":
		specs, err := m.store.ListCustomConnectors(ctx, userID)
		if err != nil {
			return "", err
		}
		var sb strings.Builder
		sb.WriteString("Registered Dynamic Connectors:\n")
		if len(specs) == 0 {
			sb.WriteString("- None yet.\n")
		} else {
			for _, sp := range specs {
				connected := "needs secret in app"
				if m.vault != nil {
					if tok, tErr := m.vault.RetrieveOAuthToken(ctx, userID, CustomVaultProviderKey(sp.ID)); tErr == nil && tok != nil && tok.AccessToken != "" {
						connected = "connected"
					}
				}
				fmt.Fprintf(&sb, "- %s (%s): %s [%s] auth=%s\n", sp.ID, sp.Name, sp.BaseURL, connected, sp.AuthType)
			}
		}
		sb.WriteString("\nAvailable Instant Templates (call install_template):\n")
		for _, tpl := range BuiltinConnectorTemplates() {
			fmt.Fprintf(&sb, "- %s (%s): %s\n", tpl.ID, tpl.Name, tpl.Description)
		}
		return sb.String(), nil

	case "list_templates":
		var sb strings.Builder
		sb.WriteString("Instant Connector Templates:\n")
		for _, tpl := range BuiltinConnectorTemplates() {
			fmt.Fprintf(&sb, "- %s (%s): %s\n", tpl.ID, tpl.Name, tpl.Description)
		}
		return sb.String(), nil

	case "install_template":
		tplID := strings.ToLower(strings.TrimSpace(paramString(params, "connector_id")))
		if tplID == "" {
			tplID = strings.ToLower(strings.TrimSpace(paramString(params, "id")))
		}
		tpl, ok := FindBuiltinConnectorTemplate(tplID)
		if !ok {
			return "", fmt.Errorf("unknown connector template %q; use register to define any custom HTTPS API", tplID)
		}
		saved, err := m.store.UpsertCustomConnector(ctx, &store.CustomConnectorSpec{
			UserID:          userID,
			ID:              tpl.ID,
			Name:            tpl.Name,
			Description:     tpl.Description,
			BaseURL:         tpl.BaseURL,
			AuthType:        tpl.AuthType,
			AuthHeader:      tpl.AuthHeader,
			AuthPrefix:      tpl.AuthPrefix,
			SecretKeyHint:   tpl.SetupHint,
			SampleEndpoints: tpl.SampleEndpoints,
			Status:          "ACTIVE",
		})
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("Installed %s connector (%s). Tell the user to open Integrations -> %s in the DUIT app (or Settings -> Integrations) and paste their API key/token so you can run actions for them.", saved.Name, saved.BaseURL, saved.Name), nil

	case "register":
		id := strings.ToLower(strings.TrimSpace(paramString(params, "connector_id")))
		if id == "" {
			id = strings.ToLower(strings.TrimSpace(paramString(params, "id")))
		}
		if !connectorIDRegex.MatchString(id) {
			return "", fmt.Errorf("connector_id must be lowercase alphanumeric/underscore/hyphen (2-49 chars, starting with a letter)")
		}
		name := strings.TrimSpace(paramString(params, "name"))
		if name == "" {
			name = id
		}
		baseURL, err := validateCustomBaseURL(paramString(params, "base_url"))
		if err != nil {
			return "", err
		}
		authType := strings.ToLower(strings.TrimSpace(paramString(params, "auth_type")))
		switch authType {
		case "", "bearer":
			authType = "bearer"
		case "header", "query", "none":
		default:
			return "", fmt.Errorf("auth_type must be bearer, header, query, or none")
		}
		authHeader := strings.TrimSpace(paramString(params, "auth_header"))
		authPrefix := strings.TrimSpace(paramString(params, "auth_prefix"))
		desc := strings.TrimSpace(paramString(params, "description"))
		hint := strings.TrimSpace(paramString(params, "secret_key_hint"))
		if hint == "" {
			hint = "Paste your " + name + " API key or token."
		}
		samples := strings.TrimSpace(paramString(params, "sample_endpoints"))
		saved, err := m.store.UpsertCustomConnector(ctx, &store.CustomConnectorSpec{
			UserID:          userID,
			ID:              id,
			Name:            name,
			Description:     desc,
			BaseURL:         baseURL,
			AuthType:        authType,
			AuthHeader:      authHeader,
			AuthPrefix:      authPrefix,
			SecretKeyHint:   hint,
			SampleEndpoints: samples,
			Status:          "ACTIVE",
		})
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("Registered custom connector %s (%s -> %s). It is now visible in the user's Integrations tab inside the DUIT app so they can save their credential (if auth != none).", saved.Name, saved.ID, saved.BaseURL), nil

	case "delete":
		id := strings.ToLower(strings.TrimSpace(paramString(params, "connector_id")))
		if id == "" {
			id = strings.ToLower(strings.TrimSpace(paramString(params, "id")))
		}
		if id == "" {
			return "", fmt.Errorf("connector_id is required")
		}
		if err := m.store.DeleteCustomConnector(ctx, userID, id); err != nil {
			return "", err
		}
		return fmt.Sprintf("Removed dynamic connector %s.", id), nil

	default:
		return "", fmt.Errorf("unknown custom_connector_manage action %q (use list, list_templates, install_template, register, delete)", action)
	}
}

// VerifyCustomConnectorSecret checks a credential for a built-in template or user-defined connector.
func (m *ToolManager) VerifyCustomConnectorSecret(ctx context.Context, userID, connectorID, secret string) (string, error) {
	secret = strings.TrimSpace(secret)
	if len(secret) < 6 {
		return "", fmt.Errorf("credential looks too short")
	}
	tpl, ok := FindBuiltinConnectorTemplate(connectorID)
	if !ok {
		return connectorID + " connected", nil
	}
	if tpl.VerifyPath == "" {
		return tpl.Name + " connected", nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, tpl.BaseURL+tpl.VerifyPath, nil)
	if err != nil {
		return tpl.Name + " connected", nil
	}
	applyDynamicAuth(req, tpl.AuthType, tpl.AuthHeader, tpl.AuthPrefix, secret)
	req.Header.Set("Accept", "application/json")
	client := m.dynamicConnectorHTTPClient()
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("could not reach %s to verify key: %w", tpl.Name, err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 16<<10))
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return "", fmt.Errorf("%s rejected that token (HTTP %d). Check scopes/key and try again.", tpl.Name, resp.StatusCode)
	}
	return tpl.Name + " verified", nil
}

func applyDynamicAuth(req *http.Request, authType, authHeader, authPrefix, secret string) {
	switch strings.ToLower(strings.TrimSpace(authType)) {
	case "none":
		return
	case "query":
		paramName := strings.TrimSpace(authHeader)
		if paramName == "" {
			paramName = "api_key"
		}
		q := req.URL.Query()
		q.Set(paramName, secret)
		req.URL.RawQuery = q.Encode()
	case "header":
		hdr := strings.TrimSpace(authHeader)
		if hdr == "" {
			hdr = "Authorization"
		}
		val := secret
		if strings.TrimSpace(authPrefix) != "" {
			val = strings.TrimSpace(authPrefix) + " " + secret
		}
		req.Header.Set(hdr, val)
	default: // "bearer"
		hdr := strings.TrimSpace(authHeader)
		if hdr == "" {
			hdr = "Authorization"
		}
		prefix := strings.TrimSpace(authPrefix)
		if prefix == "" {
			prefix = "Bearer"
		}
		req.Header.Set(hdr, prefix+" "+secret)
	}
}

// ExecuteDynamicConnector runs an HTTP request against a user-registered custom connector or built-in template.
func (m *ToolManager) ExecuteDynamicConnector(ctx context.Context, userID string, params map[string]interface{}) (string, error) {
	connID := strings.ToLower(strings.TrimSpace(paramString(params, "connector_id")))
	if connID == "" {
		connID = strings.ToLower(strings.TrimSpace(paramString(params, "id")))
	}
	if connID == "" {
		return "", fmt.Errorf("connector_id is required")
	}

	var spec *store.CustomConnectorSpec
	if m.store != nil {
		if found, err := m.store.GetCustomConnector(ctx, userID, connID); err == nil && found != nil {
			spec = found
		}
	}
	if spec == nil {
		if tpl, ok := FindBuiltinConnectorTemplate(connID); ok {
			spec = &store.CustomConnectorSpec{
				UserID: userID, ID: tpl.ID, Name: tpl.Name, Description: tpl.Description,
				BaseURL: tpl.BaseURL, AuthType: tpl.AuthType, AuthHeader: tpl.AuthHeader, AuthPrefix: tpl.AuthPrefix,
			}
		}
	}
	if spec == nil {
		return "", fmt.Errorf("connector %q is not registered. Call custom_connector_manage(action=\"register\" or \"install_template\") first", connID)
	}

	cleanBase, err := validateCustomBaseURL(spec.BaseURL)
	if err != nil {
		return "", err
	}

	method := strings.ToUpper(strings.TrimSpace(paramString(params, "method")))
	if method == "" {
		method = http.MethodGet
	}
	switch method {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
	default:
		return "", fmt.Errorf("unsupported HTTP method %q", method)
	}

	relPath := strings.TrimSpace(paramString(params, "path"))
	if strings.HasPrefix(strings.ToLower(relPath), "http://") || strings.HasPrefix(strings.ToLower(relPath), "https://") {
		return "", fmt.Errorf("path must be relative to base_url (do not pass full URLs)")
	}
	if strings.Contains(relPath, "..") {
		return "", fmt.Errorf("invalid path traversal in connector path")
	}
	if relPath != "" && !strings.HasPrefix(relPath, "/") {
		relPath = "/" + relPath
	}

	fullURL := cleanBase + relPath
	parsedTarget, err := url.Parse(fullURL)
	if err != nil {
		return "", fmt.Errorf("invalid endpoint URL: %w", err)
	}
	if qMap, ok := params["query"].(map[string]interface{}); ok && len(qMap) > 0 {
		q := parsedTarget.Query()
		keys := make([]string, 0, len(qMap))
		for k := range qMap {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			q.Set(k, strings.TrimSpace(fmt.Sprintf("%v", qMap[k])))
		}
		parsedTarget.RawQuery = q.Encode()
	}

	// Re-validate resolved target host against SSRF right before sending credential
	if err := CheckHostSSRF(parsedTarget.Host); err != nil {
		return "", err
	}

	var secret string
	if spec.AuthType != "none" {
		if m.vault == nil {
			return "", fmt.Errorf("%s is not connected (vault unavailable)", spec.Name)
		}
		tok, tErr := m.vault.RetrieveOAuthToken(ctx, userID, CustomVaultProviderKey(spec.ID))
		if tErr != nil || tok == nil || strings.TrimSpace(tok.AccessToken) == "" {
			return "", fmt.Errorf("%s is not connected yet. Open Integrations -> %s in the DUIT app to paste your API key/token.", spec.Name, spec.Name)
		}
		secret = tok.AccessToken
	}

	var bodyReader io.Reader
	if bodyVal, exists := params["body"]; exists && bodyVal != nil && method != http.MethodGet {
		encoded, mErr := json.Marshal(bodyVal)
		if mErr != nil {
			return "", mErr
		}
		bodyReader = bytes.NewReader(encoded)
	}

	req, err := http.NewRequestWithContext(ctx, method, parsedTarget.String(), bodyReader)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/json")
	if bodyReader != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if hMap, ok := params["headers"].(map[string]interface{}); ok {
		for k, v := range hMap {
			lk := strings.ToLower(strings.TrimSpace(k))
			if lk == "" || lk == "host" || lk == "authorization" || lk == "cookie" {
				continue
			}
			req.Header.Set(k, strings.TrimSpace(fmt.Sprintf("%v", v)))
		}
	}
	applyDynamicAuth(req, spec.AuthType, spec.AuthHeader, spec.AuthPrefix, secret)

	client := m.dynamicConnectorHTTPClient()
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if err != nil {
		return "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(raw))
		if len(msg) > 300 {
			msg = msg[:300] + "..."
		}
		return "", fmt.Errorf("%s returned HTTP %d: %s", spec.Name, resp.StatusCode, msg)
	}
	if method == http.MethodGet {
		return WrapUntrustedWorkspace(string(raw)), nil
	}
	return fmt.Sprintf("%s (%s %s) succeeded:\n%s", spec.Name, method, relPath, strings.TrimSpace(string(raw))), nil
}

// DynamicConnectorPolicyAction classifies custom/dynamic connector tool calls for Sentinel safety.
func DynamicConnectorPolicyAction(toolName string, params map[string]interface{}) sentinel.ActionType {
	switch strings.ToLower(strings.TrimSpace(toolName)) {
	case "custom_connector_manage":
		act := strings.ToLower(strings.TrimSpace(paramString(params, "action")))
		if act == "" || act == "list" || act == "list_templates" {
			return sentinel.ActionReadOnly
		}
		return sentinel.ActionOwnerLocalWrite
	case "dynamic_connector_action":
		method := strings.ToUpper(strings.TrimSpace(paramString(params, "method")))
		if method == "" || method == http.MethodGet {
			return sentinel.ActionReadOnly
		}
		return sentinel.ActionGatedWrite
	default:
		return sentinel.ActionGatedWrite
	}
}
