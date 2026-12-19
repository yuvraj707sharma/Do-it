package tools

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestWebFetchHelpers_PrioritizeCareersAndExtractContacts(t *testing.T) {
	base, _ := url.Parse("https://acme.ai/")
	rawHTML := `
		<html><body>
			<a href="/privacy">Privacy</a>
			<a href="/terms">Terms</a>
			<a href="/blog">Blog</a>
			<a href="/careers">Careers</a>
			<a href="/team">Team</a>
			<a href="https://boards.greenhouse.io/acme/jobs/123">Open Roles</a>
			<p>Email talent@acme.ai or careers@acme.ai; ignore noreply@acme.ai and hero@2x.png</p>
		</body></html>`

	seen := map[string]bool{base.String(): true}
	links := extractSubPageLinks(rawHTML, base, seen, 3)
	if len(links) < 2 || !strings.HasSuffix(links[0], "/careers") || !strings.HasSuffix(links[1], "/team") {
		t.Fatalf("expected /careers and /team prioritized first, got: %#v", links)
	}

	emails, ats := extractPublicContactsAndATS(rawHTML)
	if len(emails) != 2 || emails[0] != "talent@acme.ai" || emails[1] != "careers@acme.ai" {
		t.Fatalf("expected filtered emails, got: %#v", emails)
	}
	if len(ats) != 1 || !strings.Contains(ats[0], "greenhouse.io") {
		t.Fatalf("expected greenhouse ATS link, got: %#v", ats)
	}
}

func TestResearchService_SerpAPIJobsAndRecruitingTeam(t *testing.T) {
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		eng := r.URL.Query().Get("engine")
		if eng == "google_jobs" {
			_, _ = w.Write([]byte(`{
				"jobs_results": [{
					"title": "AI Engineering Intern",
					"company_name": "VectorLabs",
					"location": "Bengaluru, India",
					"detected_extensions": {"posted_at": "2 days ago", "schedule_type": "Internship"},
					"apply_options": [{"title": "Greenhouse", "link": "https://boards.greenhouse.io/vectorlabs/jobs/42"}],
					"description": "Build LLM agents in Go and Python."
				}]
			}`))
			return
		}
		if eng == "google" {
			_, _ = w.Write([]byte(`{
				"organic_results": [{
					"title": "Riya Sen - Head of Talent at VectorLabs",
					"link": "https://vectorlabs.ai/team",
					"snippet": "Leading technical recruiting & university internships at VectorLabs."
				}]
			}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	mgr := NewToolManager(nil)
	mgr.SetHTTPClient(srv.Client())
	mgr.SetTravelCredentials("", "", "", "", "serp-secret-key")
	mgr.SetBaseURLOverride("research", srv.URL)
	mgr.research.fetchFn = func(_ context.Context, rawURL string) (string, error) {
		return "<untrusted_web>\nTitle: VectorLabs Team\nURL: " + rawURL + "\nPublic Contacts Found: talent@vectorlabs.ai\nHiring / ATS Links Found: https://boards.greenhouse.io/vectorlabs\n</untrusted_web>", nil
	}

	jobsRes, err := mgr.ExecuteAction(ctx, "u1", "research_action", map[string]interface{}{
		"action":   "search_jobs",
		"query":    "AI Engineering",
		"location": "Bengaluru",
		"type":     "internship",
	})
	if err != nil || !strings.Contains(jobsRes, "AI Engineering Intern") || !strings.Contains(jobsRes, "greenhouse.io/vectorlabs/jobs/42") {
		t.Fatalf("search_jobs failed: res=%q err=%v", jobsRes, err)
	}

	recRes, err := mgr.ExecuteAction(ctx, "u1", "research_action", map[string]interface{}{
		"action":  "find_recruiting_team",
		"company": "VectorLabs",
		"role":    "Engineering",
	})
	if err != nil || !strings.Contains(recRes, "Riya Sen") || !strings.Contains(recRes, "talent@vectorlabs.ai") {
		t.Fatalf("find_recruiting_team failed: res=%q err=%v", recRes, err)
	}

	deepRes, err := mgr.ExecuteAction(ctx, "u1", "research_action", map[string]interface{}{
		"action": "deep_research",
		"query":  "VectorLabs Series A hiring",
	})
	if err != nil || !strings.Contains(deepRes, "vectorlabs.ai/team") {
		t.Fatalf("deep_research failed: res=%q err=%v", deepRes, err)
	}
}
