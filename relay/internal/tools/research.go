package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// ResearchService provides live job/internship discovery (SerpAPI Google Jobs + ATS boards),
// public recruiting-team & contact discovery, and multi-page web research.
type ResearchService struct {
	mu          sync.RWMutex
	httpClient  *http.Client
	serpAPIKey  string
	serpBaseURL string
	fetchFn     func(ctx context.Context, rawURL string) (string, error)
}

func NewResearchService(client *http.Client) *ResearchService {
	if client == nil {
		client = DefaultGoogleHTTPClient()
	}
	return &ResearchService{
		httpClient:  client,
		serpBaseURL: defaultSerpAPIBaseURL,
		fetchFn: func(ctx context.Context, rawURL string) (string, error) {
			return WebFetchMultiPage(ctx, rawURL, 3)
		},
	}
}

func (s *ResearchService) SetCredentials(serpAPIKey string) {
	s.mu.Lock()
	s.serpAPIKey = strings.TrimSpace(serpAPIKey)
	s.mu.Unlock()
}

func (s *ResearchService) SetHTTPClient(client *http.Client) {
	if client == nil {
		client = DefaultGoogleHTTPClient()
	}
	s.mu.Lock()
	s.httpClient = client
	s.mu.Unlock()
}

func (s *ResearchService) SetEndpoint(baseURL string) {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL == "" {
		return
	}
	s.mu.Lock()
	s.serpBaseURL = baseURL
	s.mu.Unlock()
}

func (s *ResearchService) HasSerpAPI() bool {
	s.mu.RLock()
	has := s.serpAPIKey != ""
	s.mu.RUnlock()
	return has
}

func (s *ResearchService) client() *http.Client {
	s.mu.RLock()
	c := s.httpClient
	s.mu.RUnlock()
	if c == nil {
		return DefaultGoogleHTTPClient()
	}
	return c
}

func (s *ResearchService) serpConfig() (key, base string) {
	s.mu.RLock()
	key, base = s.serpAPIKey, s.serpBaseURL
	s.mu.RUnlock()
	if base == "" {
		base = defaultSerpAPIBaseURL
	}
	return key, base
}

func (s *ResearchService) Execute(ctx context.Context, params map[string]interface{}) (string, error) {
	act, _ := params["action"].(string)
	act = strings.ToLower(strings.TrimSpace(act))
	if act == "" {
		if _, ok := params["company"]; ok {
			act = "find_recruiting_team"
		} else {
			act = "search_jobs"
		}
	}

	switch act {
	case "search_jobs", "search_internships", "jobs", "internships":
		return s.searchJobs(ctx, params)
	case "find_recruiting_team", "recruiting_team", "find_recruiters", "company_contacts":
		return s.findRecruitingTeam(ctx, params)
	case "deep_research", "research", "web_research":
		return s.deepResearch(ctx, params)
	default:
		return "", fmt.Errorf("unsupported research_action: %s", act)
	}
}

func (s *ResearchService) fetchJSON(ctx context.Context, endpoint string) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := s.client().Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	return raw, resp.StatusCode, err
}

func (s *ResearchService) searchJobs(ctx context.Context, params map[string]interface{}) (string, error) {
	query, _ := params["query"].(string)
	if strings.TrimSpace(query) == "" {
		query, _ = params["role"].(string)
	}
	location, _ := params["location"].(string)
	jobType, _ := params["type"].(string)
	query = strings.TrimSpace(query)
	location = strings.TrimSpace(location)
	jobType = strings.TrimSpace(jobType)
	if query == "" {
		return "", fmt.Errorf("query (e.g. 'AI engineering internship') is required")
	}

	fullQ := query
	if jobType != "" && !strings.Contains(strings.ToLower(fullQ), strings.ToLower(jobType)) {
		fullQ += " " + jobType
	}

	serpKey, serpBase := s.serpConfig()
	if serpKey == "" {
		return WrapUntrustedWeb(fmt.Sprintf(
			"SERPAPI_API_KEY is not configured yet for Google Jobs structured listings.\n"+
				"Tip: Use web_search with query \"%s (site:boards.greenhouse.io OR site:jobs.lever.co OR site:jobs.ashbyhq.com OR site:workatastartup.com)\" plus producthunt_action, or add SERPAPI_API_KEY to .env for instant Google Jobs & recruiter search.",
			fullQ)), nil
	}

	// 1. Primary: SerpAPI Google Jobs
	jobsURL := fmt.Sprintf("%s/search.json?engine=google_jobs&q=%s&api_key=%s",
		serpBase, url.QueryEscape(fullQ), url.QueryEscape(serpKey))
	if location != "" {
		jobsURL += "&location=" + url.QueryEscape(location)
	}
	raw, code, err := s.fetchJSON(ctx, jobsURL)
	if err != nil {
		return "", fmt.Errorf("SerpAPI google_jobs request failed: %w", err)
	}
	if code < 200 || code >= 300 {
		return "", fmt.Errorf("SerpAPI google_jobs HTTP %d: %s", code, strings.TrimSpace(string(raw)))
	}

	var jobsResp struct {
		JobsResults []struct {
			Title       string `json:"title"`
			CompanyName string `json:"company_name"`
			Location    string `json:"location"`
			Via         string `json:"via"`
			Description string `json:"description"`
			DetectedExt struct {
				PostedAt     string `json:"posted_at"`
				ScheduleType string `json:"schedule_type"`
			} `json:"detected_extensions"`
			ApplyOptions []struct {
				Title string `json:"title"`
				Link  string `json:"link"`
			} `json:"apply_options"`
		} `json:"jobs_results"`
	}
	_ = json.Unmarshal(raw, &jobsResp)

	var sb strings.Builder
	if len(jobsResp.JobsResults) > 0 {
		sb.WriteString(fmt.Sprintf("Live Jobs & Internships for %q", fullQ))
		if location != "" {
			sb.WriteString(" (" + location + ")")
		}
		sb.WriteString(":\n\n")
		for i, j := range jobsResp.JobsResults {
			if i >= 8 {
				break
			}
			applyLink := ""
			if len(j.ApplyOptions) > 0 {
				applyLink = j.ApplyOptions[0].Link
			}
			metaParts := []string{}
			if j.Location != "" {
				metaParts = append(metaParts, j.Location)
			}
			if j.DetectedExt.ScheduleType != "" {
				metaParts = append(metaParts, j.DetectedExt.ScheduleType)
			}
			if j.DetectedExt.PostedAt != "" {
				metaParts = append(metaParts, j.DetectedExt.PostedAt)
			}
			sb.WriteString(fmt.Sprintf("%d. %s — %s (%s)\n", i+1, j.Title, j.CompanyName, strings.Join(metaParts, " | ")))
			if applyLink != "" {
				sb.WriteString("   Apply: " + applyLink + "\n")
			}
			desc := strings.TrimSpace(strings.ReplaceAll(j.Description, "\n", " "))
			if len(desc) > 180 {
				desc = desc[:177] + "..."
			}
			if desc != "" {
				sb.WriteString("   Summary: " + desc + "\n")
			}
		}
		return WrapUntrustedWeb(strings.TrimSpace(sb.String())), nil
	}

	// 2. Fallback: SerpAPI Google search scoped across high-signal ATS boards (Greenhouse, Lever, Ashby, YC, Wellfound)
	atsQ := fmt.Sprintf("%s (site:boards.greenhouse.io OR site:jobs.lever.co OR site:jobs.ashbyhq.com OR site:workatastartup.com OR site:wellfound.com)", fullQ)
	if location != "" {
		atsQ += " " + location
	}
	return s.serpGoogleSearch(ctx, serpKey, serpBase, atsQ, "ATS Startup Job Boards")
}

func (s *ResearchService) findRecruitingTeam(ctx context.Context, params map[string]interface{}) (string, error) {
	company, _ := params["company"].(string)
	website, _ := params["website"].(string)
	if strings.TrimSpace(website) == "" {
		website, _ = params["domain"].(string)
	}
	roleHint, _ := params["role"].(string)
	company = strings.TrimSpace(company)
	website = strings.TrimSpace(website)
	roleHint = strings.TrimSpace(roleHint)
	if company == "" && website == "" {
		return "", fmt.Errorf("company name or website URL is required")
	}

	if website != "" && !strings.HasPrefix(strings.ToLower(website), "http://") && !strings.HasPrefix(strings.ToLower(website), "https://") {
		website = "https://" + website
	}

	var sb strings.Builder
	sb.WriteString("Public Recruiting Team & Hiring Intelligence")
	if company != "" {
		sb.WriteString(" — " + company)
	}
	sb.WriteString(":\n\n")

	serpKey, serpBase := s.serpConfig()
	if serpKey != "" && company != "" {
		recQ := fmt.Sprintf("%q (recruiter OR \"talent acquisition\" OR \"hiring manager\" OR founder OR \"head of talent\" OR careers)", company)
		if roleHint != "" {
			recQ += " " + roleHint
		}
		if res, err := s.serpGoogleRawResults(ctx, serpKey, serpBase, recQ, 6); err == nil && len(res) > 0 {
			sb.WriteString("Public Recruiter / Hiring Lead Search Results:\n")
			for i, r := range res {
				sb.WriteString(fmt.Sprintf("%d. %s\n   URL: %s\n", i+1, r.Title, r.Link))
				if r.Snippet != "" {
					sb.WriteString("   Details: " + r.Snippet + "\n")
				}
				// Auto-pick official company domain if caller didn't pass website
				if website == "" && !strings.Contains(strings.ToLower(r.Link), "linkedin.com") &&
					!strings.Contains(strings.ToLower(r.Link), "glassdoor.") && !strings.Contains(strings.ToLower(r.Link), "indeed.") {
					if u, pErr := url.Parse(r.Link); pErr == nil && u.Scheme != "" && u.Host != "" {
						website = u.Scheme + "://" + u.Host
					}
				}
			}
			sb.WriteString("\n")
		}
	} else if serpKey == "" && website == "" {
		sb.WriteString("Tip: Pass website URL (e.g. https://company.com) or add SERPAPI_API_KEY so DUIT can discover both public recruiters and /careers /team contact pages automatically.\n")
	}

	if website != "" {
		s.mu.RLock()
		fetchFn := s.fetchFn
		s.mu.RUnlock()
		if fetchFn != nil {
			fCtx, cancel := context.WithTimeout(ctx, 14*time.Second)
			siteText, err := fetchFn(fCtx, website)
			cancel()
			if err == nil && strings.TrimSpace(siteText) != "" {
				cleanSite := strings.TrimPrefix(strings.TrimSpace(siteText), "<untrusted_web>")
				cleanSite = strings.TrimSuffix(cleanSite, "</untrusted_web>")
				if len(cleanSite) > 3500 {
					cleanSite = cleanSite[:3497] + "..."
				}
				sb.WriteString("Company Website, Careers & Team Crawl (" + website + "):\n")
				sb.WriteString(strings.TrimSpace(cleanSite) + "\n")
			} else if err != nil {
				sb.WriteString(fmt.Sprintf("Website crawl note (%s): %v\n", website, err))
			}
		}
	}

	return WrapUntrustedWeb(strings.TrimSpace(sb.String())), nil
}

func (s *ResearchService) deepResearch(ctx context.Context, params map[string]interface{}) (string, error) {
	query, _ := params["query"].(string)
	query = strings.TrimSpace(query)
	if query == "" {
		return "", fmt.Errorf("research query is required")
	}
	serpKey, serpBase := s.serpConfig()
	if serpKey == "" {
		return WrapUntrustedWeb("SERPAPI_API_KEY is not configured yet for SerpAPI deep research; use built-in web_search + web_fetch on top URLs."), nil
	}
	return s.serpGoogleSearch(ctx, serpKey, serpBase, query, "Web Research Results")
}

type serpOrganicHit struct {
	Title   string
	Link    string
	Snippet string
}

func (s *ResearchService) serpGoogleRawResults(ctx context.Context, serpKey, serpBase, query string, maxHits int) ([]serpOrganicHit, error) {
	endpoint := fmt.Sprintf("%s/search.json?engine=google&q=%s&num=%d&api_key=%s",
		serpBase, url.QueryEscape(query), maxHits, url.QueryEscape(serpKey))
	raw, code, err := s.fetchJSON(ctx, endpoint)
	if err != nil {
		return nil, err
	}
	if code < 200 || code >= 300 {
		return nil, fmt.Errorf("SerpAPI google HTTP %d: %s", code, strings.TrimSpace(string(raw)))
	}
	var out struct {
		OrganicResults []struct {
			Title   string `json:"title"`
			Link    string `json:"link"`
			Snippet string `json:"snippet"`
		} `json:"organic_results"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	hits := make([]serpOrganicHit, 0, len(out.OrganicResults))
	for _, r := range out.OrganicResults {
		hits = append(hits, serpOrganicHit{Title: r.Title, Link: r.Link, Snippet: r.Snippet})
		if len(hits) >= maxHits {
			break
		}
	}
	return hits, nil
}

func (s *ResearchService) serpGoogleSearch(ctx context.Context, serpKey, serpBase, query, header string) (string, error) {
	hits, err := s.serpGoogleRawResults(ctx, serpKey, serpBase, query, 7)
	if err != nil {
		return "", err
	}
	if len(hits) == 0 {
		return WrapUntrustedWeb("No search results found for " + query), nil
	}
	var sb strings.Builder
	sb.WriteString(header + " for " + query + ":\n\n")
	for i, h := range hits {
		sb.WriteString(fmt.Sprintf("%d. %s\n   URL: %s\n", i+1, h.Title, h.Link))
		if h.Snippet != "" {
			sb.WriteString("   " + h.Snippet + "\n")
		}
	}
	return WrapUntrustedWeb(strings.TrimSpace(sb.String())), nil
}
