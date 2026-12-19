package main

import (
	"fmt"
	"net/http"
	"strings"
)

const duitLogoBase64 = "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"

type AuthPageConfig struct {
	Title       string
	ServiceName string
	Description string
	BadgeText   string
	BotPhone    string
}

func renderAuthSuccessPage(w http.ResponseWriter, cfg AuthPageConfig) {
	cleanPhone := strings.TrimPrefix(strings.TrimSpace(cfg.BotPhone), "+")
	actionMarkup := `<p class="btn" style="cursor:default">Connected — return to DUIT app or WhatsApp</p>`
	if cleanPhone != "" {
		actionMarkup = fmt.Sprintf(`<a href="https://wa.me/%s" class="btn">
        <span>Return to WhatsApp</span>
        <svg width="18" height="18" fill="none" viewBox="0 0 24 24" stroke="currentColor" stroke-width="2.2">
          <path stroke-linecap="round" stroke-linejoin="round" d="M13 7l5 5m0 0l-5 5m5-5H6" />
        </svg>
      </a>`, cleanPhone)
	}

	html := fmt.Sprintf(`<!DOCTYPE html>
<html lang="en">
<head>
  <meta charset="UTF-8">
  <meta name="viewport" content="width=device-width, initial-scale=1.0">
  <title>DUIT — %s</title>
  <style>
    * {
      box-sizing: border-box;
      margin: 0;
      padding: 0;
    }
    body {
      font-family: -apple-system, BlinkMacSystemFont, 'Plus Jakarta Sans', 'Inter', 'Segoe UI', Roboto, sans-serif;
      background-color: #080c14;
      background-image: 
        radial-gradient(circle at 50%% 15%%, rgba(33, 202, 99, 0.15) 0%%, transparent 55%%),
        radial-gradient(circle at 85%% 85%%, rgba(14, 165, 233, 0.05) 0%%, transparent 40%%);
      color: #f1f5f9;
      min-height: 100vh;
      display: flex;
      flex-direction: column;
      align-items: center;
      justify-content: center;
      padding: 1.5rem;
      -webkit-font-smoothing: antialiased;
    }
    .container {
      width: 100%%;
      max-width: 410px;
      display: flex;
      flex-direction: column;
      align-items: center;
      gap: 1.75rem;
    }
    .logo-wrap {
      display: flex;
      align-items: center;
      justify-content: center;
    }
    .logo-img {
      height: 48px;
      width: auto;
      display: block;
      filter: drop-shadow(0 2px 10px rgba(0,0,0,0.5));
    }
    .card {
      width: 100%%;
      background: rgba(15, 23, 42, 0.72);
      backdrop-filter: blur(24px);
      -webkit-backdrop-filter: blur(24px);
      border: 1px solid rgba(255, 255, 255, 0.09);
      box-shadow: 0 24px 48px -12px rgba(0, 0, 0, 0.8), 0 0 0 1px rgba(255, 255, 255, 0.04);
      border-radius: 22px;
      padding: 2.5rem 1.75rem 2rem;
      text-align: center;
      position: relative;
      overflow: hidden;
    }
    .card::before {
      content: '';
      position: absolute;
      top: 0;
      left: 15%%;
      right: 15%%;
      height: 1px;
      background: linear-gradient(90deg, transparent, rgba(33, 202, 99, 0.7), transparent);
    }
    .icon-wrap {
      width: 68px;
      height: 68px;
      margin: 0 auto 1.35rem;
      border-radius: 50%%;
      background: rgba(33, 202, 99, 0.1);
      border: 1px solid rgba(33, 202, 99, 0.35);
      display: flex;
      align-items: center;
      justify-content: center;
      box-shadow: 0 0 28px rgba(33, 202, 99, 0.22);
    }
    .icon-svg {
      width: 34px;
      height: 34px;
      color: #21ca63;
    }
    .title {
      font-size: 1.45rem;
      font-weight: 700;
      letter-spacing: -0.025em;
      color: #ffffff;
      margin-bottom: 0.6rem;
    }
    .subtitle {
      font-size: 0.95rem;
      color: #94a3b8;
      line-height: 1.55;
      margin-bottom: 1.5rem;
    }
    .service-badge {
      display: inline-flex;
      align-items: center;
      gap: 0.5rem;
      background: rgba(255, 255, 255, 0.04);
      border: 1px solid rgba(255, 255, 255, 0.08);
      border-radius: 9999px;
      padding: 0.45rem 0.95rem;
      font-size: 0.8rem;
      font-weight: 500;
      color: #cbd5e1;
      margin-bottom: 1.65rem;
    }
    .status-dot {
      width: 7px;
      height: 7px;
      border-radius: 50%%;
      background: #21ca63;
      box-shadow: 0 0 8px #21ca63;
    }
    .btn {
      display: flex;
      align-items: center;
      justify-content: center;
      gap: 0.55rem;
      width: 100%%;
      background: #21ca63;
      color: #032310;
      font-weight: 700;
      font-size: 0.975rem;
      padding: 0.9rem 1.25rem;
      border-radius: 14px;
      text-decoration: none;
      transition: all 0.2s ease;
      box-shadow: 0 4px 16px rgba(33, 202, 99, 0.35);
    }
    .btn:hover {
      background: #1eb859;
      transform: translateY(-1px);
      box-shadow: 0 6px 22px rgba(33, 202, 99, 0.45);
    }
    .btn:active {
      transform: translateY(0);
    }
    .close-hint {
      margin-top: 1.15rem;
      font-size: 0.825rem;
      color: #64748b;
    }
    .footer {
      display: flex;
      align-items: center;
      gap: 0.45rem;
      font-size: 0.775rem;
      color: #475569;
      text-align: center;
    }
    .footer svg {
      width: 14px;
      height: 14px;
      color: #21ca63;
    }
  </style>
</head>
<body>
  <div class="container">
    <div class="logo-wrap">
      <img src="data:image/png;base64,%s" alt="duit" class="logo-img" />
    </div>

    <div class="card">
      <div class="icon-wrap">
        <svg class="icon-svg" fill="none" viewBox="0 0 24 24" stroke="currentColor" stroke-width="2.5">
          <path stroke-linecap="round" stroke-linejoin="round" d="M5 13l4 4L19 7" />
        </svg>
      </div>

      <h1 class="title">%s Connected</h1>
      <p class="subtitle">%s</p>

      <div class="service-badge">
        <span class="status-dot"></span>
        <span>%s</span>
      </div>

      %s

      <p class="close-hint">You may safely close this tab.</p>
    </div>

    <div class="footer">
      <svg fill="currentColor" viewBox="0 0 20 20">
        <path fill-rule="evenodd" d="M2.166 4.999A11.954 11.954 0 0010 1.944 11.954 11.954 0 0017.834 5c.11.65.166 1.32.166 2.001 0 5.225-3.34 9.67-8 11.317C5.34 16.67 2 12.225 2 7c0-.682.057-1.35.166-2.001zm11.541 3.708a1 1 0 00-1.414-1.414L9 10.586 7.707 9.293a1 1 0 00-1.414 1.414l2 2a1 1 0 001.414 0l4-4z" clip-rule="evenodd" />
      </svg>
      <span>Secured by DUIT Sentinel · 256-bit AES Vault</span>
    </div>
  </div>
</body>
</html>`, cfg.Title, duitLogoBase64, cfg.ServiceName, cfg.Description, cfg.BadgeText, actionMarkup)

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(html))
}

// isCrawlerOrPrefetch detects automated link previewers and browser pre-fetch requests.
// These requests must not consume single-use OAuth link tokens.
func isCrawlerOrPrefetch(r *http.Request) bool {
	// 1. HTTP prefetch / preview headers (Chrome, Firefox, Safari)
	purpose := strings.ToLower(r.Header.Get("Purpose"))
	secPurpose := strings.ToLower(r.Header.Get("Sec-Purpose"))
	xPurpose := strings.ToLower(r.Header.Get("X-Purpose"))
	if purpose == "prefetch" || purpose == "preview" || secPurpose == "prefetch" || xPurpose == "preview" {
		return true
	}

	// 2. HEAD requests from link crawlers
	if r.Method == http.MethodHead {
		return true
	}

	// 3. User-Agent string inspection for social media & messenger crawlers
	ua := strings.ToLower(r.UserAgent())
	if ua == "" {
		return false
	}
	crawlerKeywords := []string{
		"whatsapp", "facebookexternalhit", "facebot", "twitterbot",
		"slackbot", "telegrambot", "googlebot", "bingbot", "applebot",
		"linkedinbot", "embedly", "quora link preview", "outbrain",
		"skypeuripreview", "discordbot",
	}
	for _, kw := range crawlerKeywords {
		if strings.Contains(ua, kw) {
			return true
		}
	}
	return false
}

// renderOAuthCrawlerPreview returns a safe OpenGraph preview page without triggering OAuth redirect or consuming tokens.
func renderOAuthCrawlerPreview(w http.ResponseWriter, serviceName, baseURL string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	fmt.Fprintf(w, `<!DOCTYPE html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <title>Connect %s | DUIT</title>
  <meta property="og:title" content="Connect %s | DUIT" />
  <meta property="og:description" content="Securely connect your %s account to DUIT Personal Assistant." />
  <meta property="og:type" content="website" />
</head>
<body>
  <p>Please open this link in a web browser to connect your %s account.</p>
</body>
</html>`, serviceName, serviceName, serviceName, serviceName)
}
