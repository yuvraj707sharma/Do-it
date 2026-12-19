package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

const (
	defaultLinearGraphQLURL = "https://api.linear.app/graphql"
	defaultJiraBaseURL      = "https://api.atlassian.com"
)

func (m *ToolManager) getLinearGraphQLURL() string {
	m.mu.RLock()
	u := strings.TrimRight(m.linearBaseURL, "/")
	m.mu.RUnlock()
	if u == "" {
		return defaultLinearGraphQLURL
	}
	if strings.HasSuffix(u, "/graphql") {
		return u
	}
	return u + "/graphql"
}

func (m *ToolManager) getJiraBaseURL() string {
	m.mu.RLock()
	u := strings.TrimRight(m.jiraBaseURL, "/")
	m.mu.RUnlock()
	if u == "" {
		return defaultJiraBaseURL
	}
	return u
}

func (m *ToolManager) linearGraphQL(ctx context.Context, token, query string, variables map[string]interface{}, dest interface{}) error {
	body := map[string]interface{}{"query": query}
	if len(variables) > 0 {
		body["variables"] = variables
	}
	raw, err := m.connectorRequest(ctx, http.MethodPost, m.getLinearGraphQLURL(), token, "application/json", body, nil)
	if err != nil {
		return err
	}
	var env struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return fmt.Errorf("invalid Linear GraphQL response: %w", err)
	}
	if len(env.Errors) > 0 {
		return fmt.Errorf("Linear API error: %s", env.Errors[0].Message)
	}
	if dest != nil && len(env.Data) > 0 {
		if err := json.Unmarshal(env.Data, dest); err != nil {
			return fmt.Errorf("failed decoding Linear data: %w", err)
		}
	}
	return nil
}

type linearTeamNode struct {
	ID     string `json:"id"`
	Key    string `json:"key"`
	Name   string `json:"name"`
	States struct {
		Nodes []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
			Type string `json:"type"`
		} `json:"nodes"`
	} `json:"states"`
}

func (m *ToolManager) fetchLinearTeams(ctx context.Context, token string) ([]linearTeamNode, error) {
	const q = `query { teams(first: 25) { nodes { id key name states { nodes { id name type } } } } }`
	var data struct {
		Teams struct {
			Nodes []linearTeamNode `json:"nodes"`
		} `json:"teams"`
	}
	if err := m.linearGraphQL(ctx, token, q, nil, &data); err != nil {
		return nil, err
	}
	return data.Teams.Nodes, nil
}

func (m *ToolManager) executeLinear(ctx context.Context, token, action string, params map[string]interface{}) (string, error) {
	act := strings.ToLower(strings.TrimSpace(action))
	if act == "" {
		act = "list_issues"
	}

	switch act {
	case "list_teams", "teams":
		teams, err := m.fetchLinearTeams(ctx, token)
		if err != nil {
			return "", err
		}
		if len(teams) == 0 {
			return "No Linear teams found for this workspace.", nil
		}
		var sb strings.Builder
		sb.WriteString("Linear Teams & Workflow States:\n")
		for _, t := range teams {
			var stateNames []string
			for _, st := range t.States.Nodes {
				stateNames = append(stateNames, st.Name)
			}
			sb.WriteString(fmt.Sprintf("- [%s] %s (id: %s) | States: %s\n", t.Key, t.Name, t.ID, strings.Join(stateNames, ", ")))
		}
		return strings.TrimSpace(sb.String()), nil

	case "list_issues", "search_issues", "issues", "search":
		queryStr, _ := params["query"].(string)
		queryStr = strings.TrimSpace(queryStr)
		teamFilter, _ := params["team"].(string)
		teamFilter = strings.TrimSpace(teamFilter)

		type issueNode struct {
			ID         string `json:"id"`
			Identifier string `json:"identifier"`
			Title      string `json:"title"`
			URL        string `json:"url"`
			Priority   int    `json:"priority"`
			State      struct {
				Name string `json:"name"`
			} `json:"state"`
			Assignee *struct {
				Name string `json:"name"`
			} `json:"assignee"`
			Team *struct {
				Key string `json:"key"`
			} `json:"team"`
		}

		var nodes []issueNode
		if queryStr != "" {
			const gq = `query($term: String!, $first: Int) { searchIssues(term: $term, first: $first) { nodes { id identifier title url priority state { name } assignee { name } team { key } } } }`
			var data struct {
				SearchIssues struct {
					Nodes []issueNode `json:"nodes"`
				} `json:"searchIssues"`
			}
			if err := m.linearGraphQL(ctx, token, gq, map[string]interface{}{"term": queryStr, "first": 12}, &data); err != nil {
				return "", err
			}
			nodes = data.SearchIssues.Nodes
		} else {
			const gq = `query($first: Int) { issues(first: $first, orderBy: updatedAt) { nodes { id identifier title url priority state { name } assignee { name } team { key } } } }`
			var data struct {
				Issues struct {
					Nodes []issueNode `json:"nodes"`
				} `json:"issues"`
			}
			if err := m.linearGraphQL(ctx, token, gq, map[string]interface{}{"first": 12}, &data); err != nil {
				return "", err
			}
			nodes = data.Issues.Nodes
		}

		var sb strings.Builder
		count := 0
		for _, n := range nodes {
			if teamFilter != "" && n.Team != nil && !strings.EqualFold(n.Team.Key, teamFilter) {
				continue
			}
			assignee := "Unassigned"
			if n.Assignee != nil && n.Assignee.Name != "" {
				assignee = n.Assignee.Name
			}
			sb.WriteString(fmt.Sprintf("- %s: %s [%s | %s] (%s)\n", n.Identifier, n.Title, n.State.Name, assignee, n.URL))
			count++
		}
		if count == 0 {
			return "No matching Linear issues found.", nil
		}
		return strings.TrimSpace(sb.String()), nil

	case "get_issue", "read_issue":
		issueID, _ := params["issue_id"].(string)
		if strings.TrimSpace(issueID) == "" {
			issueID, _ = params["id"].(string)
		}
		issueID = strings.TrimSpace(issueID)
		if issueID == "" {
			return "", fmt.Errorf("Linear issue_id or identifier (e.g. ENG-123) is required")
		}
		const gq = `query($id: String!) { issue(id: $id) { id identifier title description url priorityLabel state { id name } assignee { name } team { id key name states { nodes { id name } } } comments(first: 10) { nodes { body user { name } createdAt } } } }`
		var data struct {
			Issue *struct {
				ID            string `json:"id"`
				Identifier    string `json:"identifier"`
				Title         string `json:"title"`
				Description   string `json:"description"`
				URL           string `json:"url"`
				PriorityLabel string `json:"priorityLabel"`
				State         struct {
					ID   string `json:"id"`
					Name string `json:"name"`
				} `json:"state"`
				Assignee *struct {
					Name string `json:"name"`
				} `json:"assignee"`
				Team *linearTeamNode `json:"team"`
				Comments struct {
					Nodes []struct {
						Body string `json:"body"`
						User *struct {
							Name string `json:"name"`
						} `json:"user"`
					} `json:"nodes"`
				} `json:"comments"`
			} `json:"issue"`
		}
		if err := m.linearGraphQL(ctx, token, gq, map[string]interface{}{"id": issueID}, &data); err != nil {
			return "", err
		}
		if data.Issue == nil {
			return "", fmt.Errorf("Linear issue %q not found", issueID)
		}
		iss := data.Issue
		assignee := "Unassigned"
		if iss.Assignee != nil && iss.Assignee.Name != "" {
			assignee = iss.Assignee.Name
		}
		var sb strings.Builder
		sb.WriteString(fmt.Sprintf("%s: %s\nStatus: %s | Priority: %s | Assignee: %s\nURL: %s\n",
			iss.Identifier, iss.Title, iss.State.Name, iss.PriorityLabel, assignee, iss.URL))
		if strings.TrimSpace(iss.Description) != "" {
			sb.WriteString("\nDescription:\n" + strings.TrimSpace(iss.Description) + "\n")
		}
		if len(iss.Comments.Nodes) > 0 {
			sb.WriteString("\nRecent Comments:\n")
			for _, c := range iss.Comments.Nodes {
				who := "User"
				if c.User != nil && c.User.Name != "" {
					who = c.User.Name
				}
				sb.WriteString(fmt.Sprintf("- %s: %s\n", who, strings.TrimSpace(c.Body)))
			}
		}
		return strings.TrimSpace(sb.String()), nil

	case "create_issue", "create":
		title, _ := params["title"].(string)
		title = strings.TrimSpace(title)
		if title == "" {
			return "", fmt.Errorf("Linear issue title is required")
		}
		description, _ := params["description"].(string)
		teamHint, _ := params["team_id"].(string)
		if strings.TrimSpace(teamHint) == "" {
			teamHint, _ = params["team"].(string)
		}
		teamHint = strings.TrimSpace(teamHint)

		teams, err := m.fetchLinearTeams(ctx, token)
		if err != nil {
			return "", err
		}
		if len(teams) == 0 {
			return "", fmt.Errorf("no Linear teams found in this workspace")
		}
		var chosenTeam *linearTeamNode
		if teamHint == "" {
			chosenTeam = &teams[0]
		} else {
			for i := range teams {
				if strings.EqualFold(teams[i].ID, teamHint) || strings.EqualFold(teams[i].Key, teamHint) || strings.EqualFold(teams[i].Name, teamHint) {
					chosenTeam = &teams[i]
					break
				}
			}
		}
		if chosenTeam == nil {
			return "", fmt.Errorf("Linear team %q not found", teamHint)
		}

		input := map[string]interface{}{
			"teamId":      chosenTeam.ID,
			"title":       title,
			"description": description,
		}
		if p, ok := asInt(params["priority"]); ok && p >= 0 && p <= 4 {
			input["priority"] = p
		}
		if statusWant, _ := params["status"].(string); strings.TrimSpace(statusWant) != "" {
			for _, st := range chosenTeam.States.Nodes {
				if strings.EqualFold(st.Name, strings.TrimSpace(statusWant)) {
					input["stateId"] = st.ID
					break
				}
			}
		}
		const gq = `mutation($input: IssueCreateInput!) { issueCreate(input: $input) { success issue { id identifier title url } } }`
		var data struct {
			IssueCreate struct {
				Success bool `json:"success"`
				Issue   struct {
					Identifier string `json:"identifier"`
					Title      string `json:"title"`
					URL        string `json:"url"`
				} `json:"issue"`
			} `json:"issueCreate"`
		}
		if err := m.linearGraphQL(ctx, token, gq, map[string]interface{}{"input": input}, &data); err != nil {
			return "", err
		}
		if !data.IssueCreate.Success {
			return "", fmt.Errorf("Linear did not create the issue")
		}
		return fmt.Sprintf("Created Linear issue %s (%s): %s", data.IssueCreate.Issue.Identifier, data.IssueCreate.Issue.Title, data.IssueCreate.Issue.URL), nil

	case "update_issue", "update", "transition_issue":
		issueID, _ := params["issue_id"].(string)
		if strings.TrimSpace(issueID) == "" {
			issueID, _ = params["id"].(string)
		}
		issueID = strings.TrimSpace(issueID)
		if issueID == "" {
			return "", fmt.Errorf("Linear issue_id or identifier is required")
		}
		input := map[string]interface{}{}
		if title, _ := params["title"].(string); strings.TrimSpace(title) != "" {
			input["title"] = strings.TrimSpace(title)
		}
		if desc, _ := params["description"].(string); strings.TrimSpace(desc) != "" {
			input["description"] = strings.TrimSpace(desc)
		}
		if p, ok := asInt(params["priority"]); ok && p >= 0 && p <= 4 {
			input["priority"] = p
		}
		statusWant, _ := params["status"].(string)
		if strings.TrimSpace(statusWant) == "" {
			statusWant, _ = params["state"].(string)
		}
		if strings.TrimSpace(statusWant) != "" {
			const iq = `query($id: String!) { issue(id: $id) { id team { states { nodes { id name } } } } }`
			var idata struct {
				Issue *struct {
					ID   string `json:"id"`
					Team *struct {
						States struct {
							Nodes []struct {
								ID   string `json:"id"`
								Name string `json:"name"`
							} `json:"nodes"`
						} `json:"states"`
					} `json:"team"`
				} `json:"issue"`
			}
			if err := m.linearGraphQL(ctx, token, iq, map[string]interface{}{"id": issueID}, &idata); err != nil {
				return "", err
			}
			if idata.Issue == nil {
				return "", fmt.Errorf("Linear issue %q not found", issueID)
			}
			issueID = idata.Issue.ID
			var matchedState string
			if idata.Issue.Team != nil {
				for _, st := range idata.Issue.Team.States.Nodes {
					if strings.EqualFold(st.Name, strings.TrimSpace(statusWant)) {
						matchedState = st.ID
						break
					}
				}
			}
			if matchedState == "" {
				return "", fmt.Errorf("workflow state %q not found for issue %s", statusWant, issueID)
			}
			input["stateId"] = matchedState
		}
		if len(input) == 0 {
			return "", fmt.Errorf("at least one field (status/state, title, description, priority) is required to update")
		}
		const gq = `mutation($id: String!, $input: IssueUpdateInput!) { issueUpdate(id: $id, input: $input) { success issue { identifier title url state { name } } } }`
		var data struct {
			IssueUpdate struct {
				Success bool `json:"success"`
				Issue   struct {
					Identifier string `json:"identifier"`
					Title      string `json:"title"`
					URL        string `json:"url"`
					State      struct {
						Name string `json:"name"`
					} `json:"state"`
				} `json:"issue"`
			} `json:"issueUpdate"`
		}
		if err := m.linearGraphQL(ctx, token, gq, map[string]interface{}{"id": issueID, "input": input}, &data); err != nil {
			return "", err
		}
		if !data.IssueUpdate.Success {
			return "", fmt.Errorf("Linear issue update failed")
		}
		return fmt.Sprintf("Updated Linear issue %s -> [%s]: %s", data.IssueUpdate.Issue.Identifier, data.IssueUpdate.Issue.State.Name, data.IssueUpdate.Issue.URL), nil

	case "add_comment", "comment":
		issueID, _ := params["issue_id"].(string)
		if strings.TrimSpace(issueID) == "" {
			issueID, _ = params["id"].(string)
		}
		body, _ := params["body"].(string)
		if strings.TrimSpace(body) == "" {
			body, _ = params["comment"].(string)
		}
		if strings.TrimSpace(issueID) == "" || strings.TrimSpace(body) == "" {
			return "", fmt.Errorf("Linear issue_id and comment body are required")
		}
		const gq = `mutation($input: CommentCreateInput!) { commentCreate(input: $input) { success comment { url } } }`
		var data struct {
			CommentCreate struct {
				Success bool `json:"success"`
				Comment struct {
					URL string `json:"url"`
				} `json:"comment"`
			} `json:"commentCreate"`
		}
		if err := m.linearGraphQL(ctx, token, gq, map[string]interface{}{"input": map[string]interface{}{"issueId": strings.TrimSpace(issueID), "body": strings.TrimSpace(body)}}, &data); err != nil {
			return "", err
		}
		if !data.CommentCreate.Success {
			return "", fmt.Errorf("Linear comment creation failed")
		}
		return fmt.Sprintf("Added comment on Linear issue %s: %s", strings.TrimSpace(issueID), data.CommentCreate.Comment.URL), nil

	default:
		return "", fmt.Errorf("unsupported Linear action: %s", action)
	}
}

type jiraResource struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	URL  string `json:"url"`
}

func (m *ToolManager) resolveJiraCloud(ctx context.Context, token, preferredCloud string) (cloudID, siteURL string, err error) {
	base := m.getJiraBaseURL()
	raw, err := m.connectorRequest(ctx, http.MethodGet, base+"/oauth/token/accessible-resources", token, "application/json", nil, nil)
	if err != nil {
		return "", "", fmt.Errorf("failed fetching Jira sites: %w", err)
	}
	var resources []jiraResource
	if err := json.Unmarshal(raw, &resources); err != nil || len(resources) == 0 {
		return "", "", fmt.Errorf("no accessible Jira Cloud sites found for this Atlassian account")
	}
	if strings.TrimSpace(preferredCloud) != "" {
		pref := strings.TrimSpace(preferredCloud)
		for _, res := range resources {
			if strings.EqualFold(res.ID, pref) || strings.EqualFold(res.Name, pref) || strings.Contains(strings.ToLower(res.URL), strings.ToLower(pref)) {
				return res.ID, strings.TrimRight(res.URL, "/"), nil
			}
		}
	}
	return resources[0].ID, strings.TrimRight(resources[0].URL, "/"), nil
}

func toAtlassianDoc(text string) map[string]interface{} {
	return map[string]interface{}{
		"type":    "doc",
		"version": 1,
		"content": []map[string]interface{}{
			{
				"type": "paragraph",
				"content": []map[string]interface{}{
					{"type": "text", "text": text},
				},
			},
		},
	}
}

func extractAtlassianText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var plain string
	if json.Unmarshal(raw, &plain) == nil && plain != "" {
		return plain
	}
	var node struct {
		Text    string            `json:"text"`
		Content []json.RawMessage `json:"content"`
	}
	if json.Unmarshal(raw, &node) != nil {
		return ""
	}
	var parts []string
	if strings.TrimSpace(node.Text) != "" {
		parts = append(parts, node.Text)
	}
	for _, child := range node.Content {
		if sub := extractAtlassianText(child); sub != "" {
			parts = append(parts, sub)
		}
	}
	return strings.TrimSpace(strings.Join(parts, " "))
}

func (m *ToolManager) executeJira(ctx context.Context, token, action string, params map[string]interface{}) (string, error) {
	act := strings.ToLower(strings.TrimSpace(action))
	if act == "" {
		act = "search_issues"
	}

	preferredCloud, _ := params["cloud_id"].(string)
	if strings.TrimSpace(preferredCloud) == "" {
		preferredCloud, _ = params["site"].(string)
	}
	cloudID, siteURL, err := m.resolveJiraCloud(ctx, token, preferredCloud)
	if err != nil {
		return "", err
	}
	apiBase := fmt.Sprintf("%s/ex/jira/%s/rest/api/3", m.getJiraBaseURL(), url.PathEscape(cloudID))

	switch act {
	case "list_projects", "projects":
		raw, err := m.connectorRequest(ctx, http.MethodGet, apiBase+"/project/search?maxResults=25", token, "application/json", nil, nil)
		if err != nil {
			return "", err
		}
		var out struct {
			Values []struct {
				Key  string `json:"key"`
				Name string `json:"name"`
			} `json:"values"`
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			return "", err
		}
		if len(out.Values) == 0 {
			return "No Jira projects found.", nil
		}
		var sb strings.Builder
		sb.WriteString("Jira Projects:\n")
		for _, p := range out.Values {
			sb.WriteString(fmt.Sprintf("- [%s] %s\n", p.Key, p.Name))
		}
		return strings.TrimSpace(sb.String()), nil

	case "search_issues", "list_issues", "issues", "search":
		q, _ := params["query"].(string)
		q = strings.TrimSpace(q)
		jql := "assignee = currentUser() ORDER BY updated DESC"
		if q != "" {
			if strings.Contains(q, "=") || strings.Contains(strings.ToUpper(q), "ORDER BY") || strings.Contains(q, "~") {
				jql = q
			} else {
				safe := strings.ReplaceAll(q, `"`, `\"`)
				jql = fmt.Sprintf(`text ~ "%s" ORDER BY updated DESC`, safe)
			}
		}
		endpoint := apiBase + "/search/jql?maxResults=12&fields=summary,status,assignee,priority&jql=" + url.QueryEscape(jql)
		raw, err := m.connectorRequest(ctx, http.MethodGet, endpoint, token, "application/json", nil, nil)
		if err != nil {
			return "", err
		}
		var out struct {
			Issues []struct {
				Key    string `json:"key"`
				Fields struct {
					Summary string `json:"summary"`
					Status  struct {
						Name string `json:"name"`
					} `json:"status"`
					Assignee *struct {
						DisplayName string `json:"displayName"`
					} `json:"assignee"`
				} `json:"fields"`
			} `json:"issues"`
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			return "", err
		}
		if len(out.Issues) == 0 {
			return "No matching Jira issues found.", nil
		}
		var sb strings.Builder
		for _, iss := range out.Issues {
			assignee := "Unassigned"
			if iss.Fields.Assignee != nil && iss.Fields.Assignee.DisplayName != "" {
				assignee = iss.Fields.Assignee.DisplayName
			}
			link := siteURL + "/browse/" + iss.Key
			sb.WriteString(fmt.Sprintf("- %s: %s [%s | %s] (%s)\n", iss.Key, iss.Fields.Summary, iss.Fields.Status.Name, assignee, link))
		}
		return strings.TrimSpace(sb.String()), nil

	case "get_issue", "read_issue":
		key, _ := params["issue_key"].(string)
		if strings.TrimSpace(key) == "" {
			key, _ = params["issue_id"].(string)
		}
		key = strings.TrimSpace(key)
		if key == "" {
			return "", fmt.Errorf("Jira issue_key (e.g. PROJ-42) is required")
		}
		raw, err := m.connectorRequest(ctx, http.MethodGet, apiBase+"/issue/"+url.PathEscape(key), token, "application/json", nil, nil)
		if err != nil {
			return "", err
		}
		var iss struct {
			Key    string `json:"key"`
			Fields struct {
				Summary     string          `json:"summary"`
				Description json.RawMessage `json:"description"`
				Status      struct {
					Name string `json:"name"`
				} `json:"status"`
				Assignee *struct {
					DisplayName string `json:"displayName"`
				} `json:"assignee"`
				Comment *struct {
					Comments []struct {
						Author *struct {
							DisplayName string `json:"displayName"`
						} `json:"author"`
						Body json.RawMessage `json:"body"`
					} `json:"comments"`
				} `json:"comment"`
			} `json:"fields"`
		}
		if err := json.Unmarshal(raw, &iss); err != nil {
			return "", err
		}
		assignee := "Unassigned"
		if iss.Fields.Assignee != nil && iss.Fields.Assignee.DisplayName != "" {
			assignee = iss.Fields.Assignee.DisplayName
		}
		var sb strings.Builder
		sb.WriteString(fmt.Sprintf("%s: %s\nStatus: %s | Assignee: %s\nURL: %s/browse/%s\n",
			iss.Key, iss.Fields.Summary, iss.Fields.Status.Name, assignee, siteURL, iss.Key))
		if desc := extractAtlassianText(iss.Fields.Description); desc != "" {
			sb.WriteString("\nDescription:\n" + desc + "\n")
		}
		if iss.Fields.Comment != nil && len(iss.Fields.Comment.Comments) > 0 {
			sb.WriteString("\nRecent Comments:\n")
			for _, c := range iss.Fields.Comment.Comments {
				who := "User"
				if c.Author != nil && c.Author.DisplayName != "" {
					who = c.Author.DisplayName
				}
				sb.WriteString(fmt.Sprintf("- %s: %s\n", who, extractAtlassianText(c.Body)))
			}
		}
		// Include valid workflow transitions so the user/model can move states cleanly without guessing.
		if trRaw, tErr := m.connectorRequest(ctx, http.MethodGet, apiBase+"/issue/"+url.PathEscape(key)+"/transitions", token, "application/json", nil, nil); tErr == nil {
			var tr struct {
				Transitions []struct {
					Name string `json:"name"`
				} `json:"transitions"`
			}
			if json.Unmarshal(trRaw, &tr) == nil && len(tr.Transitions) > 0 {
				var names []string
				for _, t := range tr.Transitions {
					names = append(names, t.Name)
				}
				sb.WriteString("\nAvailable Transitions: " + strings.Join(names, ", "))
			}
		}
		return strings.TrimSpace(sb.String()), nil

	case "create_issue", "create":
		projectKey, _ := params["project_key"].(string)
		if strings.TrimSpace(projectKey) == "" {
			projectKey, _ = params["project"].(string)
		}
		projectKey = strings.TrimSpace(projectKey)
		summary, _ := params["summary"].(string)
		if strings.TrimSpace(summary) == "" {
			summary, _ = params["title"].(string)
		}
		summary = strings.TrimSpace(summary)
		if summary == "" {
			return "", fmt.Errorf("Jira issue summary/title is required")
		}
		if projectKey == "" {
			pRaw, pErr := m.connectorRequest(ctx, http.MethodGet, apiBase+"/project/search?maxResults=5", token, "application/json", nil, nil)
			if pErr == nil {
				var pList struct {
					Values []struct {
						Key string `json:"key"`
					} `json:"values"`
				}
				if json.Unmarshal(pRaw, &pList) == nil && len(pList.Values) > 0 {
					projectKey = pList.Values[0].Key
				}
			}
		}
		if projectKey == "" {
			return "", fmt.Errorf("Jira project_key is required")
		}
		issueType, _ := params["issue_type"].(string)
		if strings.TrimSpace(issueType) == "" {
			issueType = "Task"
		}
		fields := map[string]interface{}{
			"project":   map[string]string{"key": projectKey},
			"summary":   summary,
			"issuetype": map[string]string{"name": strings.TrimSpace(issueType)},
		}
		if desc, _ := params["description"].(string); strings.TrimSpace(desc) != "" {
			fields["description"] = toAtlassianDoc(strings.TrimSpace(desc))
		}
		raw, err := m.connectorRequest(ctx, http.MethodPost, apiBase+"/issue", token, "application/json", map[string]interface{}{"fields": fields}, nil)
		if err != nil {
			return "", err
		}
		var out struct {
			Key string `json:"key"`
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			return "", err
		}
		return fmt.Sprintf("Created Jira issue %s (%s): %s/browse/%s", out.Key, summary, siteURL, out.Key), nil

	case "transition_issue", "update_issue", "update":
		key, _ := params["issue_key"].(string)
		if strings.TrimSpace(key) == "" {
			key, _ = params["issue_id"].(string)
		}
		key = strings.TrimSpace(key)
		statusWant, _ := params["status"].(string)
		if strings.TrimSpace(statusWant) == "" {
			statusWant, _ = params["transition"].(string)
		}
		statusWant = strings.TrimSpace(statusWant)
		if key == "" || statusWant == "" {
			return "", fmt.Errorf("Jira issue_key and target status/transition are required")
		}
		trRaw, err := m.connectorRequest(ctx, http.MethodGet, apiBase+"/issue/"+url.PathEscape(key)+"/transitions", token, "application/json", nil, nil)
		if err != nil {
			return "", err
		}
		var tr struct {
			Transitions []struct {
				ID   string `json:"id"`
				Name string `json:"name"`
				To   struct {
					Name string `json:"name"`
				} `json:"to"`
			} `json:"transitions"`
		}
		if err := json.Unmarshal(trRaw, &tr); err != nil {
			return "", err
		}
		var chosenID, chosenName string
		for _, t := range tr.Transitions {
			if strings.EqualFold(t.Name, statusWant) || strings.EqualFold(t.To.Name, statusWant) {
				chosenID = t.ID
				chosenName = t.Name
				break
			}
		}
		if chosenID == "" {
			var avail []string
			for _, t := range tr.Transitions {
				avail = append(avail, t.Name)
			}
			return "", fmt.Errorf("transition %q not found on %s (available: %s)", statusWant, key, strings.Join(avail, ", "))
		}
		_, err = m.connectorRequest(ctx, http.MethodPost, apiBase+"/issue/"+url.PathEscape(key)+"/transitions", token, "application/json",
			map[string]interface{}{"transition": map[string]string{"id": chosenID}}, nil)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("Transitioned Jira issue %s to %s: %s/browse/%s", key, chosenName, siteURL, key), nil

	case "add_comment", "comment":
		key, _ := params["issue_key"].(string)
		if strings.TrimSpace(key) == "" {
			key, _ = params["issue_id"].(string)
		}
		body, _ := params["body"].(string)
		if strings.TrimSpace(body) == "" {
			body, _ = params["comment"].(string)
		}
		if strings.TrimSpace(key) == "" || strings.TrimSpace(body) == "" {
			return "", fmt.Errorf("Jira issue_key and comment body are required")
		}
		_, err := m.connectorRequest(ctx, http.MethodPost, apiBase+"/issue/"+url.PathEscape(strings.TrimSpace(key))+"/comment", token, "application/json",
			map[string]interface{}{"body": toAtlassianDoc(strings.TrimSpace(body))}, nil)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("Added comment to Jira issue %s: %s/browse/%s", strings.TrimSpace(key), siteURL, strings.TrimSpace(key)), nil

	default:
		return "", fmt.Errorf("unsupported Jira action: %s", action)
	}
}

func asInt(v interface{}) (int, bool) {
	switch t := v.(type) {
	case int:
		return t, true
	case int64:
		return int(t), true
	case float64:
		return int(t), true
	default:
		return 0, false
	}
}
