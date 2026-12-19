package config

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

var (
	ErrMissingKey           = errors.New("missing mandatory environment variable")
	ErrInvalidEncryptionKey = errors.New("SESSION_ENCRYPTION_KEY must be a hex string of at least 32 characters")
	ErrEmptyGatewaySecret   = errors.New("GATEWAY_SHARED_SECRET cannot be empty")
)

// Config holds typed configuration loaded from environment variables.
type Config struct {
	SessionEncryptionKey      string
	TokenEncryptionKey        string
	GatewaySharedSecret       string
	PortRelay                 int
	PortBrain                 int
	BrainURL                  string
	PrimaryUserPhone          string
	TiDBDSN                   string
	MetaAPIKey                string
	MetaBaseURL               string
	MetaModel                 string
	MetaFastModel             string
	HTTPTimeout               time.Duration
	GoogleClientID            string
	GoogleClientSecret        string
	LinkedInClientID          string
	LinkedInClientSecret      string
	GitHubClientID            string
	GitHubClientSecret        string
	NotionClientID            string
	NotionClientSecret        string
	SlackClientID             string
	SlackClientSecret         string
	LinearClientID            string
	LinearClientSecret        string
	JiraClientID              string
	JiraClientSecret          string
	ZohoClientID              string
	ZohoClientSecret          string
	ZohoOAuthScopes           string
	ZohoAccountsDomain        string
	AmadeusClientID           string
	AmadeusClientSecret       string
	AmadeusBaseURL            string
	DuffelAPIToken            string
	SerpAPIKey                string
	GitHubOAuthScopes         string
	SlackBotScopes            string
	SlackUserScopes           string
	BaseURL                   string
	AdminPhone                string
	AdminDashboardSecret      string
	CompanionEnabled          bool
	CompanionOwnerPhone       string
	CompanionDBPath           string
	DefaultUserDailyBudgetUSD float64
	PromptBundleVersion       string
	SessionBundleIdleTTL      time.Duration
	DemoEnabled               bool
	DemoCode                  string
}

// loadDotEnvIfPresent reads key-value pairs from .env files if not already set in environment.
func loadDotEnvIfPresent() {
	paths := []string{".env", "/root/duit_app/.env", "../.env"}
	for _, p := range paths {
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		scanner := bufio.NewScanner(f)
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			parts := strings.SplitN(line, "=", 2)
			if len(parts) == 2 {
				k := strings.TrimSpace(parts[0])
				v := strings.TrimSpace(parts[1])
				v = strings.Trim(v, `"'`)
				if os.Getenv(k) == "" {
					_ = os.Setenv(k, v)
				}
			}
		}
		_ = f.Close()
		break
	}
}

// LoadFromEnv loads and validates all required configuration.
// Fails fast if mandatory security keys or parameters are missing or invalid.
func LoadFromEnv() (*Config, error) {
	loadDotEnvIfPresent()

	// Ensure process timezone is strictly locked to Indian Standard Time (IST)
	time.Local = time.FixedZone("IST", 5*3600+1800)
	_ = os.Setenv("TZ", "Asia/Kolkata")

	encKey := strings.TrimSpace(os.Getenv("SESSION_ENCRYPTION_KEY"))
	if encKey == "" {
		return nil, fmt.Errorf("%w: SESSION_ENCRYPTION_KEY", ErrMissingKey)
	}
	if len(encKey) < 32 {
		return nil, ErrInvalidEncryptionKey
	}

	gwSecret := strings.TrimSpace(os.Getenv("GATEWAY_SHARED_SECRET"))
	if gwSecret == "" {
		return nil, fmt.Errorf("%w: GATEWAY_SHARED_SECRET", ErrMissingKey)
	}

	portRelay := 5122
	if p := os.Getenv("PORT_RELAY"); p != "" {
		val, err := strconv.Atoi(p)
		if err != nil || val <= 0 || val > 65535 {
			return nil, fmt.Errorf("invalid PORT_RELAY: %s", p)
		}
		portRelay = val
	} else if p := os.Getenv("PORT"); p != "" {
		// Some environments define PORT=5122
		if val, err := strconv.Atoi(p); err == nil && val > 0 && val <= 65535 && val != 8000 {
			portRelay = val
		}
	}

	portBrain := 8000
	if p := os.Getenv("PORT_BRAIN"); p != "" {
		val, err := strconv.Atoi(p)
		if err != nil || val <= 0 || val > 65535 {
			return nil, fmt.Errorf("invalid PORT_BRAIN: %s", p)
		}
		portBrain = val
	}

	brainURL := os.Getenv("BRAIN_URL")
	if brainURL == "" {
		brainURL = fmt.Sprintf("http://127.0.0.1:%d", portBrain)
	}

	primaryPhone := strings.TrimSpace(os.Getenv("PRIMARY_USER_PHONE"))
	tidbDSN := strings.TrimSpace(os.Getenv("TIDB_DSN"))

	// If TIDB_DSN not set, assemble from MYSQL_* variables
	if tidbDSN == "" {
		mHost := os.Getenv("MYSQL_HOST")
		mUser := os.Getenv("MYSQL_USER")
		mPass := os.Getenv("MYSQL_PASSWORD")
		mDB := os.Getenv("MYSQL_DATABASE")
		mPort := os.Getenv("MYSQL_PORT")
		if mPort == "" {
			mPort = "4000"
		}
		if mHost != "" && mUser != "" && mDB != "" {
			tidbDSN = fmt.Sprintf("%s:%s@tcp(%s:%s)/%s?tls=true&parseTime=true", mUser, mPass, mHost, mPort, mDB)
		}
	}

	if tidbDSN != "" && !strings.Contains(tidbDSN, "parseTime=true") {
		if strings.Contains(tidbDSN, "?") {
			tidbDSN += "&parseTime=true"
		} else {
			tidbDSN += "?parseTime=true"
		}
	}

	tokenEncKey := strings.TrimSpace(os.Getenv("TOKEN_ENCRYPTION_KEY"))
	if tokenEncKey == "" {
		tokenEncKey = encKey // Fallback to SESSION_ENCRYPTION_KEY (hex or base64 supported by NewVaultFromSecret)
	}

	metaKey := strings.TrimSpace(os.Getenv("META_MODEL_API_KEY"))
	if metaKey == "" {
		metaKey = strings.TrimSpace(os.Getenv("MODEL_API_KEY"))
	}
	if metaKey == "" {
		metaKey = strings.TrimSpace(os.Getenv("META_API_KEY"))
	}
	metaBaseURL := strings.TrimSpace(os.Getenv("META_MODEL_BASE_URL"))
	if metaBaseURL == "" {
		metaBaseURL = strings.TrimSpace(os.Getenv("META_API_BASE_URL"))
	}
	if metaBaseURL == "" {
		metaBaseURL = "https://api.meta.ai/v1"
	}
	metaModel := strings.TrimSpace(os.Getenv("META_MODEL"))
	if metaModel == "" {
		legacyDefault := strings.TrimSpace(os.Getenv("META_DEFAULT_MODEL"))
		if legacyDefault != "" && legacyDefault != "muse-ember-1.0" && legacyDefault != "muse-wonder-1.0" {
			metaModel = legacyDefault
		}
	}
	if metaModel == "" {
		metaModel = "muse-spark-1.3"
	}
	metaFastModel := strings.TrimSpace(os.Getenv("META_FAST_MODEL"))
	if metaFastModel == "" {
		metaFastModel = "muse-ember-1.0"
	}

	googleClientID := strings.TrimSpace(os.Getenv("GOOGLE_CLIENT_ID"))
	googleClientSecret := strings.TrimSpace(os.Getenv("GOOGLE_CLIENT_SECRET"))
	linkedInClientID := strings.TrimSpace(os.Getenv("LINKEDIN_CLIENT_ID"))
	linkedInClientSecret := strings.TrimSpace(os.Getenv("LINKEDIN_CLIENT_SECRET"))
	gitHubClientID := strings.TrimSpace(os.Getenv("GITHUB_CLIENT_ID"))
	gitHubClientSecret := strings.TrimSpace(os.Getenv("GITHUB_CLIENT_SECRET"))
	notionClientID := strings.TrimSpace(os.Getenv("NOTION_CLIENT_ID"))
	notionClientSecret := strings.TrimSpace(os.Getenv("NOTION_CLIENT_SECRET"))
	slackClientID := strings.TrimSpace(os.Getenv("SLACK_CLIENT_ID"))
	slackClientSecret := strings.TrimSpace(os.Getenv("SLACK_CLIENT_SECRET"))
	linearClientID := strings.TrimSpace(os.Getenv("LINEAR_CLIENT_ID"))
	linearClientSecret := strings.TrimSpace(os.Getenv("LINEAR_CLIENT_SECRET"))
	jiraClientID := strings.TrimSpace(os.Getenv("JIRA_CLIENT_ID"))
	if jiraClientID == "" {
		jiraClientID = strings.TrimSpace(os.Getenv("ATLASSIAN_CLIENT_ID"))
	}
	jiraClientSecret := strings.TrimSpace(os.Getenv("JIRA_CLIENT_SECRET"))
	if jiraClientSecret == "" {
		jiraClientSecret = strings.TrimSpace(os.Getenv("ATLASSIAN_CLIENT_SECRET"))
	}
	zohoClientID := strings.TrimSpace(os.Getenv("ZOHO_CLIENT_ID"))
	zohoClientSecret := strings.TrimSpace(os.Getenv("ZOHO_CLIENT_SECRET"))
	zohoScopes := strings.TrimSpace(os.Getenv("ZOHO_OAUTH_SCOPES"))
	if zohoScopes == "" {
		zohoScopes = "ZohoMail.accounts.READ,ZohoMail.messages.ALL,ZohoMail.folders.READ,ZohoCalendar.calendar.ALL,ZohoCalendar.event.ALL,ZohoTasks.tasks.ALL,WorkDrive.team.READ,WorkDrive.files.ALL,ZohoCRM.modules.ALL,ZohoBooks.fullaccess.all,Aaaserver.profile.READ"
	}
	zohoAccountsDomain := strings.TrimRight(strings.TrimSpace(os.Getenv("ZOHO_ACCOUNTS_DOMAIN")), "/")
	if zohoAccountsDomain == "" {
		zohoAccountsDomain = "https://accounts.zoho.com"
	}
	amadeusClientID := strings.TrimSpace(os.Getenv("AMADEUS_CLIENT_ID"))
	amadeusClientSecret := strings.TrimSpace(os.Getenv("AMADEUS_CLIENT_SECRET"))
	amadeusBaseURL := strings.TrimRight(strings.TrimSpace(os.Getenv("AMADEUS_BASE_URL")), "/")
	if amadeusBaseURL == "" {
		if strings.EqualFold(strings.TrimSpace(os.Getenv("AMADEUS_ENV")), "test") {
			amadeusBaseURL = "https://test.api.amadeus.com"
		} else {
			amadeusBaseURL = "https://api.amadeus.com"
		}
	}
	duffelAPIToken := strings.TrimSpace(os.Getenv("DUFFEL_API_TOKEN"))
	if duffelAPIToken == "" {
		duffelAPIToken = strings.TrimSpace(os.Getenv("DUFFEL_ACCESS_TOKEN"))
	}
	serpAPIKey := strings.TrimSpace(os.Getenv("SERPAPI_API_KEY"))
	githubScopes := strings.TrimSpace(os.Getenv("GITHUB_OAUTH_SCOPES"))
	if githubScopes == "" {
		githubScopes = "public_repo read:user"
	}
	slackBotScopes := strings.TrimSpace(os.Getenv("SLACK_BOT_SCOPES"))
	if slackBotScopes == "" {
		slackBotScopes = "chat:write,channels:read,groups:read"
	}
	slackUserScopes := strings.TrimSpace(os.Getenv("SLACK_USER_SCOPES"))
	if slackUserScopes == "" {
		slackUserScopes = "search:read,channels:history,groups:history,im:history,users:read"
	}
	baseURL := strings.TrimSpace(os.Getenv("BASE_URL"))
	if baseURL == "" {
		baseURL = fmt.Sprintf("http://127.0.0.1:%d", portRelay)
	}
	baseURL = strings.TrimRight(baseURL, "/")

	adminPhone := strings.TrimSpace(os.Getenv("ADMIN_PHONE"))
	if adminPhone == "" {
		adminPhone = primaryPhone
	}
	var cleanAdmin strings.Builder
	for _, r := range adminPhone {
		if r >= '0' && r <= '9' {
			cleanAdmin.WriteRune(r)
		}
	}
	adminPhone = cleanAdmin.String()

	adminDashboardSecret := strings.TrimSpace(os.Getenv("ADMIN_DASHBOARD_SECRET"))

	companionEnabled := true
	if ce := strings.TrimSpace(os.Getenv("COMPANION_ENABLED")); ce != "" {
		if v, err := strconv.ParseBool(ce); err == nil {
			companionEnabled = v
		}
	}

	companionOwnerPhone := strings.TrimSpace(os.Getenv("COMPANION_OWNER_PHONE"))
	if companionOwnerPhone == "" {
		companionOwnerPhone = adminPhone
	}
	var cleanCompOwner strings.Builder
	for _, r := range companionOwnerPhone {
		if r >= '0' && r <= '9' {
			cleanCompOwner.WriteRune(r)
		}
	}
	companionOwnerPhone = cleanCompOwner.String()

	companionDBPath := strings.TrimSpace(os.Getenv("COMPANION_DB_PATH"))
	if companionDBPath == "" {
		companionDBPath = "duit_companion.db"
	}

	dailyBudget := 1.00 // matches sentinel.DefaultDailyUserBudgetUSD
	if bStr := strings.TrimSpace(os.Getenv("DEFAULT_USER_DAILY_BUDGET_USD")); bStr != "" {
		if val, err := strconv.ParseFloat(bStr, 64); err == nil && val > 0 {
			dailyBudget = val
		}
	}

	promptBundleVersion := strings.TrimSpace(os.Getenv("DUIT_PROMPT_BUNDLE_VERSION"))
	demoEnabledStr := strings.ToLower(strings.TrimSpace(os.Getenv("DUIT_DEMO_ENABLED")))
	demoEnabled := demoEnabledStr == "1" || demoEnabledStr == "true" || demoEnabledStr == "yes"
	demoCode := strings.TrimSpace(os.Getenv("DUIT_DEMO_CODE"))

	bundleIdleTTL := 45 * time.Minute
	if ttlMinStr := strings.TrimSpace(os.Getenv("DUIT_BUNDLE_IDLE_TTL_MIN")); ttlMinStr != "" {
		if mins, err := strconv.Atoi(ttlMinStr); err == nil && mins > 0 {
			bundleIdleTTL = time.Duration(mins) * time.Minute
		}
	}

	return &Config{
		SessionEncryptionKey:      encKey,
		TokenEncryptionKey:        tokenEncKey,
		GatewaySharedSecret:       gwSecret,
		PortRelay:                 portRelay,
		PortBrain:                 portBrain,
		BrainURL:                  brainURL,
		PrimaryUserPhone:          primaryPhone,
		TiDBDSN:                   tidbDSN,
		MetaAPIKey:                metaKey,
		MetaBaseURL:               metaBaseURL,
		MetaModel:                 metaModel,
		MetaFastModel:             metaFastModel,
		HTTPTimeout:               10 * time.Second,
		GoogleClientID:            googleClientID,
		GoogleClientSecret:        googleClientSecret,
		LinkedInClientID:          linkedInClientID,
		LinkedInClientSecret:      linkedInClientSecret,
		GitHubClientID:            gitHubClientID,
		GitHubClientSecret:        gitHubClientSecret,
		NotionClientID:            notionClientID,
		NotionClientSecret:        notionClientSecret,
		SlackClientID:             slackClientID,
		SlackClientSecret:         slackClientSecret,
		LinearClientID:            linearClientID,
		LinearClientSecret:        linearClientSecret,
		JiraClientID:              jiraClientID,
		JiraClientSecret:          jiraClientSecret,
		ZohoClientID:              zohoClientID,
		ZohoClientSecret:          zohoClientSecret,
		ZohoOAuthScopes:           zohoScopes,
		ZohoAccountsDomain:        zohoAccountsDomain,
		AmadeusClientID:           amadeusClientID,
		AmadeusClientSecret:       amadeusClientSecret,
		AmadeusBaseURL:            amadeusBaseURL,
		DuffelAPIToken:            duffelAPIToken,
		SerpAPIKey:                serpAPIKey,
		GitHubOAuthScopes:         githubScopes,
		SlackBotScopes:            slackBotScopes,
		SlackUserScopes:           slackUserScopes,
		BaseURL:                   baseURL,
		AdminPhone:                adminPhone,
		AdminDashboardSecret:      adminDashboardSecret,
		CompanionEnabled:          companionEnabled,
		CompanionOwnerPhone:       companionOwnerPhone,
		CompanionDBPath:           companionDBPath,
		DefaultUserDailyBudgetUSD: dailyBudget,
		PromptBundleVersion:       promptBundleVersion,
		SessionBundleIdleTTL:      bundleIdleTTL,
		DemoEnabled:               demoEnabled,
		DemoCode:                  demoCode,
	}, nil
}
