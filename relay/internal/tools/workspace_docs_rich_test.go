package tools

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestBuildGoogleDocsRichBatch_MarkdownToDocsStylesAndUTF16(t *testing.T) {
	src := strings.Join([]string{
		"# Q1 Traction 🚀",
		"> **Key Win:** Revenue grew *42% MoM* to `₹4,85,000`.",
		"---",
		"## Priorities",
		"- Ship native **Docs formatting**",
		"- Fix `DNS` failover",
		"1. Verify production logs",
		"2. Send report",
	}, "\n")

	plain, reqs := buildGoogleDocsRichBatch(src, 1)

	if strings.Contains(plain, "# ") || strings.Contains(plain, "**") || strings.Contains(plain, "---") || strings.Contains(plain, "`") {
		t.Fatalf("expected raw markdown markers stripped in plain text, got:\n%s", plain)
	}
	if !strings.Contains(plain, "Q1 Traction 🚀\n") || !strings.Contains(plain, "Key Win: Revenue grew 42% MoM to ₹4,85,000.\n") {
		t.Fatalf("expected clean plain text content preserved, got:\n%s", plain)
	}

	rawJSON, _ := json.Marshal(reqs)
	s := string(rawJSON)
	for _, want := range []string{
		`"namedStyleType":"HEADING_1"`,
		`"namedStyleType":"HEADING_2"`,
		`"bulletPreset":"BULLET_DISC_CIRCLE_SQUARE"`,
		`"bulletPreset":"NUMBERED_DECIMAL_ALPHA_ROMAN"`,
		`"bold":true`,
		`"italic":true`,
		`"fontFamily":"Roboto Mono"`,
		`"borderLeft"`,
		`"borderBottom"`,
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("expected rich request to contain %s, got: %s", want, s)
		}
	}

	// Verify UTF-16 offset alignment after surrogate-pair emoji 🚀 (2 UTF-16 code units).
	// Line 1: "Q1 Traction 🚀\n" = 12 + 2 + 1 = 15 UTF-16 code units -> line 2 starts at index 16.
	// Line 2: "Key Win: Revenue grew 42% MoM to ₹4,85,000." -> "Key Win:" spans [16, 24).
	foundKeyWinBold := false
	for _, r := range reqs {
		ut, ok := r["updateTextStyle"].(map[string]interface{})
		if !ok {
			continue
		}
		ts, _ := ut["textStyle"].(map[string]interface{})
		rng, _ := ut["range"].(map[string]interface{})
		if ts["bold"] == true && rng["startIndex"] == 16 && rng["endIndex"] == 24 {
			foundKeyWinBold = true
			break
		}
	}
	if !foundKeyWinBold {
		t.Fatalf("expected bold span 'Key Win:' at UTF-16 range [16, 24) after emoji; reqs=%s", s)
	}
}

func TestDocsService_CreateAndAppendRichFormatting(t *testing.T) {
	var batches []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/documents":
			_, _ = w.Write([]byte(`{"documentId":"doc-rich-1","title":"Investor Brief"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/documents/doc-rich-1":
			_, _ = w.Write([]byte(`{"documentId":"doc-rich-1","body":{"content":[{"endIndex":22}]}}`))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, ":batchUpdate"):
			var buf strings.Builder
			tmp := make([]byte, 32*1024)
			for {
				n, err := r.Body.Read(tmp)
				if n > 0 {
					buf.Write(tmp[:n])
				}
				if err != nil {
					break
				}
			}
			batches = append(batches, buf.String())
			_, _ = w.Write([]byte(`{"replies":[]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	ds := NewDocsService(srv.Client(), srv.URL+"/v1")
	res, err := ds.CreateWithText(context.Background(), "tok", "Investor Brief", "# Executive Summary\n- **MRR:** Up 40%")
	if err != nil || !strings.Contains(res, "doc-rich-1") {
		t.Fatalf("CreateWithText failed: res=%q err=%v", res, err)
	}
	if _, err := ds.AppendText(context.Background(), "tok", "doc-rich-1", "## Next Steps\n1. Send deck"); err != nil {
		t.Fatalf("AppendText failed: %v", err)
	}
	if len(batches) != 2 {
		t.Fatalf("expected 2 batchUpdate calls, got %d", len(batches))
	}
	if !strings.Contains(batches[0], `"HEADING_1"`) || !strings.Contains(batches[0], `"BULLET_DISC_CIRCLE_SQUARE"`) {
		t.Fatalf("expected CreateWithText batchUpdate to include headings & bullets: %s", batches[0])
	}
	if !strings.Contains(batches[1], `"HEADING_2"`) || !strings.Contains(batches[1], `"index":21`) {
		t.Fatalf("expected AppendText batchUpdate to insert HEADING_2 at endIndex-1 (21): %s", batches[1])
	}
}
