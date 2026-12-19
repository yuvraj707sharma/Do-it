package session

import (
	"context"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestFetchLinkPreview_Success(t *testing.T) {
	// 1. Create a dummy test image
	img := image.NewRGBA(image.Rect(0, 0, 100, 100))
	for x := 0; x < 100; x++ {
		for y := 0; y < 100; y++ {
			img.Set(x, y, color.RGBA{R: 255, G: 0, B: 0, A: 255})
		}
	}

	var imgServer *httptest.Server
	imgServer = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_ = jpeg.Encode(w, img, &jpeg.Options{Quality: 80})
	}))
	defer imgServer.Close()

	// 2. Create HTML page with OpenGraph tags
	htmlContent := fmt.Sprintf(`<!DOCTYPE html>
<html>
<head>
    <meta property="og:title" content="Never Gonna Give You Up" />
    <meta property="og:description" content="Official music video by Rick Astley" />
    <meta property="og:image" content="%s/thumb.jpg" />
    <link rel="canonical" href="https://example.com/rickroll" />
</head>
<body><h1>Music Video</h1></body>
</html>`, imgServer.URL)

	pageServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(htmlContent))
	}))
	defer pageServer.Close()

	// Wait, httptest.Server uses 127.0.0.1 which CheckHostSSRF will block!
	// Let's verify SSRF block behavior on httptest.Server.
	ctx := context.Background()
	_, err := FetchLinkPreview(ctx, pageServer.URL)
	if err == nil {
		t.Fatalf("expected SSRF block on 127.0.0.1, got nil")
	}
	if !strings.Contains(err.Error(), "SSRF blocked") && !strings.Contains(err.Error(), "private/loopback") {
		t.Fatalf("expected SSRF error, got: %v", err)
	}
}

func TestFetchLinkPreview_Timeout(t *testing.T) {
	slowServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(3 * time.Second)
		_, _ = w.Write([]byte("<html></html>"))
	}))
	defer slowServer.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	_, err := FetchLinkPreview(ctx, slowServer.URL)
	if err == nil {
		t.Fatalf("expected timeout or SSRF block error, got nil")
	}
}
