package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
)

var zohoAccountsByDC = map[string]string{
	"com":    "https://accounts.zoho.com",
	"in":     "https://accounts.zoho.in",
	"eu":     "https://accounts.zoho.eu",
	"com.au": "https://accounts.zoho.com.au",
	"jp":     "https://accounts.zoho.jp",
	"ca":     "https://accounts.zohocloud.ca",
	"sa":     "https://accounts.zoho.sa",
}

var zohoDCByLocation = map[string]string{
	"us":     "com",
	"com":    "com",
	"in":     "in",
	"eu":     "eu",
	"au":     "com.au",
	"com.au": "com.au",
	"jp":     "jp",
	"ca":     "ca",
	"sa":     "sa",
}

var zohoDCByHost = map[string]string{
	"accounts.zoho.com":      "com",
	"accounts.zoho.in":       "in",
	"accounts.zoho.eu":       "eu",
	"accounts.zoho.com.au":   "com.au",
	"accounts.zoho.jp":       "jp",
	"accounts.zohocloud.ca":  "ca",
	"accounts.zoho.sa":       "sa",
}

// ResolveZohoDC maps Zoho OAuth callback `accounts-server` or `location` to a verified Zoho TLD and accounts URL.
// Uses strict official Zoho host allowlists to prevent SSRF via untrusted callback query parameters.
func ResolveZohoDC(accountsServer, location string) (tld string, accountsBase string) {
	if raw := strings.TrimSpace(accountsServer); raw != "" {
		if u, err := url.Parse(raw); err == nil && strings.EqualFold(u.Scheme, "https") {
			if dc, ok := zohoDCByHost[strings.ToLower(u.Hostname())]; ok {
				return dc, zohoAccountsByDC[dc]
			}
		}
	}
	if loc := strings.ToLower(strings.TrimSpace(location)); loc != "" {
		if dc, ok := zohoDCByLocation[loc]; ok {
			return dc, zohoAccountsByDC[dc]
		}
	}
	if def := strings.TrimSpace(os.Getenv("ZOHO_ACCOUNTS_DOMAIN")); def != "" {
		if u, err := url.Parse(def); err == nil {
			if dc, ok := zohoDCByHost[strings.ToLower(u.Hostname())]; ok {
				return dc, zohoAccountsByDC[dc]
			}
		}
	}
	return "com", zohoAccountsByDC["com"]
}

// EncodeZohoTokenScope embeds the Zoho data-center TLD with OAuth scopes in Vault Token.Scope.
func EncodeZohoTokenScope(dc, scopes string) string {
	dc, _ = ResolveZohoDC("", dc)
	scopes = strings.TrimSpace(scopes)
	if scopes == "" {
		return "dc:" + dc
	}
	// Strip previous dc prefix if re-encoding
	if _, rawScopes := ParseZohoTokenScope(scopes); rawScopes != "" && strings.HasPrefix(scopes, "dc:") {
		scopes = rawScopes
	}
	return "dc:" + dc + "|" + scopes
}

// ParseZohoTokenScope extracts the Zoho data-center TLD and scopes stored by EncodeZohoTokenScope.
func ParseZohoTokenScope(scopeStr string) (dc string, scopes string) {
	s := strings.TrimSpace(scopeStr)
	if strings.HasPrefix(s, "dc:") {
		rest := strings.TrimPrefix(s, "dc:")
		if idx := strings.IndexByte(rest, '|'); idx >= 0 {
			candDC := strings.TrimSpace(rest[:idx])
			dc, _ = ResolveZohoDC("", candDC)
			return dc, strings.TrimSpace(rest[idx+1:])
		}
		dc, _ = ResolveZohoDC("", rest)
		return dc, ""
	}
	dc, _ = ResolveZohoDC("", "")
	return dc, s
}

func zohoServiceBases(dc string) (mailBase, calBase, apisBase string) {
	dc, _ = ResolveZohoDC("", dc)
	if dc == "ca" {
		return "https://mail.zohocloud.ca/api", "https://calendar.zohocloud.ca/api/v1", "https://www.zohoapis.ca"
	}
	return "https://mail.zoho." + dc + "/api", "https://calendar.zoho." + dc + "/api/v1", "https://www.zohoapis." + dc
}

func (m *ToolManager) zohoRequest(ctx context.Context, method, endpoint, token string, payload interface{}) ([]byte, error) {
	var body io.Reader
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Zoho-oauthtoken "+token)
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := m.httpClient
	if client == nil {
		client = &http.Client{Timeout: DefaultHTTPTimeout}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(raw))
		if len(msg) > 350 {
			msg = msg[:350] + "..."
		}
		return nil, fmt.Errorf("Zoho API returned HTTP %d: %s", resp.StatusCode, msg)
	}
	return raw, nil
}

func zohoParamString(params map[string]interface{}, key string) string {
	if params == nil {
		return ""
	}
	v, ok := params[key]
	if !ok || v == nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprintf("%v", v))
}

func (m *ToolManager) resolveZohoMailAccountID(ctx context.Context, mailBase, token, provided string) (string, string, error) {
	raw, err := m.zohoRequest(ctx, http.MethodGet, mailBase+"/accounts", token, nil)
	if err != nil {
		return "", "", err
	}
	var resp struct {
		Data []struct {
			AccountID      string `json:"accountId"`
			PrimaryEmail   string `json:"primaryEmailAddress"`
			MailboxAddress string `json:"mailboxAddress"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil || len(resp.Data) == 0 {
		if provided != "" {
			return provided, "", nil
		}
		return "", "", fmt.Errorf("no Zoho Mail accounts found")
	}
	if provided != "" {
		for _, a := range resp.Data {
			if a.AccountID == provided || strings.EqualFold(a.PrimaryEmail, provided) {
				addr := a.PrimaryEmail
				if addr == "" {
					addr = a.MailboxAddress
				}
				return a.AccountID, addr, nil
			}
		}
		return provided, "", nil
	}
	addr := resp.Data[0].PrimaryEmail
	if addr == "" {
		addr = resp.Data[0].MailboxAddress
	}
	return resp.Data[0].AccountID, addr, nil
}

func (m *ToolManager) executeZoho(ctx context.Context, token, dc, action string, params map[string]interface{}) (string, error) {
	if token == "" {
		return "", fmt.Errorf("Zoho Workspace is not connected")
	}
	action = strings.ToLower(strings.TrimSpace(action))
	mailBase, calBase, apisBase := zohoServiceBases(dc)

	switch action {
	// ---- Zoho Mail ----
	case "mail_list_accounts":
		raw, err := m.zohoRequest(ctx, http.MethodGet, mailBase+"/accounts", token, nil)
		if err != nil {
			return "", err
		}
		return WrapUntrustedWorkspace(string(raw)), nil

	case "mail_list_messages", "mail_search_messages":
		accID, _, err := m.resolveZohoMailAccountID(ctx, mailBase, token, zohoParamString(params, "account_id"))
		if err != nil {
			return "", err
		}
		limit := zohoParamString(params, "limit")
		if limit == "" {
			limit = "15"
		}
		q := zohoParamString(params, "query")
		endpoint := fmt.Sprintf("%s/accounts/%s/messages/view?limit=%s", mailBase, url.PathEscape(accID), url.QueryEscape(limit))
		if q != "" {
			endpoint = fmt.Sprintf("%s/accounts/%s/messages/search?searchKey=%s&limit=%s", mailBase, url.PathEscape(accID), url.QueryEscape(q), url.QueryEscape(limit))
		}
		raw, err := m.zohoRequest(ctx, http.MethodGet, endpoint, token, nil)
		if err != nil {
			return "", err
		}
		return WrapUntrustedWorkspace(string(raw)), nil

	case "mail_read_message":
		accID, _, err := m.resolveZohoMailAccountID(ctx, mailBase, token, zohoParamString(params, "account_id"))
		if err != nil {
			return "", err
		}
		folderID := zohoParamString(params, "folder_id")
		msgID := zohoParamString(params, "message_id")
		if folderID == "" || msgID == "" {
			return "", fmt.Errorf("folder_id and message_id are required to read a Zoho email")
		}
		endpoint := fmt.Sprintf("%s/accounts/%s/folders/%s/messages/%s/content", mailBase, url.PathEscape(accID), url.PathEscape(folderID), url.PathEscape(msgID))
		raw, err := m.zohoRequest(ctx, http.MethodGet, endpoint, token, nil)
		if err != nil {
			return "", err
		}
		return WrapUntrustedWorkspace(string(raw)), nil

	case "mail_send_email":
		accID, fromAddr, err := m.resolveZohoMailAccountID(ctx, mailBase, token, zohoParamString(params, "account_id"))
		if err != nil {
			return "", err
		}
		toAddr := zohoParamString(params, "to")
		subject := zohoParamString(params, "subject")
		content := zohoParamString(params, "body")
		if content == "" {
			content = zohoParamString(params, "content")
		}
		if toAddr == "" || subject == "" {
			return "", fmt.Errorf("to and subject are required for mail_send_email")
		}
		if explicitFrom := zohoParamString(params, "from"); explicitFrom != "" {
			fromAddr = explicitFrom
		}
		payload := map[string]interface{}{
			"fromAddress": fromAddr,
			"toAddress":   toAddr,
			"subject":     subject,
			"content":     content,
			"mailFormat":  "plaintext",
		}
		if cc := zohoParamString(params, "cc"); cc != "" {
			payload["ccAddress"] = cc
		}
		raw, err := m.zohoRequest(ctx, http.MethodPost, fmt.Sprintf("%s/accounts/%s/messages", mailBase, url.PathEscape(accID)), token, payload)
		if err != nil {
			return "", err
		}
		return "Sent email via Zoho Mail: " + string(raw), nil

	// ---- Zoho Calendar ----
	case "calendar_list":
		raw, err := m.zohoRequest(ctx, http.MethodGet, calBase+"/calendars", token, nil)
		if err != nil {
			return "", err
		}
		return WrapUntrustedWorkspace(string(raw)), nil

	case "calendar_list_events":
		calUID := zohoParamString(params, "calendar_uid")
		if calUID == "" {
			calUID = "primary"
		}
		qs := url.Values{}
		if r := zohoParamString(params, "range"); r != "" {
			qs.Set("range", r)
		}
		endpoint := fmt.Sprintf("%s/calendars/%s/events", calBase, url.PathEscape(calUID))
		if encoded := qs.Encode(); encoded != "" {
			endpoint += "?" + encoded
		}
		raw, err := m.zohoRequest(ctx, http.MethodGet, endpoint, token, nil)
		if err != nil {
			return "", err
		}
		return WrapUntrustedWorkspace(string(raw)), nil

	case "calendar_create_event":
		calUID := zohoParamString(params, "calendar_uid")
		if calUID == "" {
			// Resolve primary calendar UID cleanly
			calsRaw, err := m.zohoRequest(ctx, http.MethodGet, calBase+"/calendars", token, nil)
			if err != nil {
				return "", err
			}
			var calsResp struct {
				Calendars []struct {
					UID       string `json:"uid"`
					IsDefault bool   `json:"isdefault"`
				} `json:"calendars"`
			}
			if json.Unmarshal(calsRaw, &calsResp) == nil && len(calsResp.Calendars) > 0 {
				calUID = calsResp.Calendars[0].UID
				for _, c := range calsResp.Calendars {
					if c.IsDefault {
						calUID = c.UID
						break
					}
				}
			}
			if calUID == "" {
				return "", fmt.Errorf("could not determine Zoho Calendar UID; pass calendar_uid")
			}
		}
		title := zohoParamString(params, "title")
		start := zohoParamString(params, "start")
		end := zohoParamString(params, "end")
		if title == "" || start == "" || end == "" {
			return "", fmt.Errorf("title, start, and end (e.g. yyyyMMddTHHmmssZ) are required for calendar_create_event")
		}
		tz := zohoParamString(params, "timezone")
		if tz == "" {
			tz = "Asia/Kolkata"
		}
		evObj := map[string]interface{}{
			"title": title,
			"dateandtime": map[string]string{
				"start":    start,
				"end":      end,
				"timezone": tz,
			},
			"description": zohoParamString(params, "description"),
		}
		evBytes, _ := json.Marshal(evObj)
		endpoint := fmt.Sprintf("%s/calendars/%s/events?eventdata=%s", calBase, url.PathEscape(calUID), url.QueryEscape(string(evBytes)))
		raw, err := m.zohoRequest(ctx, http.MethodPost, endpoint, token, nil)
		if err != nil {
			return "", err
		}
		return "Created Zoho Calendar event: " + string(raw), nil

	// ---- Zoho Tasks ----
	case "tasks_list":
		raw, err := m.zohoRequest(ctx, http.MethodGet, mailBase+"/tasks/me", token, nil)
		if err != nil {
			return "", err
		}
		return WrapUntrustedWorkspace(string(raw)), nil

	case "tasks_create":
		title := zohoParamString(params, "title")
		if title == "" {
			return "", fmt.Errorf("title is required for tasks_create")
		}
		payload := map[string]interface{}{
			"title":   title,
			"notes":   zohoParamString(params, "notes"),
			"dueDate": zohoParamString(params, "due_date"),
		}
		raw, err := m.zohoRequest(ctx, http.MethodPost, mailBase+"/tasks/me", token, payload)
		if err != nil {
			return "", err
		}
		return "Created Zoho Task: " + string(raw), nil

	case "tasks_complete":
		taskID := zohoParamString(params, "task_id")
		if taskID == "" {
			return "", fmt.Errorf("task_id is required for tasks_complete")
		}
		payload := map[string]interface{}{"status": "completed"}
		raw, err := m.zohoRequest(ctx, http.MethodPut, mailBase+"/tasks/me/"+url.PathEscape(taskID), token, payload)
		if err != nil {
			return "", err
		}
		return "Completed Zoho Task: " + string(raw), nil

	// ---- Zoho WorkDrive ----
	case "workdrive_list_teams":
		raw, err := m.zohoRequest(ctx, http.MethodGet, apisBase+"/workdrive/api/v1/users/me/teams", token, nil)
		if err != nil {
			return "", err
		}
		return WrapUntrustedWorkspace(string(raw)), nil

	case "workdrive_list_files", "workdrive_search":
		teamID := zohoParamString(params, "team_id")
		folderID := zohoParamString(params, "folder_id")
		q := zohoParamString(params, "query")
		var endpoint string
		if folderID != "" {
			endpoint = fmt.Sprintf("%s/workdrive/api/v1/files/%s/files", apisBase, url.PathEscape(folderID))
		} else if teamID != "" && q != "" {
			endpoint = fmt.Sprintf("%s/workdrive/api/v1/teams/%s/records?search%%5Ball%%5D=%s", apisBase, url.PathEscape(teamID), url.QueryEscape(q))
		} else if teamID != "" {
			endpoint = fmt.Sprintf("%s/workdrive/api/v1/teams/%s/teamfolders", apisBase, url.PathEscape(teamID))
		} else {
			return "", fmt.Errorf("folder_id or team_id is required for WorkDrive listing/search (call workdrive_list_teams first)")
		}
		raw, err := m.zohoRequest(ctx, http.MethodGet, endpoint, token, nil)
		if err != nil {
			return "", err
		}
		return WrapUntrustedWorkspace(string(raw)), nil

	// ---- Zoho CRM ----
	case "crm_list_records", "crm_search_records":
		module := zohoParamString(params, "module")
		if module == "" {
			module = "Leads"
		}
		q := zohoParamString(params, "query")
		endpoint := fmt.Sprintf("%s/crm/v6/%s?per_page=20", apisBase, url.PathEscape(module))
		if q != "" {
			endpoint = fmt.Sprintf("%s/crm/v6/%s/search?word=%s&per_page=20", apisBase, url.PathEscape(module), url.QueryEscape(q))
		}
		raw, err := m.zohoRequest(ctx, http.MethodGet, endpoint, token, nil)
		if err != nil {
			return "", err
		}
		return WrapUntrustedWorkspace(string(raw)), nil

	case "crm_upsert_record":
		module := zohoParamString(params, "module")
		if module == "" {
			module = "Leads"
		}
		dataObj, ok := params["data"]
		if !ok || dataObj == nil {
			return "", fmt.Errorf("data object is required for crm_upsert_record")
		}
		payload := map[string]interface{}{"data": []interface{}{dataObj}}
		raw, err := m.zohoRequest(ctx, http.MethodPost, fmt.Sprintf("%s/crm/v6/%s/upsert", apisBase, url.PathEscape(module)), token, payload)
		if err != nil {
			return "", err
		}
		return "Saved Zoho CRM record: " + string(raw), nil

	// ---- Zoho Books ----
	case "books_list_organizations":
		raw, err := m.zohoRequest(ctx, http.MethodGet, apisBase+"/books/v3/organizations", token, nil)
		if err != nil {
			return "", err
		}
		return WrapUntrustedWorkspace(string(raw)), nil

	case "books_list_invoices", "books_list_contacts":
		resource := "invoices"
		if action == "books_list_contacts" {
			resource = "contacts"
		}
		endpoint := fmt.Sprintf("%s/books/v3/%s", apisBase, resource)
		if orgID := zohoParamString(params, "organization_id"); orgID != "" {
			endpoint += "?organization_id=" + url.QueryEscape(orgID)
		}
		raw, err := m.zohoRequest(ctx, http.MethodGet, endpoint, token, nil)
		if err != nil {
			return "", err
		}
		return WrapUntrustedWorkspace(string(raw)), nil

	case "books_create_invoice":
		dataObj, ok := params["data"]
		if !ok || dataObj == nil {
			return "", fmt.Errorf("data object is required for books_create_invoice")
		}
		endpoint := apisBase + "/books/v3/invoices"
		if orgID := zohoParamString(params, "organization_id"); orgID != "" {
			endpoint += "?organization_id=" + url.QueryEscape(orgID)
		}
		raw, err := m.zohoRequest(ctx, http.MethodPost, endpoint, token, dataObj)
		if err != nil {
			return "", err
		}
		return "Created Zoho Books invoice: " + string(raw), nil

	default:
		return "", fmt.Errorf("unknown Zoho action: %s", action)
	}
}
