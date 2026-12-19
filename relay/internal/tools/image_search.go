package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	MaxImageDownloadBytes = 10 * 1024 * 1024
)

var ddgVQDRegex = regexp.MustCompile(`vqd=['"]?([0-9a-zA-Z_-]+)['"]?`)

// ImageSearchResult represents a verified downloadable image result from web search.
type ImageSearchResult struct {
	Title     string `json:"title"`
	ImageURL  string `json:"image_url"`
	SourceURL string `json:"source_url,omitempty"`
	MimeType  string `json:"mime_type,omitempty"`
	Width     int    `json:"width,omitempty"`
	Height    int    `json:"height,omitempty"`
}

// ImageSearchService searches public web/Wikimedia endpoints for real, downloadable images.
// Read-only, SSRF-protected, zero required API keys, and zero AI image generation.
type ImageSearchService struct {
	client           *http.Client
	ddgBaseURL       string
	commonsBaseURL   string
	wikipediaBaseURL string
	allowLocalTest   bool
}

// NewImageSearchService creates a new server-side image search service.
func NewImageSearchService(client *http.Client) *ImageSearchService {
	return &ImageSearchService{
		client:           client,
		ddgBaseURL:       "https://duckduckgo.com",
		commonsBaseURL:   "https://commons.wikimedia.org",
		wikipediaBaseURL: "https://en.wikipedia.org",
	}
}

// SetTestOverrides redirects provider base URLs to a mock server in unit tests.
func (s *ImageSearchService) SetTestOverrides(client *http.Client, baseURL string) {
	trimmed := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if client != nil {
		s.client = client
	}
	if trimmed != "" {
		s.ddgBaseURL = trimmed
		s.commonsBaseURL = trimmed
		s.wikipediaBaseURL = trimmed
		s.allowLocalTest = true
	}
}

// DownloadImageSSRFSafe downloads an image over public HTTP/HTTPS with strict SSRF checks,
// verifying MIME type and size (max 10 MB).
func DownloadImageSSRFSafe(ctx context.Context, rawURL string) ([]byte, string, error) {
	client := buildSSRFSafeClient(8 * time.Second)
	return downloadImageWithClient(ctx, client, rawURL, false)
}

func downloadImageWithClient(ctx context.Context, client *http.Client, rawURL string, skipSSRF bool) ([]byte, string, error) {
	parsedURL, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return nil, "", fmt.Errorf("invalid image URL: %w", err)
	}
	if parsedURL.Scheme != "http" && parsedURL.Scheme != "https" {
		return nil, "", fmt.Errorf("unsupported image URL scheme %q", parsedURL.Scheme)
	}
	if !skipSSRF {
		if err := CheckHostSSRF(parsedURL.Host); err != nil {
			return nil, "", err
		}
	}
	if client == nil {
		client = buildSSRFSafeClient(8 * time.Second)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsedURL.String(), nil)
	if err != nil {
		return nil, "", fmt.Errorf("failed creating image request: %w", err)
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; Do-it-Agent/1.0; +https://github.com/yuvraj707sharma/Do-it)")
	req.Header.Set("Accept", "image/jpeg,image/png,image/webp,image/gif,image/*;q=0.8")

	resp, err := client.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("image download failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", fmt.Errorf("image URL returned HTTP %d", resp.StatusCode)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxImageDownloadBytes+1))
	if err != nil {
		return nil, "", fmt.Errorf("failed reading image body: %w", err)
	}
	if len(data) == 0 {
		return nil, "", fmt.Errorf("empty image body")
	}
	if len(data) > MaxImageDownloadBytes {
		return nil, "", fmt.Errorf("image exceeds 10 MB limit")
	}

	mimeType := strings.ToLower(strings.TrimSpace(http.DetectContentType(data)))
	switch mimeType {
	case "image/jpeg", "image/png", "image/gif":
		if _, _, decErr := image.DecodeConfig(bytes.NewReader(data)); decErr != nil {
			return nil, "", fmt.Errorf("invalid %s image header: %w", mimeType, decErr)
		}
		return data, mimeType, nil
	case "image/webp":
		if len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP" {
			return data, mimeType, nil
		}
		return nil, "", fmt.Errorf("invalid webp header")
	default:
		return nil, "", fmt.Errorf("URL did not return a raster image (detected %s)", mimeType)
	}
}

// Execute runs image search from tool parameters (`query`, optional `count`, optional `send_to_chat`).
func (s *ImageSearchService) Execute(ctx context.Context, params map[string]interface{}) (string, error) {
	query, _ := params["query"].(string)
	query = strings.TrimSpace(query)
	if query == "" {
		return "", fmt.Errorf("query parameter is required")
	}

	count := 3
	switch v := params["count"].(type) {
	case int:
		count = v
	case float64:
		count = int(v)
	}
	if count <= 0 {
		count = 3
	}
	if count > 5 {
		count = 5
	}

	sendToChat, _ := params["send_to_chat"].(bool)

	results, err := s.Search(ctx, query, count)
	if err != nil {
		return "", err
	}
	if len(results) == 0 {
		return "", fmt.Errorf("no downloadable images found for %q", query)
	}

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("Image search results for %q:\n", query))
	for i, res := range results {
		title := strings.TrimSpace(res.Title)
		if title == "" {
			title = query
		}
		sb.WriteString(fmt.Sprintf("%d. %s\n   Image URL: %s\n", i+1, title, res.ImageURL))
		if res.SourceURL != "" {
			sb.WriteString(fmt.Sprintf("   Source: %s\n", res.SourceURL))
		}
	}
	if sendToChat {
		sb.WriteString(fmt.Sprintf("\nVerified chat image ready: [IMAGE:%s]", results[0].ImageURL))
	}
	return WrapUntrustedWorkspace(strings.TrimSpace(sb.String())), nil
}

// Search queries web/Wikimedia endpoints and returns only verified downloadable raster images.
func (s *ImageSearchService) Search(ctx context.Context, query string, count int) ([]ImageSearchResult, error) {
	if count <= 0 {
		count = 3
	}
	if count > 5 {
		count = 5
	}

	httpClient := s.client
	if httpClient == nil || !s.allowLocalTest {
		httpClient = buildSSRFSafeClient(8 * time.Second)
	}

	seen := make(map[string]bool)
	var candidates []ImageSearchResult
	appendUnique := func(items []ImageSearchResult) {
		for _, item := range items {
			u := strings.TrimSpace(item.ImageURL)
			if u == "" || seen[u] {
				continue
			}
			lowerU := strings.ToLower(u)
			if strings.HasSuffix(lowerU, ".svg") || strings.Contains(lowerU, ".svg?") {
				continue
			}
			parsed, perr := url.Parse(u)
			if perr != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") {
				continue
			}
			seen[u] = true
			candidates = append(candidates, item)
		}
	}

	if ddgItems, _ := s.searchDuckDuckGo(ctx, httpClient, query); len(ddgItems) > 0 {
		appendUnique(ddgItems)
	}
	if len(candidates) < count+2 {
		if wpItems, _ := s.searchWikipedia(ctx, httpClient, query); len(wpItems) > 0 {
			appendUnique(wpItems)
		}
	}
	if len(candidates) < count+2 {
		if cmItems, _ := s.searchWikimediaCommons(ctx, httpClient, query); len(cmItems) > 0 {
			appendUnique(cmItems)
		}
	}

	if len(candidates) == 0 {
		return nil, fmt.Errorf("no image candidates found for %q", query)
	}

	// Verify up to count+4 candidates concurrently so dead hotlinks are filtered out.
	probeCount := len(candidates)
	if probeCount > count+4 {
		probeCount = count + 4
	}
	verified := make([]*ImageSearchResult, probeCount)
	var wg sync.WaitGroup
	sem := make(chan struct{}, 3)

	for i := 0; i < probeCount; i++ {
		wg.Add(1)
		go func(idx int, cand ImageSearchResult) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()

			probeCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
			defer cancel()
			_, mimeType, err := downloadImageWithClient(probeCtx, httpClient, cand.ImageURL, s.allowLocalTest)
			if err != nil {
				return
			}
			cand.MimeType = mimeType
			verified[idx] = &cand
		}(i, candidates[i])
	}
	wg.Wait()

	var out []ImageSearchResult
	for _, v := range verified {
		if v != nil {
			out = append(out, *v)
			if len(out) >= count {
				break
			}
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("candidate image URLs for %q could not be downloaded or failed verification", query)
	}
	return out, nil
}

func (s *ImageSearchService) searchDuckDuckGo(ctx context.Context, client *http.Client, query string) ([]ImageSearchResult, error) {
	base := s.ddgBaseURL
	if base == "" {
		base = "https://duckduckgo.com"
	}
	pageURL := fmt.Sprintf("%s/?q=%s&iax=images&ia=images", base, url.QueryEscape(query))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pageURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; Do-it-Agent/1.0; +https://github.com/yuvraj707sharma/Do-it)")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("ddg html HTTP %d", resp.StatusCode)
	}
	htmlBytes, err := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if err != nil {
		return nil, err
	}
	matches := ddgVQDRegex.FindSubmatch(htmlBytes)
	if len(matches) < 2 {
		return nil, fmt.Errorf("ddg vqd token not found")
	}
	vqd := string(matches[1])

	apiURL := fmt.Sprintf("%s/i.js?l=us-en&o=json&q=%s&vqd=%s&f=,,,&p=1", base, url.QueryEscape(query), url.QueryEscape(vqd))
	apiReq, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
	if err != nil {
		return nil, err
	}
	apiReq.Header.Set("User-Agent", "Mozilla/5.0 (compatible; Do-it-Agent/1.0; +https://github.com/yuvraj707sharma/Do-it)")
	apiReq.Header.Set("Accept", "application/json")
	apiReq.Header.Set("Referer", base+"/")
	apiResp, err := client.Do(apiReq)
	if err != nil {
		return nil, err
	}
	defer apiResp.Body.Close()
	if apiResp.StatusCode < 200 || apiResp.StatusCode >= 300 {
		return nil, fmt.Errorf("ddg i.js HTTP %d", apiResp.StatusCode)
	}

	var parsed struct {
		Results []struct {
			Title     string `json:"title"`
			Image     string `json:"image"`
			Thumbnail string `json:"thumbnail"`
			URL       string `json:"url"`
			Width     int    `json:"width"`
			Height    int    `json:"height"`
		} `json:"results"`
	}
	if err := json.NewDecoder(io.LimitReader(apiResp.Body, 512*1024)).Decode(&parsed); err != nil {
		return nil, err
	}
	var out []ImageSearchResult
	for _, r := range parsed.Results {
		imgURL := strings.TrimSpace(r.Image)
		if imgURL == "" {
			imgURL = strings.TrimSpace(r.Thumbnail)
		}
		if imgURL == "" {
			continue
		}
		out = append(out, ImageSearchResult{
			Title:     strings.TrimSpace(r.Title),
			ImageURL:  imgURL,
			SourceURL: strings.TrimSpace(r.URL),
			Width:     r.Width,
			Height:    r.Height,
		})
	}
	return out, nil
}

func (s *ImageSearchService) searchWikipedia(ctx context.Context, client *http.Client, query string) ([]ImageSearchResult, error) {
	base := s.wikipediaBaseURL
	if base == "" {
		base = "https://en.wikipedia.org"
	}
	reqURL := fmt.Sprintf("%s/w/api.php?action=query&generator=search&gsrsearch=%s&gsrlimit=6&prop=pageimages&piprop=thumbnail|original&pithumbsize=1024&format=json",
		base, url.QueryEscape(query))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Do-it-Agent/1.0 (+https://github.com/yuvraj707sharma/Do-it)")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("wikipedia HTTP %d", resp.StatusCode)
	}
	var parsed struct {
		Query struct {
			Pages map[string]struct {
				PageID    int    `json:"pageid"`
				Title     string `json:"title"`
				Thumbnail struct {
					Source string `json:"source"`
					Width  int    `json:"width"`
					Height int    `json:"height"`
				} `json:"thumbnail"`
				Original struct {
					Source string `json:"source"`
				} `json:"original"`
			} `json:"pages"`
		} `json:"query"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 512*1024)).Decode(&parsed); err != nil {
		return nil, err
	}
	var out []ImageSearchResult
	for _, p := range parsed.Query.Pages {
		imgURL := strings.TrimSpace(p.Thumbnail.Source)
		if imgURL == "" {
			imgURL = strings.TrimSpace(p.Original.Source)
		}
		if imgURL == "" {
			continue
		}
		out = append(out, ImageSearchResult{
			Title:     p.Title,
			ImageURL:  imgURL,
			SourceURL: fmt.Sprintf("https://en.wikipedia.org/?curid=%d", p.PageID),
			Width:     p.Thumbnail.Width,
			Height:    p.Thumbnail.Height,
		})
	}
	return out, nil
}

func (s *ImageSearchService) searchWikimediaCommons(ctx context.Context, client *http.Client, query string) ([]ImageSearchResult, error) {
	base := s.commonsBaseURL
	if base == "" {
		base = "https://commons.wikimedia.org"
	}
	reqURL := fmt.Sprintf("%s/w/api.php?action=query&generator=search&gsrnamespace=6&gsrsearch=%s&gsrlimit=8&prop=imageinfo&iiprop=url|mime|size&iiurlwidth=1024&format=json",
		base, url.QueryEscape(query))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Do-it-Agent/1.0 (+https://github.com/yuvraj707sharma/Do-it)")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("wikimedia commons HTTP %d", resp.StatusCode)
	}
	var parsed struct {
		Query struct {
			Pages map[string]struct {
				Title     string `json:"title"`
				ImageInfo []struct {
					URL            string `json:"url"`
					ThumbURL       string `json:"thumburl"`
					DescriptionURL string `json:"descriptionurl"`
					Mime           string `json:"mime"`
					Width          int    `json:"width"`
					Height         int    `json:"height"`
				} `json:"imageinfo"`
			} `json:"pages"`
		} `json:"query"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 512*1024)).Decode(&parsed); err != nil {
		return nil, err
	}
	var out []ImageSearchResult
	for _, p := range parsed.Query.Pages {
		if len(p.ImageInfo) == 0 {
			continue
		}
		info := p.ImageInfo[0]
		mime := strings.ToLower(info.Mime)
		if mime != "image/jpeg" && mime != "image/png" && mime != "image/webp" {
			continue
		}
		imgURL := strings.TrimSpace(info.ThumbURL)
		if imgURL == "" {
			imgURL = strings.TrimSpace(info.URL)
		}
		if imgURL == "" {
			continue
		}
		title := strings.TrimPrefix(p.Title, "File:")
		out = append(out, ImageSearchResult{
			Title:     title,
			ImageURL:  imgURL,
			SourceURL: strings.TrimSpace(info.DescriptionURL),
			MimeType:  mime,
			Width:     info.Width,
			Height:    info.Height,
		})
	}
	return out, nil
}
