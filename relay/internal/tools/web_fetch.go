package tools

import (
	"bytes"
	"compress/zlib"
	"context"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

var (
	scriptRegex   = regexp.MustCompile(`(?is)<script.*?</script>`)
	styleRegex    = regexp.MustCompile(`(?is)<style.*?</style>`)
	tagRegex      = regexp.MustCompile(`(?s)<[^>]+>`)
	titleRegex    = regexp.MustCompile(`(?is)<title>(.*?)</title>`)
	metaTagRegex  = regexp.MustCompile(`(?is)<meta\b[^>]+>`)
	attrPropRegex = regexp.MustCompile(`(?is)(?:property|name)\s*=\s*["']([^"']+)["']`)
	attrContRegex = regexp.MustCompile(`(?is)content\s*=\s*["']([^"']*)["']`)
	spaceRegex    = regexp.MustCompile(`\s+`)
	// hrefRegex extracts href links from anchor tags for sub-page crawling
	hrefRegex  = regexp.MustCompile(`(?i)<a[^>]+href=["']([^"'#?][^"']*)["']`)
	emailRegex = regexp.MustCompile(`[a-zA-Z0-9._%+\-]+@[a-zA-Z0-9.\-]+\.[a-zA-Z]{2,}`)
)

const defaultFetchUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"

func extractMetaSummary(rawHTML string) (metaTitle string, metaDesc string) {
	for _, tag := range metaTagRegex.FindAllString(rawHTML, 80) {
		pm := attrPropRegex.FindStringSubmatch(tag)
		cm := attrContRegex.FindStringSubmatch(tag)
		if len(pm) < 2 || len(cm) < 2 {
			continue
		}
		prop := strings.ToLower(strings.TrimSpace(pm[1]))
		val := strings.TrimSpace(html.UnescapeString(cm[1]))
		if val == "" {
			continue
		}
		switch prop {
		case "og:title", "twitter:title":
			if metaTitle == "" {
				metaTitle = val
			}
		case "og:description", "twitter:description", "description":
			if len(val) > len(metaDesc) {
				metaDesc = val
			}
		}
	}
	return metaTitle, metaDesc
}

// isPrivateOrLoopbackIP returns true if ip is loopback, private, link-local, CGNAT, benchmark, multicast, broadcast, or unspecified.
func isPrivateOrLoopbackIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return true
	}
	if ip.Equal(net.IPv4bcast) {
		return true
	}
	if ip4 := ip.To4(); ip4 != nil {
		// 0.0.0.0/8 ("this network", RFC 1122)
		if ip4[0] == 0 {
			return true
		}
		// 100.64.0.0/10 (Shared Address Space / CGNAT, RFC 6598)
		if ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127 {
			return true
		}
		// 198.18.0.0/15 (Benchmarking, RFC 2544)
		if ip4[0] == 198 && (ip4[1] == 18 || ip4[1] == 19) {
			return true
		}
		// 192.0.0.0/24 (IETF Protocol Assignments)
		if ip4[0] == 192 && ip4[1] == 0 && ip4[2] == 0 {
			return true
		}
	} else if len(ip) == net.IPv6len {
		// fc00::/7 (Unique Local Addresses, RFC 4193)
		if (ip[0] & 0xfe) == 0xfc {
			return true
		}
	}
	return false
}

// CheckHostSSRF resolves host and returns an error if any resolved IP is private/loopback/link-local.
func CheckHostSSRF(host string) error {
	h, _, err := net.SplitHostPort(host)
	if err != nil {
		h = host
	}
	h = strings.Trim(h, "[]")

	if ip := net.ParseIP(h); ip != nil {
		if isPrivateOrLoopbackIP(ip) {
			return fmt.Errorf("access to private/loopback/link-local IP %s is blocked", ip.String())
		}
		return nil
	}

	ips, err := net.LookupIP(h)
	if err != nil {
		return fmt.Errorf("failed to resolve host %s: %w", h, err)
	}
	if len(ips) == 0 {
		return fmt.Errorf("no IP address found for host %s", h)
	}
	for _, ip := range ips {
		if isPrivateOrLoopbackIP(ip) {
			return fmt.Errorf("access to private/loopback/link-local IP %s for host %s is blocked", ip.String(), h)
		}
	}
	return nil
}

// WebFetch fetches the content of rawURL with SSRF protection, 8s timeout, up to 5 redirects, and 256KB body limit.
func WebFetch(ctx context.Context, rawURL string) (string, error) {
	parsedURL, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return "", fmt.Errorf("invalid URL: %w", err)
	}
	if parsedURL.Scheme != "http" && parsedURL.Scheme != "https" {
		return "", fmt.Errorf("unsupported protocol %q, only http and https are allowed", parsedURL.Scheme)
	}

	if err := CheckHostSSRF(parsedURL.Host); err != nil {
		return "", err
	}

	dialer := &net.Dialer{
		Timeout: 5 * time.Second,
	}

	transport := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if err := CheckHostSSRF(addr); err != nil {
				return nil, err
			}
			return dialer.DialContext(ctx, network, addr)
		},
	}

	client := &http.Client{
		Transport: transport,
		Timeout:   8 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return fmt.Errorf("stopped after 5 redirects")
			}
			if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
				return fmt.Errorf("unsupported redirect protocol %q", req.URL.Scheme)
			}
			return CheckHostSSRF(req.URL.Host)
		},
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsedURL.String(), nil)
	if err != nil {
		return "", fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("User-Agent", defaultFetchUserAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,text/plain;q=0.9,*/*;q=0.8")
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")

	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("web fetch failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		return "", fmt.Errorf("web fetch returned HTTP %d %s", resp.StatusCode, resp.Status)
	}

	limitedReader := io.LimitReader(resp.Body, 256*1024)
	bodyBytes, err := io.ReadAll(limitedReader)
	if err != nil {
		return "", fmt.Errorf("failed to read response: %w", err)
	}

	rawHTML := string(bodyBytes)
	title := ""
	if m := titleRegex.FindStringSubmatch(rawHTML); len(m) > 1 {
		title = strings.TrimSpace(html.UnescapeString(m[1]))
	}
	metaTitle, metaDesc := extractMetaSummary(rawHTML)
	if title == "" {
		title = metaTitle
	}

	clean := cleanHTML(rawHTML, 3000)
	if metaDesc != "" && !strings.Contains(clean, metaDesc) {
		clean = metaDesc + "\n\n" + clean
	}

	finalURL := resp.Request.URL.String()
	contacts, atsLinks := extractPublicContactsAndATS(rawHTML)
	var sb strings.Builder
	if title != "" {
		sb.WriteString(fmt.Sprintf("Title: %s\n", title))
	}
	sb.WriteString(fmt.Sprintf("URL: %s\n\nContent:\n%s", finalURL, clean))
	if len(contacts) > 0 {
		sb.WriteString("\n\nPublic Contacts Found: " + strings.Join(contacts, ", "))
	}
	if len(atsLinks) > 0 {
		sb.WriteString("\nHiring / ATS Links Found: " + strings.Join(atsLinks, ", "))
	}

	return WrapUntrustedWeb(sb.String()), nil
}

func extractPublicContactsAndATS(rawHTML string) (emails []string, atsLinks []string) {
	seenEmail := map[string]bool{}
	for _, em := range emailRegex.FindAllString(rawHTML, 30) {
		low := strings.ToLower(strings.TrimSpace(em))
		if seenEmail[low] || strings.Contains(low, "noreply") || strings.Contains(low, "no-reply") ||
			strings.HasSuffix(low, ".png") || strings.HasSuffix(low, ".jpg") || strings.HasSuffix(low, ".svg") ||
			strings.HasSuffix(low, "@example.com") || strings.HasSuffix(low, "@sentry.io") {
			continue
		}
		seenEmail[low] = true
		emails = append(emails, low)
		if len(emails) >= 6 {
			break
		}
	}

	seenATS := map[string]bool{}
	for _, m := range hrefRegex.FindAllStringSubmatch(rawHTML, -1) {
		if len(m) < 2 {
			continue
		}
		href := strings.TrimSpace(m[1])
		low := strings.ToLower(href)
		if !strings.HasPrefix(low, "http://") && !strings.HasPrefix(low, "https://") {
			continue
		}
		isATS := strings.Contains(low, "greenhouse.io") || strings.Contains(low, "lever.co") ||
			strings.Contains(low, "ashbyhq.com") || strings.Contains(low, "wellfound.com") ||
			strings.Contains(low, "workatastartup.com") || strings.Contains(low, "jobs.workable.com") ||
			strings.Contains(low, "breezy.hr") || strings.Contains(low, "smartrecruiters.com")
		if isATS && !seenATS[href] {
			seenATS[href] = true
			atsLinks = append(atsLinks, href)
			if len(atsLinks) >= 5 {
				break
			}
		}
	}
	return emails, atsLinks
}

func subPagePriorityScore(path string) int {
	low := strings.ToLower(path)
	switch {
	case strings.Contains(low, "career") || strings.Contains(low, "/jobs") || strings.Contains(low, "hiring") || strings.Contains(low, "intern"):
		return 100
	case strings.Contains(low, "/team") || strings.Contains(low, "founder") || strings.Contains(low, "leadership") || strings.Contains(low, "people"):
		return 85
	case strings.Contains(low, "/about") || strings.Contains(low, "company"):
		return 65
	case strings.Contains(low, "contact"):
		return 55
	case strings.Contains(low, "privacy") || strings.Contains(low, "terms") || strings.Contains(low, "cookie") || strings.Contains(low, "login") || strings.Contains(low, "signup") || strings.Contains(low, "legal"):
		return -20
	default:
		return 10
	}
}

// extractSubPageLinks finds internal links within a page's HTML relative to its base URL,
// prioritizing careers, jobs, team, about, and contact pages for research & recruiting discovery.
func extractSubPageLinks(rawHTML string, baseURL *url.URL, seen map[string]bool, maxLinks int) []string {
	type scoredLink struct {
		url   string
		score int
		order int
	}
	var candidates []scoredLink
	matches := hrefRegex.FindAllStringSubmatch(rawHTML, -1)
	for idx, m := range matches {
		if len(m) < 2 {
			continue
		}
		href := strings.TrimSpace(m[1])
		if href == "" || strings.HasPrefix(href, "mailto:") || strings.HasPrefix(href, "tel:") || strings.HasPrefix(href, "javascript:") {
			continue
		}
		parsed, err := url.Parse(href)
		if err != nil {
			continue
		}
		resolved := baseURL.ResolveReference(parsed)
		if resolved.Host != baseURL.Host {
			continue
		}
		resolved.Fragment = ""
		resolved.RawQuery = ""
		key := resolved.String()
		if seen[key] {
			continue
		}
		seen[key] = true
		candidates = append(candidates, scoredLink{url: key, score: subPagePriorityScore(resolved.Path), order: idx})
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].score != candidates[j].score {
			return candidates[i].score > candidates[j].score
		}
		return candidates[i].order < candidates[j].order
	})
	var links []string
	for _, c := range candidates {
		if len(links) >= maxLinks {
			break
		}
		links = append(links, c.url)
	}
	return links
}

// cleanHTML strips scripts, styles, tags and collapses whitespace from raw HTML, returning clean text capped at capBytes.
func cleanHTML(rawHTML string, capBytes int) string {
	clean := scriptRegex.ReplaceAllString(rawHTML, " ")
	clean = styleRegex.ReplaceAllString(clean, " ")
	clean = tagRegex.ReplaceAllString(clean, " ")
	clean = html.UnescapeString(clean)
	clean = spaceRegex.ReplaceAllString(clean, " ")
	clean = strings.TrimSpace(clean)
	if len(clean) > capBytes {
		clean = clean[:capBytes] + "..."
	}
	return clean
}

// buildSSRFSafeClient returns an HTTP client with SSRF-safe dialer, timeout, and redirect policy.
func buildSSRFSafeClient(timeout time.Duration) *http.Client {
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if err := CheckHostSSRF(addr); err != nil {
				return nil, err
			}
			return dialer.DialContext(ctx, network, addr)
		},
	}
	return &http.Client{
		Transport: transport,
		Timeout:   timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return fmt.Errorf("stopped after 5 redirects")
			}
			if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
				return fmt.Errorf("unsupported redirect protocol %q", req.URL.Scheme)
			}
			return CheckHostSSRF(req.URL.Host)
		},
	}
}

// fetchRaw fetches a URL and returns raw body bytes, final URL, content-type, and error.
func fetchRaw(ctx context.Context, client *http.Client, rawURL string) ([]byte, string, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, "", "", fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("User-Agent", defaultFetchUserAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/pdf,text/plain;q=0.9,*/*;q=0.8")
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")

	resp, err := client.Do(req)
	if err != nil {
		return nil, "", "", fmt.Errorf("fetch failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		return nil, "", "", fmt.Errorf("HTTP %d %s", resp.StatusCode, resp.Status)
	}

	limitedReader := io.LimitReader(resp.Body, 512*1024) // 512KB cap
	body, err := io.ReadAll(limitedReader)
	if err != nil {
		return nil, "", "", fmt.Errorf("failed to read response: %w", err)
	}
	finalURL := resp.Request.URL.String()
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	return body, finalURL, ct, nil
}

// WebFetchMultiPage fetches a URL and optionally crawls up to extraPages same-domain sub-pages.
// If extraPages == 0, it behaves identically to WebFetch (single page).
// PDF links are detected and their text is extracted from raw bytes heuristically.
// All results are concatenated and wrapped as untrusted web content.
func WebFetchMultiPage(ctx context.Context, rawURL string, extraPages int) (string, error) {
	parsedURL, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return "", fmt.Errorf("invalid URL: %w", err)
	}
	if parsedURL.Scheme != "http" && parsedURL.Scheme != "https" {
		return "", fmt.Errorf("unsupported protocol %q, only http and https are allowed", parsedURL.Scheme)
	}
	if err := CheckHostSSRF(parsedURL.Host); err != nil {
		return "", err
	}

	client := buildSSRFSafeClient(10 * time.Second)
	seen := map[string]bool{parsedURL.String(): true}

	type pageResult struct {
		url     string
		title   string
		content string
	}

	var pages []pageResult
	var subLinks []string

	// Fetch the main page
	body, finalURL, ct, err := fetchRaw(ctx, client, parsedURL.String())
	if err != nil {
		return "", err
	}

	rawHTML := string(body)
	isPDF := strings.Contains(ct, "pdf") || strings.HasSuffix(strings.ToLower(parsedURL.Path), ".pdf")

	if isPDF {
		// Heuristic plain-text extraction from PDF binary (readable ASCII sections only)
		pdfText := extractPDFText(body, 3000)
		pages = append(pages, pageResult{url: finalURL, title: "PDF Document", content: pdfText})
	} else {
		title := ""
		if m := titleRegex.FindStringSubmatch(rawHTML); len(m) > 1 {
			title = strings.TrimSpace(html.UnescapeString(m[1]))
		}
		metaTitle, metaDesc := extractMetaSummary(rawHTML)
		if title == "" {
			title = metaTitle
		}
		content := cleanHTML(rawHTML, 2500)
		if metaDesc != "" && !strings.Contains(content, metaDesc) {
			content = metaDesc + "\n\n" + content
		}
		pages = append(pages, pageResult{url: finalURL, title: title, content: content})

		// Collect sub-page links for crawling
		if extraPages > 0 {
			subLinks = extractSubPageLinks(rawHTML, parsedURL, seen, extraPages*2)
		}
	}

	// Crawl sub-pages concurrently (up to extraPages, bounded concurrency 3)
	if len(subLinks) > 0 && extraPages > 0 {
		candidateLinks := subLinks
		if len(candidateLinks) > extraPages {
			candidateLinks = candidateLinks[:extraPages]
		}
		results := make([]*pageResult, len(candidateLinks))
		var wg sync.WaitGroup
		sem := make(chan struct{}, 3)

		for idx, link := range candidateLinks {
			subParsed, err := url.Parse(link)
			if err != nil || CheckHostSSRF(subParsed.Host) != nil {
				continue
			}
			wg.Add(1)
			go func(i int, targetURL string, pURL *url.URL) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()

				subBody, subFinalURL, subCT, err := fetchRaw(ctx, client, targetURL)
				if err != nil {
					return
				}
				if strings.Contains(subCT, "pdf") || strings.HasSuffix(strings.ToLower(pURL.Path), ".pdf") {
					pdfText := extractPDFText(subBody, 2000)
					results[i] = &pageResult{url: subFinalURL, title: "PDF Document", content: pdfText}
				} else {
					subHTML := string(subBody)
					subTitle := ""
					if m := titleRegex.FindStringSubmatch(subHTML); len(m) > 1 {
						subTitle = strings.TrimSpace(html.UnescapeString(m[1]))
					}
					results[i] = &pageResult{url: subFinalURL, title: subTitle, content: cleanHTML(subHTML, 2000)}
				}
			}(idx, link, subParsed)
		}
		wg.Wait()
		for _, res := range results {
			if res != nil {
				pages = append(pages, *res)
			}
		}
	}

	// Assemble final output
	var sb strings.Builder
	for i, p := range pages {
		if i > 0 {
			sb.WriteString("\n\n---\n\n")
		}
		if p.title != "" {
			sb.WriteString(fmt.Sprintf("Title: %s\n", p.title))
		}
		sb.WriteString(fmt.Sprintf("URL: %s\n\nContent:\n%s", p.url, p.content))
	}

	return WrapUntrustedWeb(sb.String()), nil
}

// extractPDFText extracts plain-text from PDF bytes supporting both FlateDecode streams and ASCII fallback.
func extractPDFText(data []byte, capChars int) string {
	if len(data) == 0 {
		return ""
	}

	var sb strings.Builder
	streamStartTag := []byte("stream")
	streamEndTag := []byte("endstream")

	pos := 0
	for {
		startIdx := bytes.Index(data[pos:], streamStartTag)
		if startIdx == -1 {
			break
		}
		streamDataStart := pos + startIdx + len(streamStartTag)
		if streamDataStart < len(data) && data[streamDataStart] == '\r' {
			streamDataStart++
		}
		if streamDataStart < len(data) && data[streamDataStart] == '\n' {
			streamDataStart++
		}

		endIdx := bytes.Index(data[streamDataStart:], streamEndTag)
		if endIdx == -1 {
			break
		}
		streamDataEnd := streamDataStart + endIdx
		rawStream := data[streamDataStart:streamDataEnd]
		if len(rawStream) > 0 && rawStream[len(rawStream)-1] == '\n' {
			rawStream = rawStream[:len(rawStream)-1]
			if len(rawStream) > 0 && rawStream[len(rawStream)-1] == '\r' {
				rawStream = rawStream[:len(rawStream)-1]
			}
		}

		dictStart := pos + startIdx - 500
		if dictStart < 0 {
			dictStart = 0
		}
		dictSlice := data[dictStart : pos+startIdx]
		if lastOpen := bytes.LastIndex(dictSlice, []byte("<<")); lastOpen != -1 {
			dictSlice = dictSlice[lastOpen:]
		}

		// Skip font streams (Type1, TrueType, CIDFont), font descriptors, and images
		if bytes.Contains(dictSlice, []byte("/FontFile")) ||
			bytes.Contains(dictSlice, []byte("/FontDescriptor")) ||
			bytes.Contains(dictSlice, []byte("/CIDFontType")) ||
			bytes.Contains(dictSlice, []byte("/Type1C")) ||
			bytes.Contains(dictSlice, []byte("/Type /Font")) ||
			bytes.Contains(dictSlice, []byte("/Type/Font")) ||
			bytes.Contains(dictSlice, []byte("/Subtype /Image")) ||
			bytes.Contains(dictSlice, []byte("/Subtype/Image")) ||
			bytes.Contains(dictSlice, []byte("/Subtype /CIDFontType0C")) ||
			bytes.Contains(dictSlice, []byte("/Length1")) ||
			bytes.Contains(dictSlice, []byte("/Length2")) ||
			bytes.Contains(dictSlice, []byte("/Length3")) {
			pos = streamDataEnd + len(streamEndTag)
			continue
		}

		isFlate := bytes.Contains(dictSlice, []byte("FlateDecode"))

		var decompressed []byte
		if isFlate {
			zr, err := zlib.NewReader(bytes.NewReader(rawStream))
			if err == nil {
				decompressed, _ = io.ReadAll(zr)
				_ = zr.Close()
			}
		}
		if len(decompressed) == 0 {
			decompressed = rawStream
		}

		if len(decompressed) > 0 {
			hasTextOp := bytes.Contains(decompressed, []byte("BT")) ||
				bytes.Contains(decompressed, []byte("Tj")) ||
				bytes.Contains(decompressed, []byte("TJ"))
			if hasTextOp {
				extractPDFOperators(decompressed, &sb, capChars)
			}
		}

		if sb.Len() >= capChars {
			break
		}
		pos = streamDataEnd + len(streamEndTag)
	}

	if sb.Len() == 0 {
		// Fallback to ASCII scan
		run := strings.Builder{}
		for _, b := range data {
			if b >= 32 && b < 127 {
				run.WriteByte(b)
			} else {
				if run.Len() > 4 {
					sb.WriteString(run.String())
					sb.WriteByte(' ')
				}
				run.Reset()
			}
			if sb.Len() >= capChars {
				break
			}
		}
	}

	result := spaceRegex.ReplaceAllString(sb.String(), " ")
	result = strings.TrimSpace(result)
	if result == "" {
		result = "[PDF detected but text could not be extracted. The document may be image-based or encrypted.]"
	}
	return result
}

func extractPDFOperators(data []byte, sb *strings.Builder, maxChars int) {
	hasBT := bytes.Contains(data, []byte("BT")) && bytes.Contains(data, []byte("ET"))
	inBT := !hasBT
	inParen := false
	escaped := false
	var current strings.Builder

	for i := 0; i < len(data); i++ {
		b := data[i]
		if !inParen {
			if hasBT {
				if b == 'B' && i+1 < len(data) && data[i+1] == 'T' && (i == 0 || isDelimiter(data[i-1])) && (i+2 == len(data) || isDelimiter(data[i+2])) {
					inBT = true
					i++
					continue
				}
				if b == 'E' && i+1 < len(data) && data[i+1] == 'T' && (i == 0 || isDelimiter(data[i-1])) && (i+2 == len(data) || isDelimiter(data[i+2])) {
					inBT = false
					i++
					continue
				}
			}
			if !inBT {
				continue
			}
			if b == '(' {
				inParen = true
				escaped = false
				current.Reset()
				continue
			}
		}

		if inParen {
			if escaped {
				current.WriteByte(b)
				escaped = false
			} else if b == '\\' {
				escaped = true
			} else if b == ')' {
				inParen = false
				txt := strings.TrimSpace(current.String())
				if txt != "" && isReasonableWebPDFText(txt) {
					sb.WriteString(txt)
					sb.WriteByte(' ')
				}
				current.Reset()
				if sb.Len() >= maxChars {
					return
				}
			} else {
				if b >= 32 && b < 127 {
					current.WriteByte(b)
				}
			}
		}
	}
}

func isDelimiter(b byte) bool {
	return b == ' ' || b == '\t' || b == '\r' || b == '\n' || b == '(' || b == ')' || b == '[' || b == ']' || b == '<' || b == '>' || b == '/' || b == '%'
}

func isReasonableWebPDFText(s string) bool {
	if len(s) == 0 {
		return false
	}
	printable := 0
	lettersOrDigits := 0
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			lettersOrDigits++
		}
		if r >= 32 && r <= 126 {
			printable++
		}
	}
	if len(s) > 4 && lettersOrDigits == 0 {
		return false
	}
	return float64(printable)/float64(len(s)) >= 0.70
}
