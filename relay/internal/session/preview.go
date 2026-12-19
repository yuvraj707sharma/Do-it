package session

import (
	"bytes"
	"context"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"duit.company/relay/internal/tools"
)

var (
	ogTitleRegex1   = regexp.MustCompile(`(?i)<meta\s+[^>]*property=["'](?:og:title)["'][^>]*content=["']([^"']*)["']`)
	ogTitleRegex2   = regexp.MustCompile(`(?i)<meta\s+[^>]*content=["']([^"']*)["'][^>]*property=["'](?:og:title)["']`)
	ogDescRegex1    = regexp.MustCompile(`(?i)<meta\s+[^>]*property=["'](?:og:description)["'][^>]*content=["']([^"']*)["']`)
	ogDescRegex2    = regexp.MustCompile(`(?i)<meta\s+[^>]*content=["']([^"']*)["'][^>]*property=["'](?:og:description)["']`)
	metaDescRegex1  = regexp.MustCompile(`(?i)<meta\s+[^>]*name=["']description["'][^>]*content=["']([^"']*)["']`)
	metaDescRegex2  = regexp.MustCompile(`(?i)<meta\s+[^>]*content=["']([^"']*)["'][^>]*name=["']description["']`)
	ogImageRegex1   = regexp.MustCompile(`(?i)<meta\s+[^>]*property=["'](?:og:image|og:image:url)["'][^>]*content=["']([^"']*)["']`)
	ogImageRegex2   = regexp.MustCompile(`(?i)<meta\s+[^>]*content=["']([^"']*)["'][^>]*property=["'](?:og:image|og:image:url)["']`)
	canonicalRegex1 = regexp.MustCompile(`(?i)<link\s+[^>]*rel=["']canonical["'][^>]*href=["']([^"']*)["']`)
	canonicalRegex2 = regexp.MustCompile(`(?i)<link\s+[^>]*href=["']([^"']*)["'][^>]*rel=["']canonical["']`)
	ogURLRegex1     = regexp.MustCompile(`(?i)<meta\s+[^>]*property=["'](?:og:url)["'][^>]*content=["']([^"']*)["']`)
	ogURLRegex2     = regexp.MustCompile(`(?i)<meta\s+[^>]*content=["']([^"']*)["'][^>]*property=["'](?:og:url)["']`)
	pageTitleRegex  = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
)

// LinkPreview holds extracted OpenGraph metadata for native WhatsApp link cards.
type LinkPreview struct {
	Title        string
	Description  string
	CanonicalURL string
	MatchedText  string
	Thumbnail    []byte
}

const (
	previewCacheMaxEntries = 64
	previewCacheTTL        = 10 * time.Minute
)

type previewCacheEntry struct {
	preview   *LinkPreview
	expiresAt time.Time
}

var (
	sharedPreviewOnce   sync.Once
	sharedPreviewClient *http.Client

	previewCacheMu sync.RWMutex
	previewCache   = make(map[string]previewCacheEntry)
)

func getSharedPreviewClient() *http.Client {
	sharedPreviewOnce.Do(func() {
		dialer := &net.Dialer{
			Timeout: 2500 * time.Millisecond,
		}
		transport := &http.Transport{
			MaxIdleConns:        16,
			MaxIdleConnsPerHost: 4,
			IdleConnTimeout:     60 * time.Second,
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				if err := tools.CheckHostSSRF(addr); err != nil {
					return nil, err
				}
				return dialer.DialContext(ctx, network, addr)
			},
		}
		sharedPreviewClient = &http.Client{
			Transport: transport,
			Timeout:   2500 * time.Millisecond,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 5 {
					return fmt.Errorf("stopped after 5 redirects")
				}
				if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
					return fmt.Errorf("unsupported redirect protocol %q", req.URL.Scheme)
				}
				return tools.CheckHostSSRF(req.URL.Host)
			},
		}
	})
	return sharedPreviewClient
}

// newSSRFSafeHTTPClient returns the shared pooled SSRF-safe HTTP client.
func newSSRFSafeHTTPClient(timeout time.Duration) *http.Client {
	return getSharedPreviewClient()
}

// ShouldSkipLinkPreview returns true for DUIT OAuth links and private/authenticated Workspace or connector URLs
// where OpenGraph fetching only wastes latency or triggers login redirects.
func ShouldSkipLinkPreview(rawURL, baseURL string) bool {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return true
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return true
	}
	host := strings.ToLower(u.Hostname())
	path := strings.ToLower(u.Path)

	if strings.HasPrefix(path, "/auth/") {
		return true
	}
	if base := strings.TrimSpace(baseURL); base != "" {
		if bu, err := url.Parse(base); err == nil && strings.EqualFold(bu.Hostname(), host) && strings.HasPrefix(path, "/auth/") {
			return true
		}
	}

	switch host {
	case "docs.google.com", "sheets.google.com", "slides.google.com", "drive.google.com",
		"forms.google.com", "calendar.google.com", "mail.google.com", "script.google.com",
		"contacts.google.com", "tasks.google.com", "accounts.google.com",
		"github.com", "notion.so", "www.notion.so", "app.slack.com", "slack.com":
		return true
	}
	if (host == "www.linkedin.com" || host == "linkedin.com") && strings.HasPrefix(path, "/feed/update/") {
		return true
	}
	return false
}

func getCachedLinkPreview(rawURL string) (*LinkPreview, bool) {
	now := time.Now()
	previewCacheMu.RLock()
	entry, ok := previewCache[rawURL]
	previewCacheMu.RUnlock()
	if !ok || now.After(entry.expiresAt) || entry.preview == nil {
		return nil, false
	}
	cp := *entry.preview
	return &cp, true
}

func storeCachedLinkPreview(rawURL string, p *LinkPreview) {
	if p == nil {
		return
	}
	now := time.Now()
	cp := *p
	previewCacheMu.Lock()
	if len(previewCache) >= previewCacheMaxEntries {
		for k, v := range previewCache {
			if now.After(v.expiresAt) {
				delete(previewCache, k)
			}
		}
		if len(previewCache) >= previewCacheMaxEntries {
			for k := range previewCache {
				delete(previewCache, k)
				if len(previewCache) < previewCacheMaxEntries {
					break
				}
			}
		}
	}
	previewCache[rawURL] = previewCacheEntry{
		preview:   &cp,
		expiresAt: now.Add(previewCacheTTL),
	}
	previewCacheMu.Unlock()
}

func readHTMLHead(r io.Reader, maxBytes int64) ([]byte, error) {
	limited := io.LimitReader(r, maxBytes)
	var buf bytes.Buffer
	chunk := make([]byte, 4096)
	for {
		n, err := limited.Read(chunk)
		if n > 0 {
			buf.Write(chunk[:n])
			lower := bytes.ToLower(buf.Bytes())
			if idx := bytes.Index(lower, []byte("</head>")); idx != -1 {
				return buf.Bytes()[:idx+len("</head>")], nil
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			if buf.Len() > 0 {
				return buf.Bytes(), nil
			}
			return nil, err
		}
	}
	return buf.Bytes(), nil
}

// FetchLinkPreview fetches OpenGraph metadata from rawURL with SSRF protection,
// pooled HTTP transport, 2.5s maximum timeout, 256KB HTML cap (stopping at </head>), and up to 300KB JPEG thumbnail.
func FetchLinkPreview(parentCtx context.Context, rawURL string) (*LinkPreview, error) {
	trimmedURL := strings.TrimSpace(rawURL)
	if cached, ok := getCachedLinkPreview(trimmedURL); ok {
		return cached, nil
	}

	ctx, cancel := context.WithTimeout(parentCtx, 2500*time.Millisecond)
	defer cancel()

	parsedURL, err := url.Parse(trimmedURL)
	if err != nil {
		return nil, fmt.Errorf("invalid URL: %w", err)
	}
	if parsedURL.Scheme != "http" && parsedURL.Scheme != "https" {
		return nil, fmt.Errorf("unsupported protocol %q", parsedURL.Scheme)
	}

	if err := tools.CheckHostSSRF(parsedURL.Host); err != nil {
		return nil, fmt.Errorf("SSRF blocked: %w", err)
	}

	client := getSharedPreviewClient()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsedURL.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "WhatsApp/2.23.24.82 A (Do-it LinkPreview; +https://github.com/yuvraj707sharma/Do-it)")
	req.Header.Set("Accept", "text/html,application/xhtml+xml,text/plain;q=0.9,*/*;q=0.8")

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	bodyBytes, err := readHTMLHead(resp.Body, 256*1024)
	if err != nil {
		return nil, err
	}

	rawHTML := string(bodyBytes)

	// 1. Extract Title: og:title -> <title>
	title := ""
	if m := ogTitleRegex1.FindStringSubmatch(rawHTML); len(m) > 1 && strings.TrimSpace(m[1]) != "" {
		title = strings.TrimSpace(html.UnescapeString(m[1]))
	} else if m := ogTitleRegex2.FindStringSubmatch(rawHTML); len(m) > 1 && strings.TrimSpace(m[1]) != "" {
		title = strings.TrimSpace(html.UnescapeString(m[1]))
	} else if m := pageTitleRegex.FindStringSubmatch(rawHTML); len(m) > 1 {
		title = strings.TrimSpace(html.UnescapeString(m[1]))
	}

	// 2. Extract Description: og:description -> meta name="description"
	desc := ""
	if m := ogDescRegex1.FindStringSubmatch(rawHTML); len(m) > 1 && strings.TrimSpace(m[1]) != "" {
		desc = strings.TrimSpace(html.UnescapeString(m[1]))
	} else if m := ogDescRegex2.FindStringSubmatch(rawHTML); len(m) > 1 && strings.TrimSpace(m[1]) != "" {
		desc = strings.TrimSpace(html.UnescapeString(m[1]))
	} else if m := metaDescRegex1.FindStringSubmatch(rawHTML); len(m) > 1 && strings.TrimSpace(m[1]) != "" {
		desc = strings.TrimSpace(html.UnescapeString(m[1]))
	} else if m := metaDescRegex2.FindStringSubmatch(rawHTML); len(m) > 1 && strings.TrimSpace(m[1]) != "" {
		desc = strings.TrimSpace(html.UnescapeString(m[1]))
	}

	// 3. Extract Canonical URL: <link rel="canonical"> -> og:url -> parsedURL
	canonicalURL := parsedURL.String()
	if m := canonicalRegex1.FindStringSubmatch(rawHTML); len(m) > 1 && strings.TrimSpace(m[1]) != "" {
		canonicalURL = strings.TrimSpace(m[1])
	} else if m := canonicalRegex2.FindStringSubmatch(rawHTML); len(m) > 1 && strings.TrimSpace(m[1]) != "" {
		canonicalURL = strings.TrimSpace(m[1])
	} else if m := ogURLRegex1.FindStringSubmatch(rawHTML); len(m) > 1 && strings.TrimSpace(m[1]) != "" {
		canonicalURL = strings.TrimSpace(m[1])
	} else if m := ogURLRegex2.FindStringSubmatch(rawHTML); len(m) > 1 && strings.TrimSpace(m[1]) != "" {
		canonicalURL = strings.TrimSpace(m[1])
	}

	// 4. Extract og:image
	imageURLStr := ""
	if m := ogImageRegex1.FindStringSubmatch(rawHTML); len(m) > 1 && strings.TrimSpace(m[1]) != "" {
		imageURLStr = strings.TrimSpace(m[1])
	} else if m := ogImageRegex2.FindStringSubmatch(rawHTML); len(m) > 1 && strings.TrimSpace(m[1]) != "" {
		imageURLStr = strings.TrimSpace(m[1])
	}

	var thumbBytes []byte
	if imageURLStr != "" {
		imgURL, imgErr := url.Parse(imageURLStr)
		if imgErr == nil {
			resolvedImgURL := parsedURL.ResolveReference(imgURL)
			if (resolvedImgURL.Scheme == "http" || resolvedImgURL.Scheme == "https") && tools.CheckHostSSRF(resolvedImgURL.Host) == nil {
				imgReq, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, resolvedImgURL.String(), nil)
				if reqErr == nil {
					imgReq.Header.Set("User-Agent", "WhatsApp/2.23.24.82 A")
					imgResp, doErr := client.Do(imgReq)
					if doErr == nil && imgResp != nil {
						if imgResp.StatusCode == http.StatusOK {
							rawImgBytes, readErr := io.ReadAll(io.LimitReader(imgResp.Body, 300*1024))
							if readErr == nil && len(rawImgBytes) > 0 {
								if downscaled, downErr := DownscaleImageInMemory(rawImgBytes, 300); downErr == nil {
									thumbBytes = downscaled
								}
							}
						}
						_ = imgResp.Body.Close()
					}
				}
			}
		}
	}

	// Clean up lengths
	if len(title) > 200 {
		title = title[:197] + "..."
	}
	if len(desc) > 300 {
		desc = desc[:297] + "..."
	}

	if title == "" && desc == "" && len(thumbBytes) == 0 {
		return nil, fmt.Errorf("no open graph metadata found")
	}

	result := &LinkPreview{
		Title:        title,
		Description:  desc,
		CanonicalURL: canonicalURL,
		MatchedText:  rawURL,
		Thumbnail:    thumbBytes,
	}
	storeCachedLinkPreview(trimmedURL, result)
	return result, nil
}
