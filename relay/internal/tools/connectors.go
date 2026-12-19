package tools

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"duit.company/relay/internal/sentinel"
)

// ExecuteExternalConnector dispatches only documented API operations. Reads return
// untrusted content; writes are gated by Sentinel before this function is reached.
func (m *ToolManager) ExecuteExternalConnector(ctx context.Context, userID, provider string, params map[string]interface{}) (string, error) {
	creds, err := m.GetExternalOAuthToken(ctx, userID, provider)
	if err != nil || creds == nil || creds.AccessToken == "" {
		return "", fmt.Errorf("%s is not connected; use connect %s first", provider, provider)
	}
	action, _ := params["action"].(string)
	if provider == "slack" && action == "search_messages" {
		if creds.UserAccessToken == "" {
			return "", fmt.Errorf("Slack search access is missing; reconnect Slack with search permissions")
		}
		creds.AccessToken = creds.UserAccessToken
	}
	switch provider {
	case "github":
		return m.executeGitHub(ctx, creds.AccessToken, action, params)
	case "notion":
		return m.executeNotion(ctx, creds.AccessToken, action, params)
	case "slack":
		return m.executeSlack(ctx, creds.AccessToken, action, params)
	case "linear":
		return m.executeLinear(ctx, creds.AccessToken, action, params)
	case "jira":
		return m.executeJira(ctx, creds.AccessToken, action, params)
	case "zoho":
		dc, _ := ParseZohoTokenScope(creds.Scope)
		return m.executeZoho(ctx, creds.AccessToken, dc, action, params)
	default:
		return "", fmt.Errorf("unsupported connector: %s", provider)
	}
}

func (m *ToolManager) GetExternalOAuthToken(ctx context.Context, userID, provider string) (*sentinel.OAuthTokenData, error) {
	if m.vault == nil {
		return nil, fmt.Errorf("%s is not connected", provider)
	}
	unlock := m.lockResource("oauth-refresh:" + provider + ":" + userID)
	defer unlock()
	token, err := m.vault.RetrieveOAuthToken(ctx, userID, provider)
	if err != nil {
		return nil, err
	}
	supportsRefresh := provider == "slack" || provider == "linear" || provider == "jira" || provider == "zoho"
	if !supportsRefresh || token.ExpiresAt.IsZero() || time.Now().Add(time.Minute).Before(token.ExpiresAt) {
		return token, nil
	}
	if token.RefreshToken == "" {
		return nil, fmt.Errorf("%s token expired; reconnect %s", strings.Title(provider), provider)
	}
	m.mu.RLock()
	creds := m.externalOAuthCredentials[provider]
	m.mu.RUnlock()
	if creds[0] == "" || creds[1] == "" {
		return nil, fmt.Errorf("%s token refresh is not configured", provider)
	}
	var req *http.Request
	if provider == "jira" {
		payload, _ := json.Marshal(map[string]string{
			"grant_type":    "refresh_token",
			"client_id":     creds[0],
			"client_secret": creds[1],
			"refresh_token": token.RefreshToken,
		})
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, "https://auth.atlassian.com/oauth/token", bytes.NewReader(payload))
		if err == nil {
			req.Header.Set("Content-Type", "application/json")
		}
	} else if provider == "zoho" {
		zohoDC, _ := ParseZohoTokenScope(token.Scope)
		_, accountsBase := ResolveZohoDC("", zohoDC)
		tokenURL := accountsBase + "/oauth/v2/token"
		form := url.Values{
			"client_id":     {creds[0]},
			"client_secret": {creds[1]},
			"grant_type":    {"refresh_token"},
			"refresh_token": {token.RefreshToken},
		}
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
		if err == nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
	} else {
		tokenURL := "https://slack.com/api/oauth.v2.access"
		if provider == "linear" {
			tokenURL = "https://api.linear.app/oauth/token"
		}
		form := url.Values{"client_id": {creds[0]}, "client_secret": {creds[1]}, "grant_type": {"refresh_token"}, "refresh_token": {token.RefreshToken}}
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
		if err == nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
	}
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	client := m.httpClient
	if client == nil {
		client = &http.Client{Timeout: DefaultHTTPTimeout}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var refreshed struct {
		OK           bool   `json:"ok"`
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int    `json:"expires_in"`
		Scope        string `json:"scope"`
		TokenType    string `json:"token_type"`
		AuthedUser   struct {
			AccessToken string `json:"access_token"`
		} `json:"authed_user"`
		Error string `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&refreshed); err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || (provider == "slack" && !refreshed.OK) || refreshed.AccessToken == "" {
		return nil, fmt.Errorf("%s token refresh failed; reconnect %s", provider, provider)
	}
	token.AccessToken = refreshed.AccessToken
	if refreshed.AuthedUser.AccessToken != "" {
		token.UserAccessToken = refreshed.AuthedUser.AccessToken
	}
	if refreshed.RefreshToken != "" {
		token.RefreshToken = refreshed.RefreshToken
	}
	if refreshed.Scope != "" {
		if provider == "zoho" {
			zohoDC, _ := ParseZohoTokenScope(token.Scope)
			token.Scope = EncodeZohoTokenScope(zohoDC, refreshed.Scope)
		} else {
			token.Scope = refreshed.Scope
		}
	}
	if refreshed.TokenType != "" {
		token.TokenType = refreshed.TokenType
	}
	if refreshed.ExpiresIn > 0 {
		token.ExpiresIn = refreshed.ExpiresIn
		token.ExpiresAt = time.Now().Add(time.Duration(refreshed.ExpiresIn) * time.Second)
	}
	if err := m.vault.StoreOAuthToken(ctx, userID, provider, token); err != nil {
		return nil, fmt.Errorf("could not persist refreshed %s authorization", provider)
	}
	return token, nil
}

func (m *ToolManager) connectorRequest(ctx context.Context, method, endpoint, token, accept string, payload interface{}, headers map[string]string) ([]byte, error) {
	var body *bytes.Reader
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(encoded)
	} else {
		body = bytes.NewReader(nil)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", accept)
	req.Header.Set("User-Agent", "Do-it-Relay/1.0 (+https://github.com/yuvraj707sharma/Do-it)")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	client := m.httpClient
	if client == nil {
		client = defaultGoogleHTTPClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var raw bytes.Buffer
	if _, err := raw.ReadFrom(http.MaxBytesReader(nil, resp.Body, 2<<20)); err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("%s returned HTTP %d: %s", req.URL.Host, resp.StatusCode, strings.TrimSpace(raw.String()))
	}
	return raw.Bytes(), nil
}

func paramString(params map[string]interface{}, key string) string {
	value, _ := params[key].(string)
	return strings.TrimSpace(value)
}

func validGitHubRepo(repo string) bool {
	parts := strings.Split(strings.Trim(repo, "/"), "/")
	if len(parts) != 2 {
		return false
	}
	for _, part := range parts {
		if part == "" || part == "." || part == ".." || strings.Contains(part, "..") {
			return false
		}
		for _, r := range part {
			if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.') {
				return false
			}
		}
	}
	return true
}

func paramInt(params map[string]interface{}, key string) int {
	switch v := params[key].(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	case string:
		n, _ := strconv.Atoi(strings.TrimSpace(v))
		return n
	default:
		return 0
	}
}

func escapeGitHubPath(rawPath string) string {
	cleaned := strings.Trim(strings.TrimSpace(rawPath), "/")
	if cleaned == "" {
		return ""
	}
	segs := strings.Split(cleaned, "/")
	out := make([]string, 0, len(segs))
	for _, seg := range segs {
		if seg == "" || seg == "." || seg == ".." {
			continue
		}
		out = append(out, url.PathEscape(seg))
	}
	return strings.Join(out, "/")
}

func (m *ToolManager) executeGitHub(ctx context.Context, token, action string, p map[string]interface{}) (string, error) {
	ghHeaders := map[string]string{"X-GitHub-Api-Version": "2022-11-28"}
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "get_me", "me":
		b, e := m.connectorRequest(ctx, http.MethodGet, "https://api.github.com/user", token, "application/vnd.github+json", nil, ghHeaders)
		if e != nil {
			return "", e
		}
		var u struct {
			Login       string `json:"login"`
			Name        string `json:"name"`
			PublicRepos int    `json:"public_repos"`
			TotalPriv   int    `json:"total_private_repos"`
		}
		if e = json.Unmarshal(b, &u); e != nil {
			return "", e
		}
		return fmt.Sprintf("GitHub user: @%s (%s) • public repos: %d • private repos: %d", u.Login, u.Name, u.PublicRepos, u.TotalPriv), nil

	case "list_repos", "list_repositories":
		u := "https://api.github.com/user/repos?sort=updated&per_page=10&affiliation=owner,collaborator,organization_member"
		b, e := m.connectorRequest(ctx, http.MethodGet, u, token, "application/vnd.github+json", nil, ghHeaders)
		if e != nil {
			return "", e
		}
		var repos []struct {
			FullName      string `json:"full_name"`
			Private       bool   `json:"private"`
			DefaultBranch string `json:"default_branch"`
			Description   string `json:"description"`
			URL           string `json:"html_url"`
		}
		if e = json.Unmarshal(b, &repos); e != nil {
			return "", e
		}
		var out strings.Builder
		for _, r := range repos {
			vis := "public"
			if r.Private {
				vis = "private"
			}
			fmt.Fprintf(&out, "- %s (%s, branch: %s): %s\n  %s\n", r.FullName, vis, r.DefaultBranch, r.Description, r.URL)
		}
		if out.Len() == 0 {
			out.WriteString("No repositories found.")
		}
		return out.String(), nil

	case "search_repositories", "search_repos":
		q := paramString(p, "query")
		if q == "" {
			return "", fmt.Errorf("query is required")
		}
		u := "https://api.github.com/search/repositories?per_page=5&q=" + url.QueryEscape(q)
		b, e := m.connectorRequest(ctx, http.MethodGet, u, token, "application/vnd.github+json", nil, ghHeaders)
		if e != nil {
			return "", e
		}
		var r struct {
			Items []struct {
				Name        string `json:"full_name"`
				Description string `json:"description"`
				URL         string `json:"html_url"`
			} `json:"items"`
		}
		if e = json.Unmarshal(b, &r); e != nil {
			return "", e
		}
		var out strings.Builder
		for _, v := range r.Items {
			fmt.Fprintf(&out, "- %s: %s\n  %s\n", v.Name, v.Description, v.URL)
		}
		if out.Len() == 0 {
			out.WriteString("No matching repositories.")
		}
		return out.String(), nil

	case "list_files", "get_tree":
		repo := strings.Trim(paramString(p, "repo"), "/")
		if !validGitHubRepo(repo) {
			return "", fmt.Errorf("repo must be owner/name")
		}
		subPath := escapeGitHubPath(paramString(p, "path"))
		u := "https://api.github.com/repos/" + repo + "/contents"
		if subPath != "" {
			u += "/" + subPath
		}
		if ref := paramString(p, "ref"); ref != "" {
			u += "?ref=" + url.QueryEscape(ref)
		}
		b, e := m.connectorRequest(ctx, http.MethodGet, u, token, "application/vnd.github+json", nil, ghHeaders)
		if e != nil {
			return "", e
		}
		var entries []struct {
			Name string `json:"name"`
			Path string `json:"path"`
			Type string `json:"type"`
			Size int    `json:"size"`
		}
		if e = json.Unmarshal(b, &entries); e != nil {
			return "", fmt.Errorf("path is not a directory or could not parse directory listing")
		}
		var out strings.Builder
		for i, ent := range entries {
			if i >= 60 {
				fmt.Fprintf(&out, "... (%d total entries)\n", len(entries))
				break
			}
			fmt.Fprintf(&out, "- [%s] %s (%d B)\n", ent.Type, ent.Path, ent.Size)
		}
		if out.Len() == 0 {
			out.WriteString("Directory is empty.")
		}
		return out.String(), nil

	case "read_file", "get_file":
		repo := strings.Trim(paramString(p, "repo"), "/")
		if !validGitHubRepo(repo) {
			return "", fmt.Errorf("repo must be owner/name")
		}
		escPath := escapeGitHubPath(paramString(p, "path"))
		if escPath == "" {
			return "", fmt.Errorf("path is required")
		}
		u := "https://api.github.com/repos/" + repo + "/contents/" + escPath
		if ref := paramString(p, "ref"); ref != "" {
			u += "?ref=" + url.QueryEscape(ref)
		}
		b, e := m.connectorRequest(ctx, http.MethodGet, u, token, "application/vnd.github+json", nil, ghHeaders)
		if e != nil {
			return "", e
		}
		var f struct {
			Name     string `json:"name"`
			Path     string `json:"path"`
			Encoding string `json:"encoding"`
			Content  string `json:"content"`
			Size     int    `json:"size"`
		}
		if e = json.Unmarshal(b, &f); e != nil {
			return "", e
		}
		if strings.ToLower(f.Encoding) != "base64" {
			return fmt.Sprintf("%s (%d bytes, non-text encoding: %s)", f.Path, f.Size, f.Encoding), nil
		}
		rawClean := strings.ReplaceAll(f.Content, "\n", "")
		decoded, decErr := base64.StdEncoding.DecodeString(rawClean)
		if decErr != nil {
			return "", fmt.Errorf("failed decoding file content: %w", decErr)
		}
		text := string(decoded)
		const maxFileChars = 12000
		if len(text) > maxFileChars {
			text = text[:maxFileChars] + "\n...[truncated at 12,000 chars to save tokens]"
		}
		return fmt.Sprintf("File: %s (%d bytes)\n\n%s", f.Path, f.Size, text), nil

	case "list_commits":
		repo := strings.Trim(paramString(p, "repo"), "/")
		if !validGitHubRepo(repo) {
			return "", fmt.Errorf("repo must be owner/name")
		}
		u := "https://api.github.com/repos/" + repo + "/commits?per_page=10"
		if branch := paramString(p, "branch"); branch != "" {
			u += "&sha=" + url.QueryEscape(branch)
		} else if ref := paramString(p, "ref"); ref != "" {
			u += "&sha=" + url.QueryEscape(ref)
		}
		b, e := m.connectorRequest(ctx, http.MethodGet, u, token, "application/vnd.github+json", nil, ghHeaders)
		if e != nil {
			return "", e
		}
		var commits []struct {
			SHA    string `json:"sha"`
			Commit struct {
				Message string `json:"message"`
				Author  struct {
					Name string `json:"name"`
					Date string `json:"date"`
				} `json:"author"`
			} `json:"commit"`
		}
		if e = json.Unmarshal(b, &commits); e != nil {
			return "", e
		}
		var out strings.Builder
		for _, c := range commits {
			shortSHA := c.SHA
			if len(shortSHA) > 7 {
				shortSHA = shortSHA[:7]
			}
			firstLine := strings.SplitN(strings.TrimSpace(c.Commit.Message), "\n", 2)[0]
			fmt.Fprintf(&out, "- %s %s (%s)\n", shortSHA, firstLine, c.Commit.Author.Name)
		}
		if out.Len() == 0 {
			out.WriteString("No commits found.")
		}
		return out.String(), nil

	case "list_issues":
		repo := strings.Trim(paramString(p, "repo"), "/")
		if !validGitHubRepo(repo) {
			return "", fmt.Errorf("repo must be owner/name")
		}
		state := strings.ToLower(paramString(p, "state"))
		if state != "closed" && state != "all" {
			state = "open"
		}
		u := "https://api.github.com/repos/" + repo + "/issues?state=" + state + "&per_page=10"
		b, e := m.connectorRequest(ctx, http.MethodGet, u, token, "application/vnd.github+json", nil, ghHeaders)
		if e != nil {
			return "", e
		}
		var r []struct {
			Title  string `json:"title"`
			State  string `json:"state"`
			URL    string `json:"html_url"`
			Number int    `json:"number"`
			Pull   any    `json:"pull_request"`
		}
		if e = json.Unmarshal(b, &r); e != nil {
			return "", e
		}
		var out strings.Builder
		for _, v := range r {
			if v.Pull == nil {
				if strings.EqualFold(v.State, "closed") {
					fmt.Fprintf(&out, "- #%d [closed] %s\n  %s\n", v.Number, v.Title, v.URL)
				} else {
					fmt.Fprintf(&out, "- #%d %s\n  %s\n", v.Number, v.Title, v.URL)
				}
			}
		}
		if out.Len() == 0 {
			out.WriteString("No matching issues.")
		}
		return out.String(), nil

	case "get_issue":
		repo := strings.Trim(paramString(p, "repo"), "/")
		num := paramInt(p, "issue_number")
		if num <= 0 {
			num = paramInt(p, "number")
		}
		if !validGitHubRepo(repo) || num <= 0 {
			return "", fmt.Errorf("repo and issue_number are required")
		}
		u := fmt.Sprintf("https://api.github.com/repos/%s/issues/%d", repo, num)
		b, e := m.connectorRequest(ctx, http.MethodGet, u, token, "application/vnd.github+json", nil, ghHeaders)
		if e != nil {
			return "", e
		}
		var iss struct {
			Number int    `json:"number"`
			Title  string `json:"title"`
			State  string `json:"state"`
			Body   string `json:"body"`
			URL    string `json:"html_url"`
			User   struct {
				Login string `json:"login"`
			} `json:"user"`
		}
		if e = json.Unmarshal(b, &iss); e != nil {
			return "", e
		}
		body := strings.TrimSpace(iss.Body)
		if len(body) > 4000 {
			body = body[:4000] + "\n...[truncated]"
		}
		return fmt.Sprintf("#%d [%s] %s (by @%s)\n%s\n\n%s", iss.Number, iss.State, iss.Title, iss.User.Login, iss.URL, body), nil

	case "list_pulls", "list_prs":
		repo := strings.Trim(paramString(p, "repo"), "/")
		if !validGitHubRepo(repo) {
			return "", fmt.Errorf("repo must be owner/name")
		}
		state := strings.ToLower(paramString(p, "state"))
		if state != "closed" && state != "all" {
			state = "open"
		}
		u := "https://api.github.com/repos/" + repo + "/pulls?state=" + state + "&per_page=10"
		b, e := m.connectorRequest(ctx, http.MethodGet, u, token, "application/vnd.github+json", nil, ghHeaders)
		if e != nil {
			return "", e
		}
		var prs []struct {
			Number int    `json:"number"`
			Title  string `json:"title"`
			State  string `json:"state"`
			URL    string `json:"html_url"`
			Head   struct {
				Ref string `json:"ref"`
			} `json:"head"`
			Base struct {
				Ref string `json:"ref"`
			} `json:"base"`
		}
		if e = json.Unmarshal(b, &prs); e != nil {
			return "", e
		}
		var out strings.Builder
		for _, pr := range prs {
			fmt.Fprintf(&out, "- PR #%d [%s] %s (%s -> %s)\n  %s\n", pr.Number, pr.State, pr.Title, pr.Head.Ref, pr.Base.Ref, pr.URL)
		}
		if out.Len() == 0 {
			out.WriteString("No matching pull requests.")
		}
		return out.String(), nil

	case "get_pull", "get_pr":
		repo := strings.Trim(paramString(p, "repo"), "/")
		num := paramInt(p, "pull_number")
		if num <= 0 {
			num = paramInt(p, "number")
		}
		if num <= 0 {
			num = paramInt(p, "issue_number")
		}
		if !validGitHubRepo(repo) || num <= 0 {
			return "", fmt.Errorf("repo and pull_number are required")
		}
		u := fmt.Sprintf("https://api.github.com/repos/%s/pulls/%d", repo, num)
		b, e := m.connectorRequest(ctx, http.MethodGet, u, token, "application/vnd.github+json", nil, ghHeaders)
		if e != nil {
			return "", e
		}
		var pr struct {
			Number       int    `json:"number"`
			Title        string `json:"title"`
			State        string `json:"state"`
			Body         string `json:"body"`
			URL          string `json:"html_url"`
			ChangedFiles int    `json:"changed_files"`
			Additions    int    `json:"additions"`
			Deletions    int    `json:"deletions"`
			Head         struct {
				Ref string `json:"ref"`
			} `json:"head"`
			Base struct {
				Ref string `json:"ref"`
			} `json:"base"`
		}
		if e = json.Unmarshal(b, &pr); e != nil {
			return "", e
		}
		filesURL := fmt.Sprintf("https://api.github.com/repos/%s/pulls/%d/files?per_page=20", repo, num)
		var filesSummary strings.Builder
		if fb, fe := m.connectorRequest(ctx, http.MethodGet, filesURL, token, "application/vnd.github+json", nil, ghHeaders); fe == nil {
			var files []struct {
				Filename  string `json:"filename"`
				Status    string `json:"status"`
				Additions int    `json:"additions"`
				Deletions int    `json:"deletions"`
			}
			if json.Unmarshal(fb, &files) == nil {
				for _, f := range files {
					fmt.Fprintf(&filesSummary, "- %s [%s] (+%d/-%d)\n", f.Filename, f.Status, f.Additions, f.Deletions)
				}
			}
		}
		body := strings.TrimSpace(pr.Body)
		if len(body) > 2500 {
			body = body[:2500] + "\n...[truncated]"
		}
		return fmt.Sprintf("PR #%d [%s] %s (%s -> %s)\nChanges: %d files (+%d/-%d)\n%s\n\n%s\n\nFiles:\n%s",
			pr.Number, pr.State, pr.Title, pr.Head.Ref, pr.Base.Ref, pr.ChangedFiles, pr.Additions, pr.Deletions, pr.URL, body, filesSummary.String()), nil

	case "create_issue":
		repo := strings.Trim(paramString(p, "repo"), "/")
		if !validGitHubRepo(repo) {
			return "", fmt.Errorf("repo must be owner/name")
		}
		title := paramString(p, "title")
		if title == "" {
			return "", fmt.Errorf("title is required")
		}
		b, e := m.connectorRequest(ctx, http.MethodPost, "https://api.github.com/repos/"+repo+"/issues", token, "application/vnd.github+json", map[string]string{"title": title, "body": paramString(p, "body")}, ghHeaders)
		if e != nil {
			return "", e
		}
		var r struct {
			URL    string `json:"html_url"`
			Number int    `json:"number"`
		}
		if e = json.Unmarshal(b, &r); e != nil {
			return "", e
		}
		if r.URL == "" || r.Number == 0 {
			return "", fmt.Errorf("GitHub returned no issue URL or number")
		}
		return fmt.Sprintf("GitHub issue #%d created: %s", r.Number, r.URL), nil

	case "create_comment", "add_comment":
		repo := strings.Trim(paramString(p, "repo"), "/")
		num := paramInt(p, "issue_number")
		if num <= 0 {
			num = paramInt(p, "pull_number")
		}
		if num <= 0 {
			num = paramInt(p, "number")
		}
		body := paramString(p, "body")
		if !validGitHubRepo(repo) || num <= 0 || body == "" {
			return "", fmt.Errorf("repo, issue_number, and body are required")
		}
		u := fmt.Sprintf("https://api.github.com/repos/%s/issues/%d/comments", repo, num)
		b, e := m.connectorRequest(ctx, http.MethodPost, u, token, "application/vnd.github+json", map[string]string{"body": body}, ghHeaders)
		if e != nil {
			return "", e
		}
		var r struct {
			URL string `json:"html_url"`
		}
		if e = json.Unmarshal(b, &r); e != nil || r.URL == "" {
			return fmt.Sprintf("Comment posted to %s #%d.", repo, num), nil
		}
		return fmt.Sprintf("Comment posted on #%d: %s", num, r.URL), nil

	case "create_branch":
		repo := strings.Trim(paramString(p, "repo"), "/")
		branch := strings.TrimPrefix(paramString(p, "branch"), "refs/heads/")
		if !validGitHubRepo(repo) || branch == "" {
			return "", fmt.Errorf("repo and branch are required")
		}
		fromBranch := strings.TrimPrefix(paramString(p, "from_branch"), "refs/heads/")
		if fromBranch == "" {
			repoBytes, re := m.connectorRequest(ctx, http.MethodGet, "https://api.github.com/repos/"+repo, token, "application/vnd.github+json", nil, ghHeaders)
			if re != nil {
				return "", re
			}
			var meta struct {
				DefaultBranch string `json:"default_branch"`
			}
			if re = json.Unmarshal(repoBytes, &meta); re != nil || meta.DefaultBranch == "" {
				fromBranch = "main"
			} else {
				fromBranch = meta.DefaultBranch
			}
		}
		refBytes, rErr := m.connectorRequest(ctx, http.MethodGet, "https://api.github.com/repos/"+repo+"/git/ref/heads/"+url.PathEscape(fromBranch), token, "application/vnd.github+json", nil, ghHeaders)
		if rErr != nil {
			return "", rErr
		}
		var refObj struct {
			Object struct {
				SHA string `json:"sha"`
			} `json:"object"`
		}
		if e := json.Unmarshal(refBytes, &refObj); e != nil || refObj.Object.SHA == "" {
			return "", fmt.Errorf("could not resolve base branch %s SHA", fromBranch)
		}
		_, e := m.connectorRequest(ctx, http.MethodPost, "https://api.github.com/repos/"+repo+"/git/refs", token, "application/vnd.github+json", map[string]string{
			"ref": "refs/heads/" + branch,
			"sha": refObj.Object.SHA,
		}, ghHeaders)
		if e != nil {
			return "", e
		}
		return fmt.Sprintf("Created branch `%s` from `%s` in %s.", branch, fromBranch, repo), nil

	case "commit_file":
		repo := strings.Trim(paramString(p, "repo"), "/")
		escPath := escapeGitHubPath(paramString(p, "path"))
		message := paramString(p, "message")
		content, _ := p["content"].(string)
		branch := paramString(p, "branch")
		if !validGitHubRepo(repo) || escPath == "" || message == "" || content == "" {
			return "", fmt.Errorf("repo, path, message, and content are required")
		}
		u := "https://api.github.com/repos/" + repo + "/contents/" + escPath
		lookupURL := u
		if branch != "" {
			lookupURL += "?ref=" + url.QueryEscape(branch)
		}
		var existingSHA string
		if curBytes, curErr := m.connectorRequest(ctx, http.MethodGet, lookupURL, token, "application/vnd.github+json", nil, ghHeaders); curErr == nil {
			var cur struct {
				SHA string `json:"sha"`
			}
			if json.Unmarshal(curBytes, &cur) == nil {
				existingSHA = cur.SHA
			}
		}
		payload := map[string]interface{}{
			"message": message,
			"content": base64.StdEncoding.EncodeToString([]byte(content)),
		}
		if branch != "" {
			payload["branch"] = branch
		}
		if existingSHA != "" {
			payload["sha"] = existingSHA
		}
		b, e := m.connectorRequest(ctx, http.MethodPut, u, token, "application/vnd.github+json", payload, ghHeaders)
		if e != nil {
			return "", e
		}
		var res struct {
			Commit struct {
				SHA string `json:"sha"`
				URL string `json:"html_url"`
			} `json:"commit"`
		}
		if json.Unmarshal(b, &res) == nil && res.Commit.URL != "" {
			return fmt.Sprintf("Committed %s to %s: %s", escPath, repo, res.Commit.URL), nil
		}
		return fmt.Sprintf("Committed %s to %s.", escPath, repo), nil

	case "create_pull_request", "create_pr":
		repo := strings.Trim(paramString(p, "repo"), "/")
		title := paramString(p, "title")
		head := paramString(p, "head")
		base := paramString(p, "base")
		if base == "" {
			base = "main"
		}
		if !validGitHubRepo(repo) || title == "" || head == "" {
			return "", fmt.Errorf("repo, title, and head branch are required")
		}
		b, e := m.connectorRequest(ctx, http.MethodPost, "https://api.github.com/repos/"+repo+"/pulls", token, "application/vnd.github+json", map[string]string{
			"title": title,
			"head":  head,
			"base":  base,
			"body":  paramString(p, "body"),
		}, ghHeaders)
		if e != nil {
			return "", e
		}
		var pr struct {
			Number int    `json:"number"`
			URL    string `json:"html_url"`
		}
		if e = json.Unmarshal(b, &pr); e != nil || pr.URL == "" {
			return "", fmt.Errorf("GitHub returned no pull request URL")
		}
		return fmt.Sprintf("GitHub PR #%d created: %s", pr.Number, pr.URL), nil

	default:
		return "", fmt.Errorf("unsupported GitHub action: %s", action)
	}
}

func (m *ToolManager) executeNotion(ctx context.Context, token, action string, p map[string]interface{}) (string, error) {
	version := map[string]string{"Notion-Version": "2022-06-28"}
	switch action {
	case "search":
		payload := map[string]interface{}{}
		if q := paramString(p, "query"); q != "" {
			payload["query"] = q
		}
		payload["page_size"] = 5
		b, e := m.connectorRequest(ctx, http.MethodPost, "https://api.notion.com/v1/search", token, "application/json", payload, version)
		if e != nil {
			return "", e
		}
		var r struct {
			Results []struct {
				URL   string `json:"url"`
				ID    string `json:"id"`
				Title []struct {
					Plain string `json:"plain_text"`
				} `json:"title"`
				Properties map[string]struct {
					Title []struct {
						Plain string `json:"plain_text"`
					} `json:"title"`
				} `json:"properties"`
			} `json:"results"`
		}
		if e = json.Unmarshal(b, &r); e != nil {
			return "", e
		}
		var out strings.Builder
		for _, v := range r.Results {
			title := "Untitled"
			for _, x := range v.Title {
				if x.Plain != "" {
					title = x.Plain
					break
				}
			}
			if title == "Untitled" {
				for _, prop := range v.Properties {
					if len(prop.Title) > 0 {
						title = prop.Title[0].Plain
						break
					}
				}
			}
			fmt.Fprintf(&out, "- %s\n  %s\n", title, v.URL)
		}
		if out.Len() == 0 {
			out.WriteString("No matching Notion pages.")
		}
		return out.String(), nil
	case "read_page":
		id := strings.ReplaceAll(paramString(p, "page_id"), "-", "")
		if id == "" {
			return "", fmt.Errorf("page_id is required")
		}
		pageBytes, e := m.connectorRequest(ctx, http.MethodGet, "https://api.notion.com/v1/pages/"+url.PathEscape(id), token, "application/json", nil, version)
		if e != nil {
			return "", e
		}
		var page struct {
			URL string `json:"url"`
		}
		if e = json.Unmarshal(pageBytes, &page); e != nil {
			return "", e
		}
		var out strings.Builder
		cursor := ""
		for pageNum := 0; pageNum < 5; pageNum++ {
			endpoint := "https://api.notion.com/v1/blocks/" + url.PathEscape(id) + "/children?page_size=100"
			if cursor != "" {
				endpoint += "&start_cursor=" + url.QueryEscape(cursor)
			}
			b, e := m.connectorRequest(ctx, http.MethodGet, endpoint, token, "application/json", nil, version)
			if e != nil {
				return "", e
			}
			var r struct {
				Results    []map[string]interface{} `json:"results"`
				HasMore    bool                     `json:"has_more"`
				NextCursor string                   `json:"next_cursor"`
			}
			if e = json.Unmarshal(b, &r); e != nil {
				return "", e
			}
			for _, block := range r.Results {
				for _, v := range block {
					if m, ok := v.(map[string]interface{}); ok {
						if arr, ok := m["rich_text"].([]interface{}); ok {
							for _, part := range arr {
								if q, ok := part.(map[string]interface{}); ok {
									if t, ok := q["plain_text"].(string); ok {
										out.WriteString(t)
									}
								}
							}
							out.WriteByte('\n')
						}
					}
				}
			}
			if !r.HasMore || r.NextCursor == "" {
				break
			}
			cursor = r.NextCursor
		}
		if page.URL != "" {
			fmt.Fprintf(&out, "\nOpen page: %s", page.URL)
		}
		return out.String(), nil
	case "create_page":
		parent := paramString(p, "parent_id")
		databaseID := paramString(p, "database_id")
		parentType := strings.ToLower(paramString(p, "parent_type"))
		title := paramString(p, "title")
		titleProp := paramString(p, "title_property")
		content := paramString(p, "content")
		if databaseID != "" && parent == "" {
			parent = databaseID
			parentType = "database_id"
		}
		if parent == "" || title == "" {
			return "", fmt.Errorf("parent_id (or database_id) and title are required")
		}
		if parentType != "database_id" {
			parentType = "page_id"
		}

		resolveDatabaseTitleProp := func(dbID string) string {
			dbBytes, dbErr := m.connectorRequest(ctx, http.MethodGet, "https://api.notion.com/v1/databases/"+url.PathEscape(dbID), token, "application/json", nil, version)
			if dbErr != nil {
				return ""
			}
			var db struct {
				Properties map[string]struct {
					Type string `json:"type"`
				} `json:"properties"`
			}
			if json.Unmarshal(dbBytes, &db) == nil {
				for propName, prop := range db.Properties {
					if prop.Type == "title" && propName != "" {
						return propName
					}
				}
			}
			return ""
		}

		buildPayload := func(pType, titleKey string) map[string]interface{} {
			payload := map[string]interface{}{
				"parent": map[string]string{pType: parent},
				"properties": map[string]interface{}{
					titleKey: map[string]interface{}{
						"title": []map[string]interface{}{{"text": map[string]string{"content": title}}},
					},
				},
			}
			if content != "" {
				var children []map[string]interface{}
				for _, line := range strings.Split(content, "\n") {
					line = strings.TrimSpace(line)
					if line == "" {
						continue
					}
					if len(line) > 2000 {
						line = line[:2000]
					}
					children = append(children, map[string]interface{}{
						"object": "block",
						"type":   "paragraph",
						"paragraph": map[string]interface{}{
							"rich_text": []map[string]interface{}{
								{"type": "text", "text": map[string]string{"content": line}},
							},
						},
					})
				}
				if len(children) > 0 {
					payload["children"] = children
				}
			}
			return payload
		}

		if titleProp == "" && parentType == "database_id" {
			titleProp = resolveDatabaseTitleProp(parent)
		}
		initialKey := "title"
		if titleProp != "" {
			initialKey = titleProp
		}

		b, e := m.connectorRequest(ctx, http.MethodPost, "https://api.notion.com/v1/pages", token, "application/json", buildPayload(parentType, initialKey), version)
		if e != nil && strings.Contains(e.Error(), "HTTP 400") {
			if parentType == "page_id" && strings.Contains(strings.ToLower(e.Error()), "database") {
				dbTitleKey := resolveDatabaseTitleProp(parent)
				if dbTitleKey == "" {
					dbTitleKey = "title"
				}
				if bDb, eDb := m.connectorRequest(ctx, http.MethodPost, "https://api.notion.com/v1/pages", token, "application/json", buildPayload("database_id", dbTitleKey), version); eDb == nil {
					b, e = bDb, nil
				} else if dbTitleKey != "Name" {
					if bDbName, eDbName := m.connectorRequest(ctx, http.MethodPost, "https://api.notion.com/v1/pages", token, "application/json", buildPayload("database_id", "Name"), version); eDbName == nil {
						b, e = bDbName, nil
					}
				}
			} else if initialKey != "Name" {
				// Retry with database default title property key "Name"
				if bName, eName := m.connectorRequest(ctx, http.MethodPost, "https://api.notion.com/v1/pages", token, "application/json", buildPayload(parentType, "Name"), version); eName == nil {
					b, e = bName, nil
				} else if parentType == "page_id" {
					if bDb, eDb := m.connectorRequest(ctx, http.MethodPost, "https://api.notion.com/v1/pages", token, "application/json", buildPayload("database_id", "title"), version); eDb == nil {
						b, e = bDb, nil
					} else if bDbName, eDbName := m.connectorRequest(ctx, http.MethodPost, "https://api.notion.com/v1/pages", token, "application/json", buildPayload("database_id", "Name"), version); eDbName == nil {
						b, e = bDbName, nil
					}
				}
			}
		}
		if e != nil {
			return "", e
		}
		var r struct {
			URL string `json:"url"`
		}
		if e = json.Unmarshal(b, &r); e != nil {
			return "", e
		}
		if r.URL == "" {
			return "", fmt.Errorf("Notion returned no page URL")
		}
		return "Notion page created: " + r.URL, nil
	default:
		return "", fmt.Errorf("unsupported Notion action: %s", action)
	}
}

func (m *ToolManager) executeSlack(ctx context.Context, token, action string, p map[string]interface{}) (string, error) {
	switch action {
	case "search_messages":
		q := paramString(p, "query")
		if q == "" {
			return "", fmt.Errorf("query is required")
		}
		b, e := m.connectorRequest(ctx, http.MethodGet, "https://slack.com/api/search.messages?count=5&query="+url.QueryEscape(q), token, "application/json", nil, nil)
		if e != nil {
			return "", e
		}
		var r struct {
			OK       bool   `json:"ok"`
			Error    string `json:"error"`
			Messages struct {
				Matches []struct {
					Text      string `json:"text"`
					Permalink string `json:"permalink"`
					User      string `json:"username"`
					Channel   struct {
						Name string `json:"name"`
					} `json:"channel"`
				} `json:"matches"`
			} `json:"messages"`
		}
		if e = json.Unmarshal(b, &r); e != nil {
			return "", e
		}
		if !r.OK {
			return "", fmt.Errorf("Slack search failed: %s", r.Error)
		}
		var out strings.Builder
		for _, v := range r.Messages.Matches {
			fmt.Fprintf(&out, "- #%s · %s: %s\n  %s\n", v.Channel.Name, v.User, v.Text, v.Permalink)
		}
		if out.Len() == 0 {
			out.WriteString("No matching Slack messages.")
		}
		return out.String(), nil
	case "post_message":
		channel, text := paramString(p, "channel"), paramString(p, "text")
		if channel == "" || text == "" {
			return "", fmt.Errorf("channel and text are required")
		}
		if strings.HasPrefix(channel, "#") {
			targetName := strings.TrimPrefix(channel, "#")
			chBytes, chErr := m.connectorRequest(ctx, http.MethodGet, "https://slack.com/api/conversations.list?types=public_channel,private_channel&limit=200", token, "application/json", nil, nil)
			if chErr == nil {
				var chResp struct {
					OK       bool `json:"ok"`
					Channels []struct {
						ID   string `json:"id"`
						Name string `json:"name"`
					} `json:"channels"`
				}
				if json.Unmarshal(chBytes, &chResp) == nil && chResp.OK {
					for _, ch := range chResp.Channels {
						if strings.EqualFold(ch.Name, targetName) && ch.ID != "" {
							channel = ch.ID
							break
						}
					}
				}
			}
		}
		b, e := m.connectorRequest(ctx, http.MethodPost, "https://slack.com/api/chat.postMessage", token, "application/json", map[string]string{"channel": channel, "text": text}, nil)
		if e != nil {
			return "", e
		}
		var r struct {
			OK      bool   `json:"ok"`
			Error   string `json:"error"`
			Channel string `json:"channel"`
			TS      string `json:"ts"`
		}
		if e = json.Unmarshal(b, &r); e != nil {
			return "", e
		}
		if !r.OK {
			return "", fmt.Errorf("Slack post failed: %s", r.Error)
		}
		permalinkBytes, linkErr := m.connectorRequest(ctx, http.MethodGet, "https://slack.com/api/chat.getPermalink?channel="+url.QueryEscape(r.Channel)+"&message_ts="+url.QueryEscape(r.TS), token, "application/json", nil, nil)
		if linkErr == nil {
			var link struct {
				OK        bool   `json:"ok"`
				Permalink string `json:"permalink"`
			}
			if json.Unmarshal(permalinkBytes, &link) == nil && link.OK && link.Permalink != "" {
				return fmt.Sprintf("Slack message posted to %s: %s", r.Channel, link.Permalink), nil
			}
		}
		return fmt.Sprintf("Slack message posted to %s.", r.Channel), nil
	default:
		return "", fmt.Errorf("unsupported Slack action: %s", action)
	}
}

func externalConnectorReadAction(provider, action string) bool {
	act := strings.ToLower(strings.TrimSpace(action))
	switch provider {
	case "github":
		switch act {
		case "create_issue", "create_comment", "add_comment", "create_branch", "commit_file", "create_pull_request", "create_pr":
			return false
		default:
			return true
		}
	case "notion":
		return act != "create_page"
	case "slack":
		return act != "post_message"
	case "linear", "jira":
		switch act {
		case "create_issue", "create", "update_issue", "update", "transition_issue", "add_comment", "comment":
			return false
		default:
			return true
		}
	case "zoho":
		switch act {
		case "mail_send_email", "calendar_create_event", "tasks_create", "tasks_complete", "crm_upsert_record", "books_create_invoice":
			return false
		default:
			return true
		}
	}
	return false
}
