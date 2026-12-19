package tools

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestResolveZohoDC_StrictAllowlist(t *testing.T) {
	dc, base := ResolveZohoDC("https://accounts.zoho.in", "")
	if dc != "in" || base != "https://accounts.zoho.in" {
		t.Fatalf("expected India DC, got dc=%q base=%q", dc, base)
	}

	// SSRF defense: arbitrary attacker host must fall back cleanly to default US DC
	dcEvil, baseEvil := ResolveZohoDC("http://169.254.169.254/latest", "")
	if dcEvil != "com" || baseEvil != "https://accounts.zoho.com" {
		t.Fatalf("expected safe default DC for non-Zoho URL, got dc=%q base=%q", dcEvil, baseEvil)
	}

	encoded := EncodeZohoTokenScope("eu", "ZohoMail.messages.ALL,ZohoCRM.modules.ALL")
	parsedDC, parsedScopes := ParseZohoTokenScope(encoded)
	if parsedDC != "eu" || parsedScopes != "ZohoMail.messages.ALL,ZohoCRM.modules.ALL" {
		t.Fatalf("unexpected Zoho scope roundtrip: dc=%q scopes=%q", parsedDC, parsedScopes)
	}
}

func TestExecuteZoho_MailAndCRM(t *testing.T) {
	var seenAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[{"id":"lead_1","Last_Name":"Sharma"}]}`)
	}))
	defer srv.Close()

	mgr := NewToolManager(nil)
	mgr.SetHTTPClient(&http.Client{
		Transport: rewriteHostTransport{target: srv.URL, rt: http.DefaultTransport},
	})

	out, err := mgr.executeZoho(context.Background(), "zoho-tok-123", "in", "crm_list_records", map[string]interface{}{
		"module": "Leads",
	})
	if err != nil {
		t.Fatalf("executeZoho failed: %v", err)
	}
	if seenAuth != "Zoho-oauthtoken zoho-tok-123" {
		t.Fatalf("expected Zoho-oauthtoken header, got %q", seenAuth)
	}
	if !strings.Contains(out, "Sharma") || !strings.Contains(out, "<untrusted_workspace>") {
		t.Fatalf("expected wrapped CRM output, got: %s", out)
	}
}

type rewriteHostTransport struct {
	target string
	rt     http.RoundTripper
}

func (t rewriteHostTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	cloned := req.Clone(req.Context())
	targetReq, _ := http.NewRequestWithContext(req.Context(), req.Method, t.target+req.URL.RequestURI(), req.Body)
	targetReq.Header = cloned.Header
	return t.rt.RoundTrip(targetReq)
}
