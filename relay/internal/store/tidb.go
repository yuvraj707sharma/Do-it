package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"duit.company/relay/internal/sentinel"
	_ "github.com/go-sql-driver/mysql"
)

var (
	ErrOAuthLinkInvalid   = errors.New("oauth link token not found or invalid")
	ErrOAuthLinkExpired   = errors.New("oauth link token expired (10-minute TTL)")
	ErrOAuthLinkUsed      = errors.New("oauth link token already consumed (single-use)")
	ErrOAuthStateNotFound = errors.New("oauth state not found or invalid")
	ErrOAuthStateExpired  = errors.New("oauth state expired (10-minute TTL)")
	ErrOAuthStateUsed     = errors.New("oauth state already used")
)

type UserStatus string

const (
	UserStatusActive    UserStatus = "ACTIVE"
	UserStatusWaitlist  UserStatus = "WAITLIST"
	UserStatusSuspended UserStatus = "SUSPENDED"
	UserStatusBlocked   UserStatus = "BLOCKED"
	UserStatusUnknown   UserStatus = "UNKNOWN"

	// DemoReviewerUserID is the fixed sandbox account used by Play Store reviewers via DUIT_DEMO_CODE.
	DemoReviewerUserID = "demo_reviewer"
)

type FastagentUser struct {
	ID                 int64      `json:"id"`
	Phone              string     `json:"phone"`
	Name               string     `json:"name"`
	Email              string     `json:"email"`
	UseCase            string     `json:"use_case"`
	Source             string     `json:"source"`
	State              string     `json:"state"` // ACTIVE, WAITLIST, BLOCKED
	GoogleConnected    bool       `json:"google_connected"`
	GoogleEmail        string     `json:"google_email"`
	MessageCount       int        `json:"message_count"`
	LastSeen           *time.Time `json:"last_seen,omitempty"`
	ApprovedAt         *time.Time `json:"approved_at,omitempty"`
	WaitlistNotifiedAt *time.Time `json:"waitlist_notified_at,omitempty"`
	CreatedAt          time.Time  `json:"created_at"`
	UpdatedAt          time.Time  `json:"updated_at"`
}

type AdminUserRecord struct {
	Phone           string     `json:"phone"`
	Name            string     `json:"name"`
	Email           string     `json:"email"`
	UseCase         string     `json:"use_case"`
	Source          string     `json:"source"`
	State           string     `json:"state"`
	GoogleConnected bool       `json:"google_connected"`
	ApprovedAt      *time.Time `json:"approved_at,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
	TodaySpend      float64    `json:"today_spend"`
}

type AdminStats struct {
	ActiveCount   int     `json:"active_count"`
	WaitlistCount int     `json:"waitlist_count"`
	BlockedCount  int     `json:"blocked_count"`
	TotalSpendIST float64 `json:"total_spend_ist"`
}

// TiDBPoolConfig defines connection pool tuning for TiDB Cloud over TLS on 32-bit ARM.
type TiDBPoolConfig struct {
	DSN             string
	MaxOpenConns    int
	MaxIdleConns    int
	ConnMaxLifetime time.Duration
	ConnMaxIdleTime time.Duration
}

// DefaultTiDBPoolConfig provides memory-conscious defaults for the Moto C Plus (2 GB RAM)
// with enough idle connections to avoid TLS re-handshakes on parallel pre-LLM context loads.
func DefaultTiDBPoolConfig(dsn string) TiDBPoolConfig {
	return TiDBPoolConfig{
		DSN:             dsn,
		MaxOpenConns:    8,
		MaxIdleConns:    4,
		ConnMaxLifetime: 10 * time.Minute,
		ConnMaxIdleTime: 60 * time.Second,
	}
}

type ConversationTurn struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type ScheduledTask struct {
	ID         string    `json:"id"`
	UserID     string    `json:"user_id"`
	Title      string    `json:"title"`
	DueAt      time.Time `json:"due_at"`
	RepeatRule string    `json:"repeat_rule,omitempty"`
	Status     string    `json:"status"` // PENDING, COMPLETED, FAILED, CANCELLED
	RetryCount int       `json:"retry_count"`
	LastError  string    `json:"last_error,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
}

type Commitment struct {
	ID          string    `json:"id"`
	UserID      string    `json:"user_id"`
	Summary     string    `json:"summary"`
	DueAt       time.Time `json:"due_at"`
	NagMin      int       `json:"nag_min"`
	NagCount    int       `json:"nag_count"`
	LastNagAt   time.Time `json:"last_nag_at"`
	NextNagAt   time.Time `json:"next_nag_at"`
	AckRequired bool      `json:"ack_required"`
	MaxNags        int       `json:"max_nags"`
	Status         string    `json:"status"` // OPEN, DISMISSED, COMPLETED
	ContextSummary string    `json:"context_summary,omitempty"`
	SourceType     string    `json:"source_type,omitempty"`     // explicit | implicit
	TriggerClass   string    `json:"trigger_class,omitempty"`   // due_commitment | stale_loop | morning_brief
	DismissCount   int       `json:"dismiss_count,omitempty"`
	ReminderPolicy string    `json:"reminder_policy,omitempty"` // morning_brief | at_due | urgent_only
	ClosedReason   string    `json:"closed_reason,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
}

type UserMemory struct {
	ID        string    `json:"id"`
	UserID    string    `json:"user_id"`
	Fact      string    `json:"fact"`
	Category  string    `json:"category"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type OAuthStateRecord struct {
	TokenHash string
	UserID    string
	Provider  string
	ScopeTier string
	ExpiresAt time.Time
	Used      bool
	CreatedAt time.Time
}

// Store represents the persistent state layer backed by TiDB Cloud (with in-memory fallback for testing).
type Store struct {
	db               *sql.DB
	primaryPhone     string
	inMemoryMu       sync.RWMutex
	inMemory         map[string]UserStatus
	inMemoryUsers    map[string]*FastagentUser
	inMemoryUsage    map[string]float64
	inMemoryAppr     map[string]*sentinel.PendingAction
	inMemoryTokens   map[string]string
	inMemoryTurns    map[string][]ConversationTurn
	inMemoryOAuth    map[string]*OAuthStateRecord
	inMemoryTasks    map[string]*ScheduledTask
	inMemoryComms    map[string]*Commitment
	inMemoryMemories map[string][]*UserMemory
	inMemoryDigests  map[string]*UserDigest
	inMemoryVIPs     map[string][]*CompanionVIP
	inMemoryCaps     map[string]float64
	inMemorySuppress map[string]time.Time
	inMemoryProfiles  map[string]*UserProfile
	inMemoryPlans     map[string]*StudyPlan
	inMemoryFeatures  map[string][]*FeatureRequest
	inMemoryMarkers   map[string]string // key: userID|markerKey -> value
	inMemoryAgentJobs        map[string]*AgentJob
	inMemoryArtifacts        map[string][]*WorkspaceArtifact
	inMemoryNotifications      map[string][]*MobileNotification
	inMemoryCustomConnectors   map[string][]*CustomConnectorSpec
	inMemoryStructuredMemories map[string][]*MemoryRecord
	inMemoryPeople             map[string][]*PersonRecord
	inMemoryActionLedger       map[string][]*ActionLedgerEntry
	inMemoryTriggerStats       map[string]*TriggerStat
	inMemoryRevocations        map[string]int64
	inMemoryOutbox             map[string][]*NotificationOutboxItem
}

// WorkspaceArtifact tracks created or accessed Drive/Docs/Sheets/Slides/Forms artifacts per user
// so subsequent requests update existing files instead of creating unwanted duplicates.
type WorkspaceArtifact struct {
	UserID       string    `json:"user_id"`
	ArtifactType string    `json:"artifact_type"` // sheet, doc, slides, form, folder
	ArtifactID   string    `json:"artifact_id"`
	Title        string    `json:"title"`
	URL          string    `json:"url"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// AgentJob is a generic recurring/one-shot agent workflow.
// When due, the scheduler runs a bounded tool-enabled ReAct turn with Instruction
// (any connected connector: web, Drive, Gmail, LinkedIn, Forms, Product Hunt, etc.).
type AgentJob struct {
	ID            string    `json:"id"`
	UserID        string    `json:"user_id"`
	Title         string    `json:"title"`
	Instruction   string    `json:"instruction"`
	DueAt         time.Time `json:"due_at"`
	RepeatRule    string    `json:"repeat_rule,omitempty"` // daily, every_2d, weekly, hourly, weekdays, ...
	Status        string    `json:"status"`                 // PENDING, RUNNING, PAUSED, COMPLETED, FAILED
	ConfirmWrites       bool      `json:"confirm_writes"`         // true unless user explicitly confirmed an autopilot job
	AutoExecuteApproved bool      `json:"-"`                      // set only after Sentinel confirmation for autopilot jobs
	MaxSteps            int       `json:"max_steps"`
	RetryCount    int       `json:"retry_count"`
	LastError     string    `json:"last_error,omitempty"`
	LastResult    string    `json:"last_result,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// FeatureRequest captures a user-asked capability that DUIT cannot perform yet.
type FeatureRequest struct {
	ID            string     `json:"id"`
	UserID        string     `json:"user_id"`
	Title         string     `json:"title"`
	Detail        string     `json:"detail"`
	CapabilityKey string     `json:"capability_key"`
	Status        string     `json:"status"` // OPEN, SHIPPED, NOTIFIED
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
	NotifiedAt    *time.Time `json:"notified_at,omitempty"`
}

// UserDigest models a rolling summary of user context, projects, and communication style.
type UserDigest struct {
	Digest           string
	TurnsSinceUpdate int
	UpdatedAt        time.Time
}

// UserProfile stores structured personal onboarding and schedule preferences for Instinct behavior.
type UserProfile struct {
	UserID           string    `json:"user_id"`
	Name             string    `json:"name"`
	Occupation       string    `json:"occupation"`
	CollegeOrCompany string    `json:"college_or_company"`
	Timezone         string    `json:"timezone"`
	WakeTime         string    `json:"wake_time"`
	BusyHours        string    `json:"busy_hours"`
	HomeTime         string    `json:"home_time"`
	OnboardingStage  string    `json:"onboarding_stage"` // NEW, NAME, ROLE, CONTEXT, SCHEDULE, GOAL, DONE
	PreferencesJSON  string    `json:"preferences_json"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
}

// StudyPlan stores extracted syllabus/exam plans and their linked Google Doc artifact.
type StudyPlan struct {
	ID        string     `json:"id"`
	UserID    string     `json:"user_id"`
	Title     string     `json:"title"`
	ExamDate  *time.Time `json:"exam_date,omitempty"`
	PlanJSON  string     `json:"plan_json"`
	DocID     string     `json:"doc_id"`
	DocURL    string     `json:"doc_url"`
	Status    string     `json:"status"` // ACTIVE, ARCHIVED
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
}

// NewStore initializes a SQL connection pool with TLS and keep-alive configuration.
func NewStore(db *sql.DB, cfg TiDBPoolConfig) *Store {
	if db != nil {
		db.SetMaxOpenConns(cfg.MaxOpenConns)
		db.SetMaxIdleConns(cfg.MaxIdleConns)
		db.SetConnMaxLifetime(cfg.ConnMaxLifetime)
		db.SetConnMaxIdleTime(cfg.ConnMaxIdleTime)
	}
	return &Store{
		db:               db,
		inMemory:         make(map[string]UserStatus),
		inMemoryUsers:    make(map[string]*FastagentUser),
		inMemoryUsage:    make(map[string]float64),
		inMemoryAppr:     make(map[string]*sentinel.PendingAction),
		inMemoryTokens:   make(map[string]string),
		inMemoryTurns:    make(map[string][]ConversationTurn),
		inMemoryOAuth:    make(map[string]*OAuthStateRecord),
		inMemoryTasks:    make(map[string]*ScheduledTask),
		inMemoryComms:    make(map[string]*Commitment),
		inMemoryMemories: make(map[string][]*UserMemory),
		inMemoryDigests:  make(map[string]*UserDigest),
		inMemoryVIPs:     make(map[string][]*CompanionVIP),
		inMemoryCaps:     make(map[string]float64),
		inMemorySuppress: make(map[string]time.Time),
		inMemoryProfiles: make(map[string]*UserProfile),
		inMemoryPlans:    make(map[string]*StudyPlan),
		inMemoryFeatures:  make(map[string][]*FeatureRequest),
		inMemoryMarkers:   make(map[string]string),
		inMemoryAgentJobs: make(map[string]*AgentJob),
		inMemoryArtifacts: make(map[string][]*WorkspaceArtifact),
	}
}

// SetPrimaryPhone sets the designated primary admin phone that is always Active.
func (s *Store) SetPrimaryPhone(p string) {
	s.primaryPhone = NormalizePhone(p)
}

// GetPrimaryPhone returns the designated primary admin phone (empty if unset).
func (s *Store) GetPrimaryPhone() string {
	return s.primaryPhone
}

// NewInMemoryStore returns a store for testing without external database dependencies.
func NewInMemoryStore() *Store {
	return &Store{
		inMemory:         make(map[string]UserStatus),
		inMemoryUsers:    make(map[string]*FastagentUser),
		inMemoryUsage:    make(map[string]float64),
		inMemoryAppr:     make(map[string]*sentinel.PendingAction),
		inMemoryTokens:   make(map[string]string),
		inMemoryTurns:    make(map[string][]ConversationTurn),
		inMemoryOAuth:    make(map[string]*OAuthStateRecord),
		inMemoryTasks:    make(map[string]*ScheduledTask),
		inMemoryComms:    make(map[string]*Commitment),
		inMemoryMemories: make(map[string][]*UserMemory),
		inMemoryDigests:  make(map[string]*UserDigest),
		inMemoryVIPs:     make(map[string][]*CompanionVIP),
		inMemoryCaps:     make(map[string]float64),
		inMemorySuppress: make(map[string]time.Time),
		inMemoryProfiles: make(map[string]*UserProfile),
		inMemoryPlans:    make(map[string]*StudyPlan),
		inMemoryFeatures:  make(map[string][]*FeatureRequest),
		inMemoryMarkers:   make(map[string]string),
		inMemoryAgentJobs: make(map[string]*AgentJob),
		inMemoryArtifacts: make(map[string][]*WorkspaceArtifact),
	}
}

// Ping checks database connectivity with explicit timeout.
func (s *Store) Ping(ctx context.Context) error {
	if s.db == nil {
		return nil
	}
	return s.db.PingContext(ctx)
}

// GetUserStatus checks if a user is ACTIVE, WAITLIST, or BLOCKED for bot access gating.
func (s *Store) GetUserStatus(ctx context.Context, phone string) (UserStatus, error) {
	phone = NormalizePhone(phone)
	// Primary admin user is always Active
	if s.primaryPhone != "" && phone == s.primaryPhone {
		return UserStatusActive, nil
	}

	if s.db == nil {
		s.inMemoryMu.RLock()
		defer s.inMemoryMu.RUnlock()
		if u, exists := s.inMemoryUsers[phone]; exists {
			switch strings.ToUpper(u.State) {
			case "ACTIVE":
				return UserStatusActive, nil
			case "BLOCKED", "SUSPENDED", "IGNORED":
				return UserStatusBlocked, nil
			default:
				return UserStatusWaitlist, nil
			}
		}
		if status, exists := s.inMemory[phone]; exists {
			return status, nil
		}
		return UserStatusWaitlist, nil
	}

	var fastStatus string
	err1 := s.db.QueryRowContext(ctx, "SELECT state FROM fastagent_users WHERE phone = ? LIMIT 1", phone).Scan(&fastStatus)

	var duitStatus string
	err2 := s.db.QueryRowContext(ctx, "SELECT status FROM duit_users WHERE phone = ? LIMIT 1", phone).Scan(&duitStatus)

	// 1. If explicitly blocked in either table, they are BLOCKED
	if (err1 == nil && (strings.ToUpper(fastStatus) == "BLOCKED" || strings.ToUpper(fastStatus) == "SUSPENDED" || strings.ToUpper(fastStatus) == "IGNORED")) ||
		(err2 == nil && (strings.ToUpper(duitStatus) == "BLOCKED" || strings.ToUpper(duitStatus) == "SUSPENDED" || strings.ToUpper(duitStatus) == "IGNORED")) {
		return UserStatusBlocked, nil
	}

	// 2. If ACTIVE in either table, they are ACTIVE!
	if (err1 == nil && strings.ToUpper(fastStatus) == "ACTIVE") || (err2 == nil && strings.ToUpper(duitStatus) == "ACTIVE") {
		// Auto-heal: ensure both tables have ACTIVE so they never get desynced
		if err1 == nil && strings.ToUpper(fastStatus) != "ACTIVE" {
			_, _ = s.db.ExecContext(ctx, "UPDATE fastagent_users SET state = 'ACTIVE', approved_at = NOW(), updated_at = NOW() WHERE phone = ?", phone)
		}
		if err2 == nil && strings.ToUpper(duitStatus) != "ACTIVE" {
			_ = s.SetUserStatus(ctx, phone, UserStatusActive)
		}
		return UserStatusActive, nil
	}

	return UserStatusWaitlist, nil
}

// SetUserStatus updates or sets the user's status.
func (s *Store) SetUserStatus(ctx context.Context, phone string, status UserStatus) error {
	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		s.inMemory[phone] = status
		return nil
	}

	query := `INSERT INTO duit_users (phone, status, updated_at) 
	          VALUES (?, ?, NOW()) 
	          ON DUPLICATE KEY UPDATE status = VALUES(status), updated_at = NOW()`
	_, err := s.db.ExecContext(ctx, query, phone, string(status))
	if err != nil {
		return fmt.Errorf("failed to update user status in tidb: %w", err)
	}

	return nil
}

// Close gracefully closes the connection pool.
func (s *Store) Close() error {
	if s.db != nil {
		return s.db.Close()
	}
	return nil
}

// EnsureSchemas creates the required tables in TiDB Cloud if they do not exist.
func (s *Store) EnsureSchemas(ctx context.Context) error {
	if s.db == nil {
		return nil
	}

	queries := []string{
		`CREATE TABLE IF NOT EXISTS duit_users (
			phone VARCHAR(32) PRIMARY KEY,
			status VARCHAR(32) NOT NULL DEFAULT 'ACTIVE',
			updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP
		)`,
		`CREATE TABLE IF NOT EXISTS duit_daily_usage (
			user_id VARCHAR(64) NOT NULL,
			usage_date VARCHAR(10) NOT NULL,
			input_tokens BIGINT NOT NULL DEFAULT 0,
			output_tokens BIGINT NOT NULL DEFAULT 0,
			cached_tokens BIGINT NOT NULL DEFAULT 0,
			estimated_usd DOUBLE NOT NULL DEFAULT 0.0,
			updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
			PRIMARY KEY (user_id, usage_date)
		)`,
		`CREATE TABLE IF NOT EXISTS duit_approvals (
			short_code VARCHAR(16) PRIMARY KEY,
			token_hash VARCHAR(64) NOT NULL,
			user_id VARCHAR(64) NOT NULL,
			tool_name VARCHAR(64) NOT NULL,
			params TEXT NOT NULL,
			expires_at TIMESTAMP NOT NULL,
			consumed BOOLEAN NOT NULL DEFAULT FALSE,
			created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE TABLE IF NOT EXISTS duit_vault_tokens (
			user_id VARCHAR(64) NOT NULL,
			provider VARCHAR(32) NOT NULL,
			encrypted_token TEXT NOT NULL,
			updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
			PRIMARY KEY (user_id, provider)
		)`,
		`CREATE TABLE IF NOT EXISTS duit_conversation_turns (
			id BIGINT AUTO_INCREMENT PRIMARY KEY,
			user_id VARCHAR(64) NOT NULL,
			role VARCHAR(32) NOT NULL,
			content TEXT NOT NULL,
			created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
			INDEX idx_turns_user_id (user_id, id)
		)`,
		`CREATE TABLE IF NOT EXISTS duit_feature_requests (
			id VARCHAR(64) PRIMARY KEY,
			user_id VARCHAR(64) NOT NULL,
			title VARCHAR(255) NOT NULL,
			detail TEXT NOT NULL,
			capability_key VARCHAR(128) NOT NULL,
			status VARCHAR(32) NOT NULL DEFAULT 'OPEN',
			created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
			notified_at TIMESTAMP NULL,
			INDEX idx_fr_user (user_id, created_at),
			INDEX idx_fr_status_cap (status, capability_key)
		)`,
		`CREATE TABLE IF NOT EXISTS duit_proactive_markers (
			user_id VARCHAR(64) NOT NULL,
			marker_key VARCHAR(96) NOT NULL,
			marker_value VARCHAR(255) NOT NULL DEFAULT '',
			updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
			PRIMARY KEY (user_id, marker_key)
		)`,
		`CREATE TABLE IF NOT EXISTS duit_agent_jobs (
			id VARCHAR(64) PRIMARY KEY,
			user_id VARCHAR(64) NOT NULL,
			title VARCHAR(255) NOT NULL,
			instruction TEXT NOT NULL,
			due_at TIMESTAMP NOT NULL,
			repeat_rule VARCHAR(64) DEFAULT '',
			status VARCHAR(32) NOT NULL DEFAULT 'PENDING',
			confirm_writes BOOLEAN NOT NULL DEFAULT TRUE,
			max_steps INT NOT NULL DEFAULT 5,
			retry_count INT NOT NULL DEFAULT 0,
			last_error TEXT,
			last_result TEXT,
			created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
			INDEX idx_agent_jobs_due (status, due_at),
			INDEX idx_agent_jobs_user (user_id, status)
		)`,
		`CREATE TABLE IF NOT EXISTS duit_workspace_artifacts (
			user_id VARCHAR(64) NOT NULL,
			artifact_type VARCHAR(32) NOT NULL,
			artifact_id VARCHAR(255) NOT NULL,
			title VARCHAR(255) NOT NULL DEFAULT '',
			url VARCHAR(512) NOT NULL DEFAULT '',
			updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
			PRIMARY KEY (user_id, artifact_type, artifact_id),
			INDEX idx_artifacts_user_updated (user_id, updated_at)
		)`,
		`CREATE TABLE IF NOT EXISTS duit_oauth_states (
			token_hash VARCHAR(64) PRIMARY KEY,
			user_id VARCHAR(64) NOT NULL,
			provider VARCHAR(32) NOT NULL,
			scope_tier VARCHAR(32) NOT NULL DEFAULT 'core',
			expires_at TIMESTAMP NOT NULL,
			used BOOLEAN NOT NULL DEFAULT FALSE,
			created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE TABLE IF NOT EXISTS duit_scheduled_tasks (
			id VARCHAR(64) PRIMARY KEY,
			user_id VARCHAR(64) NOT NULL,
			title TEXT NOT NULL,
			due_at TIMESTAMP NOT NULL,
			repeat_rule VARCHAR(64),
			status VARCHAR(32) NOT NULL DEFAULT 'PENDING',
			retry_count INT NOT NULL DEFAULT 0,
			last_error TEXT,
			created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE TABLE IF NOT EXISTS duit_commitments (
			id VARCHAR(64) PRIMARY KEY,
			user_id VARCHAR(64) NOT NULL,
			summary TEXT NOT NULL,
			due_at TIMESTAMP NOT NULL,
			nag_min INT NOT NULL DEFAULT 60,
			nag_count INT NOT NULL DEFAULT 0,
			last_nag_at TIMESTAMP NOT NULL,
			next_nag_at TIMESTAMP NULL,
			ack_required BOOLEAN NOT NULL DEFAULT TRUE,
			max_nags INT NOT NULL DEFAULT 3,
			status VARCHAR(32) NOT NULL DEFAULT 'OPEN',
			created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE TABLE IF NOT EXISTS duit_nag_suppressions (
			user_id VARCHAR(64) PRIMARY KEY,
			suppressed_until TIMESTAMP NOT NULL,
			updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP
		)`,
		`CREATE TABLE IF NOT EXISTS fastagent_users (
			id BIGINT AUTO_INCREMENT PRIMARY KEY,
			phone VARCHAR(32) NOT NULL UNIQUE,
			name VARCHAR(255) DEFAULT '',
			email VARCHAR(255) DEFAULT '',
			use_case TEXT,
			source VARCHAR(32) DEFAULT 'whatsapp_dm',
			state VARCHAR(32) NOT NULL DEFAULT 'WAITLIST',
			google_connected BOOLEAN DEFAULT FALSE,
			google_email VARCHAR(255) DEFAULT '',
			message_count INT DEFAULT 0,
			last_seen TIMESTAMP NULL,
			approved_at TIMESTAMP NULL,
			created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP
		)`,
		`CREATE TABLE IF NOT EXISTS duit_user_memories (
			id VARCHAR(64) PRIMARY KEY,
			user_id VARCHAR(32) NOT NULL,
			fact TEXT NOT NULL,
			category VARCHAR(32) DEFAULT 'general',
			created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
			updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
			INDEX idx_mem_user (user_id, updated_at)
		)`,
		`CREATE TABLE IF NOT EXISTS duit_user_digests (
			user_id VARCHAR(32) PRIMARY KEY,
			digest TEXT NOT NULL,
			turns_since_update INT DEFAULT 0,
			updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP
		)`,
		`CREATE TABLE IF NOT EXISTS duit_companion_vips (
			id VARCHAR(64) PRIMARY KEY,
			owner_phone VARCHAR(32) NOT NULL,
			vip_label VARCHAR(64) NOT NULL,
			vip_phone VARCHAR(32) NOT NULL,
			created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
			UNIQUE KEY uk_owner_vip (owner_phone, vip_phone)
		)`,
		`CREATE TABLE IF NOT EXISTS duit_user_caps (
			user_id VARCHAR(64) PRIMARY KEY,
			daily_cap_usd DOUBLE NOT NULL DEFAULT 1.00,
			updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP
		)`,
		`CREATE TABLE IF NOT EXISTS duit_user_profile (
			user_id VARCHAR(64) PRIMARY KEY,
			name VARCHAR(128),
			occupation VARCHAR(128),
			college_or_company VARCHAR(255),
			timezone VARCHAR(64) DEFAULT 'Asia/Kolkata',
			wake_time VARCHAR(5) DEFAULT '08:00',
			busy_hours VARCHAR(128),
			home_time VARCHAR(5),
			onboarding_stage VARCHAR(32) DEFAULT 'NEW',
			preferences_json TEXT,
			created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
			updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP
		)`,
		`CREATE TABLE IF NOT EXISTS duit_plans (
			id VARCHAR(64) PRIMARY KEY,
			user_id VARCHAR(64) NOT NULL,
			title VARCHAR(255) NOT NULL,
			exam_date DATE NULL,
			plan_json TEXT,
			doc_id VARCHAR(128),
			doc_url TEXT,
			status VARCHAR(32) DEFAULT 'ACTIVE',
			created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
			updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP
		)`,
		`CREATE TABLE IF NOT EXISTS duit_mobile_notifications (
			id VARCHAR(64) PRIMARY KEY,
			user_id VARCHAR(64) NOT NULL,
			title VARCHAR(255) NOT NULL,
			body TEXT NOT NULL,
			category VARCHAR(64) NOT NULL DEFAULT 'alert',
			priority VARCHAR(16) NOT NULL DEFAULT 'normal',
			action_hint VARCHAR(255) DEFAULT '',
			read_at TIMESTAMP NULL,
			created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
			INDEX idx_notif_user_created (user_id, created_at)
		)`,
		`CREATE TABLE IF NOT EXISTS duit_custom_connectors (
			id VARCHAR(64) NOT NULL,
			user_id VARCHAR(64) NOT NULL,
			name VARCHAR(128) NOT NULL,
			description VARCHAR(512) DEFAULT '',
			base_url VARCHAR(512) NOT NULL,
			auth_type VARCHAR(32) NOT NULL DEFAULT 'bearer',
			auth_header VARCHAR(128) DEFAULT 'Authorization',
			auth_prefix VARCHAR(64) DEFAULT 'Bearer',
			secret_key_hint VARCHAR(255) DEFAULT '',
			sample_endpoints_json TEXT,
			status VARCHAR(32) NOT NULL DEFAULT 'ACTIVE',
			created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
			updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
			PRIMARY KEY (user_id, id)
		)`,
		`CREATE TABLE IF NOT EXISTS duit_memories (
			id VARCHAR(26) PRIMARY KEY,
			user_id VARCHAR(64) NOT NULL,
			kind VARCHAR(20) NOT NULL,
			subject_key VARCHAR(128) NOT NULL,
			content TEXT NOT NULL,
			confidence DECIMAL(3,2) NOT NULL,
			importance TINYINT NOT NULL DEFAULT 3,
			locked_by_user TINYINT NOT NULL DEFAULT 0,
			status VARCHAR(16) NOT NULL DEFAULT 'active',
			source_turn_id VARCHAR(26) DEFAULT '',
			explicit TINYINT NOT NULL DEFAULT 0,
			last_confirmed_at DATETIME NOT NULL,
			expires_at DATETIME NULL,
			content_hash BINARY(32) NOT NULL,
			created_at DATETIME NOT NULL,
			updated_at DATETIME NOT NULL,
			UNIQUE KEY uq_user_hash (user_id, content_hash),
			KEY idx_retrieval (user_id, status, kind, updated_at)
		)`,
		`CREATE TABLE IF NOT EXISTS duit_people (
			id VARCHAR(26) PRIMARY KEY,
			user_id VARCHAR(64) NOT NULL,
			canonical_name VARCHAR(128) NOT NULL,
			normalized_name VARCHAR(128) NOT NULL,
			relation VARCHAR(64) DEFAULT '',
			context TEXT,
			birthday_md VARCHAR(5) NULL,
			importance TINYINT NOT NULL DEFAULT 3,
			aliases JSON,
			last_mentioned_at DATETIME NOT NULL,
			UNIQUE KEY uq_user_person (user_id, normalized_name)
		)`,
		`CREATE TABLE IF NOT EXISTS duit_action_ledger (
			id VARCHAR(26) PRIMARY KEY,
			user_id VARCHAR(64) NOT NULL,
			session_id VARCHAR(64) DEFAULT '',
			turn_id VARCHAR(26) DEFAULT '',
			tool_name VARCHAR(64) NOT NULL,
			status VARCHAR(16) NOT NULL,
			target_id VARCHAR(256) DEFAULT '',
			target_url VARCHAR(1024) DEFAULT '',
			summary VARCHAR(512) DEFAULT '',
			created_at DATETIME NOT NULL,
			KEY idx_user_time (user_id, created_at)
		)`,
		`CREATE TABLE IF NOT EXISTS duit_trigger_stats (
			user_id VARCHAR(64) NOT NULL,
			trigger_class VARCHAR(64) NOT NULL,
			dismiss_count INT NOT NULL DEFAULT 0,
			last_dismiss_at DATETIME NULL,
			demoted_until DATETIME NULL,
			PRIMARY KEY (user_id, trigger_class)
		)`,
		`CREATE TABLE IF NOT EXISTS duit_mobile_revocations (
			user_id VARCHAR(64) PRIMARY KEY,
			revoked_before_ns BIGINT NOT NULL DEFAULT 0,
			updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP
		)`,
		`CREATE TABLE IF NOT EXISTS duit_notification_outbox (
			id VARCHAR(64) PRIMARY KEY,
			user_id VARCHAR(64) NOT NULL,
			type VARCHAR(32) NOT NULL DEFAULT 'alert',
			payload_json TEXT NOT NULL,
			deliver_after DATETIME NOT NULL,
			acked_at DATETIME NULL,
			created_at DATETIME NOT NULL,
			INDEX idx_outbox_user_deliver (user_id, deliver_after, acked_at)
		)`,
	}

	for _, q := range queries {
		if _, err := s.db.ExecContext(ctx, q); err != nil {
			return fmt.Errorf("failed executing schema: %w", err)
		}
	}

	// In-place migrations for existing TiDB tables
	_, _ = s.db.ExecContext(ctx, "ALTER TABLE duit_oauth_states CHANGE COLUMN state_hash token_hash VARCHAR(64) NOT NULL")
	_, _ = s.db.ExecContext(ctx, "ALTER TABLE duit_oauth_states ADD COLUMN scope_tier VARCHAR(32) NOT NULL DEFAULT 'core'")
	safeAddColumn(ctx, s.db, "duit_approvals", "outbound_msg_id VARCHAR(64) DEFAULT ''")
	safeAddColumn(ctx, s.db, "duit_approvals", "trust_tainted BOOLEAN NOT NULL DEFAULT FALSE")
	_, _ = s.db.ExecContext(ctx, "ALTER TABLE duit_approvals MODIFY COLUMN params MEDIUMTEXT NOT NULL")

	// Online migrations for fastagent_users table
	safeAddColumn(ctx, s.db, "fastagent_users", "email VARCHAR(255) DEFAULT ''")
	safeAddColumn(ctx, s.db, "fastagent_users", "source VARCHAR(32) DEFAULT 'whatsapp_dm'")
	safeAddColumn(ctx, s.db, "fastagent_users", "approved_at TIMESTAMP NULL")
	safeAddColumn(ctx, s.db, "fastagent_users", "waitlist_notified_at TIMESTAMP NULL")

	// Online migrations for duit_commitments table
	safeAddColumn(ctx, s.db, "duit_commitments", "next_nag_at TIMESTAMP NULL")
	safeAddColumn(ctx, s.db, "duit_commitments", "ack_required BOOLEAN NOT NULL DEFAULT TRUE")
	safeAddColumn(ctx, s.db, "duit_commitments", "max_nags INT NOT NULL DEFAULT 3")
	safeAddColumn(ctx, s.db, "duit_commitments", "context_summary TEXT")
	safeAddColumn(ctx, s.db, "duit_commitments", "source_type VARCHAR(16) NOT NULL DEFAULT 'explicit'")
	safeAddColumn(ctx, s.db, "duit_commitments", "trigger_class VARCHAR(64) DEFAULT 'due_commitment'")
	safeAddColumn(ctx, s.db, "duit_commitments", "dismiss_count INT NOT NULL DEFAULT 0")
	safeAddColumn(ctx, s.db, "duit_commitments", "reminder_policy VARCHAR(32) DEFAULT 'at_due'")
	safeAddColumn(ctx, s.db, "duit_commitments", "closed_reason VARCHAR(256) NULL")

	if closedDups, err := s.CloseDuplicateOpenCommitments(ctx); err == nil && closedDups > 0 {
		log.Printf("[DUIT MemoryBrain] Closed %d stale duplicate OPEN commitments with closed_reason", closedDups)
	}

	// Conversation history lookup index for multi-user production load.
	_, _ = s.db.ExecContext(ctx, "CREATE INDEX idx_turns_user_id ON duit_conversation_turns (user_id, id)")

	// Idempotent Fix #3 cleanup for legacy onboarding garbage profile fields.
	_, _ = s.db.ExecContext(ctx, `UPDATE duit_user_profile SET name = 'Yuvraj' WHERE LOWER(occupation) LIKE '%my name is yuvraj%' AND (LOWER(TRIM(name)) IN ('good day','good morning','hi','hello','hey','ola','') OR name IS NULL)`)
	_, _ = s.db.ExecContext(ctx, `UPDATE duit_user_profile SET name = '' WHERE LOWER(TRIM(name)) IN ('good day','good morning','good afternoon','good evening','good night','hi','hello','hey','ola','namaste','gm','gn') OR LENGTH(name) > 48`)
	_, _ = s.db.ExecContext(ctx, `UPDATE duit_user_profile SET occupation = '' WHERE LOWER(occupation) LIKE '%my name is%' OR LOWER(occupation) LIKE '%don''t you know%' OR LOWER(occupation) LIKE '%dont you know%' OR LENGTH(occupation) > 96`)
	_, _ = s.db.ExecContext(ctx, `UPDATE duit_user_profile SET college_or_company = '' WHERE LOWER(college_or_company) LIKE '%hey now%' OR LOWER(college_or_company) LIKE '%don''t you know%' OR LENGTH(college_or_company) > 120`)
	_, _ = s.db.ExecContext(ctx, `UPDATE duit_user_profile SET busy_hours = '' WHERE LOWER(busy_hours) LIKE '%don''t you know%' OR LOWER(busy_hours) LIKE '%dont you know%' OR busy_hours LIKE '%?%' OR LENGTH(busy_hours) > 64`)

	return nil
}

func safeAddColumn(ctx context.Context, db *sql.DB, table, colDef string) {
	if db == nil {
		return
	}
	_, err := db.ExecContext(ctx, fmt.Sprintf("ALTER TABLE %s ADD COLUMN IF NOT EXISTS %s", table, colDef))
	if err != nil {
		// Fallback for standard MySQL syntax without IF NOT EXISTS
		_, _ = db.ExecContext(ctx, fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s", table, colDef))
	}
}

// GetDailySpend queries accumulated spend for (userID, dateIST) from TiDB.
func (s *Store) GetDailySpend(ctx context.Context, userID, dateIST string) (float64, error) {
	if s.db == nil {
		s.inMemoryMu.RLock()
		defer s.inMemoryMu.RUnlock()
		return s.inMemoryUsage[fmt.Sprintf("%s:%s", userID, dateIST)], nil
	}

	var spend float64
	query := "SELECT estimated_usd FROM duit_daily_usage WHERE user_id = ? AND usage_date = ? LIMIT 1"
	err := s.db.QueryRowContext(ctx, query, userID, dateIST).Scan(&spend)
	if err == sql.ErrNoRows {
		return 0.0, nil
	}
	return spend, err
}

// RecordDailyUsage increments tokens and financial spend in TiDB.
func (s *Store) RecordDailyUsage(ctx context.Context, userID, dateIST string, inputTokens, outputTokens, cachedTokens int, costUSD float64) error {
	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		s.inMemoryUsage[fmt.Sprintf("%s:%s", userID, dateIST)] += costUSD
		return nil
	}

	query := `INSERT INTO duit_daily_usage (user_id, usage_date, input_tokens, output_tokens, cached_tokens, estimated_usd)
	          VALUES (?, ?, ?, ?, ?, ?)
	          ON DUPLICATE KEY UPDATE
	            input_tokens = input_tokens + VALUES(input_tokens),
	            output_tokens = output_tokens + VALUES(output_tokens),
	            cached_tokens = cached_tokens + VALUES(cached_tokens),
	            estimated_usd = estimated_usd + VALUES(estimated_usd)`
	_, err := s.db.ExecContext(ctx, query, userID, dateIST, inputTokens, outputTokens, cachedTokens, costUSD)
	return err
}

// SavePendingApproval persists a confirmation card to TiDB so it survives restarts.
func (s *Store) SavePendingApproval(ctx context.Context, action *sentinel.PendingAction) error {
	paramsJSON, _ := json.Marshal(action.Params)
	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		s.inMemoryAppr[action.ShortCode] = action
		return nil
	}

	query := `INSERT INTO duit_approvals (short_code, token_hash, user_id, tool_name, params, expires_at, consumed, outbound_msg_id, trust_tainted)
	          VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
	          ON DUPLICATE KEY UPDATE
	            token_hash = VALUES(token_hash),
	            params = VALUES(params),
	            expires_at = VALUES(expires_at),
	            consumed = VALUES(consumed),
	            outbound_msg_id = VALUES(outbound_msg_id),
	            trust_tainted = VALUES(trust_tainted)`
	_, err := s.db.ExecContext(ctx, query, action.ShortCode, action.TokenHash, action.UserID, action.ToolName, string(paramsJSON), action.ExpiresAt, action.Consumed, action.OutboundMsgID, action.TrustTainted)
	return err
}

// LoadActiveApprovals loads unexpired, unconsumed pending confirmations so confirmation cards survive restarts.
func (s *Store) LoadActiveApprovals(ctx context.Context) ([]*sentinel.PendingAction, error) {
	now := time.Now()
	if s.db == nil {
		s.inMemoryMu.RLock()
		defer s.inMemoryMu.RUnlock()
		var out []*sentinel.PendingAction
		for _, act := range s.inMemoryAppr {
			if act != nil && !act.Consumed && now.Before(act.ExpiresAt) {
				cp := *act
				out = append(out, &cp)
			}
		}
		return out, nil
	}

	rows, err := s.db.QueryContext(ctx,
		`SELECT short_code, token_hash, user_id, tool_name, params, expires_at, COALESCE(outbound_msg_id, ''), trust_tainted, created_at
		 FROM duit_approvals
		 WHERE consumed = FALSE AND expires_at > NOW()
		 ORDER BY created_at ASC LIMIT 200`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []*sentinel.PendingAction
	for rows.Next() {
		var act sentinel.PendingAction
		var paramsStr string
		var rawExpires, rawCreated interface{}
		if err := rows.Scan(&act.ShortCode, &act.TokenHash, &act.UserID, &act.ToolName, &paramsStr, &rawExpires, &act.OutboundMsgID, &act.TrustTainted, &rawCreated); err != nil {
			continue
		}
		act.ExpiresAt = parseFlexibleTime(rawExpires)
		act.CreatedAt = parseFlexibleTime(rawCreated)
		_ = json.Unmarshal([]byte(paramsStr), &act.Params)
		if !act.ExpiresAt.IsZero() && now.Before(act.ExpiresAt) {
			out = append(out, &act)
		}
	}
	return out, rows.Err()
}

// GetUserDigest retrieves the user's rolling digest and turn count since last update.
func (s *Store) GetUserDigest(ctx context.Context, userID string) (string, int, error) {
	if s.db == nil {
		s.inMemoryMu.RLock()
		defer s.inMemoryMu.RUnlock()
		if d, ok := s.inMemoryDigests[userID]; ok {
			return d.Digest, d.TurnsSinceUpdate, nil
		}
		return "", 0, nil
	}

	var digest string
	var turns int
	query := "SELECT digest, turns_since_update FROM duit_user_digests WHERE user_id = ? LIMIT 1"
	err := s.db.QueryRowContext(ctx, query, userID).Scan(&digest, &turns)
	if err == sql.ErrNoRows {
		return "", 0, nil
	}
	if err != nil {
		return "", 0, err
	}
	return digest, turns, nil
}

// IncrementDigestTurnCount atomically increments the turn count since the last digest refresh.
func (s *Store) IncrementDigestTurnCount(ctx context.Context, userID string) (int, error) {
	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		d, ok := s.inMemoryDigests[userID]
		if !ok {
			d = &UserDigest{Digest: "", TurnsSinceUpdate: 0, UpdatedAt: time.Now()}
			s.inMemoryDigests[userID] = d
		}
		d.TurnsSinceUpdate++
		return d.TurnsSinceUpdate, nil
	}

	query := `INSERT INTO duit_user_digests (user_id, digest, turns_since_update, updated_at)
	          VALUES (?, '', 1, NOW())
	          ON DUPLICATE KEY UPDATE turns_since_update = turns_since_update + 1`
	_, err := s.db.ExecContext(ctx, query, userID)
	if err != nil {
		return 0, err
	}

	var count int
	err = s.db.QueryRowContext(ctx, "SELECT turns_since_update FROM duit_user_digests WHERE user_id = ? LIMIT 1", userID).Scan(&count)
	return count, err
}

// SaveUserDigest saves or updates the synthesized rolling digest and resets the turn counter to 0.
func (s *Store) SaveUserDigest(ctx context.Context, userID string, digest string) error {
	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		s.inMemoryDigests[userID] = &UserDigest{
			Digest:           digest,
			TurnsSinceUpdate: 0,
			UpdatedAt:        time.Now(),
		}
		return nil
	}

	query := `INSERT INTO duit_user_digests (user_id, digest, turns_since_update, updated_at)
	          VALUES (?, ?, 0, NOW())
	          ON DUPLICATE KEY UPDATE digest = VALUES(digest), turns_since_update = 0, updated_at = NOW()`
	_, err := s.db.ExecContext(ctx, query, userID, digest)
	return err
}

// ConsumeApproval atomically consumes a pending confirmation in TiDB.
func (s *Store) ConsumeApproval(ctx context.Context, userID, shortCode string) (*sentinel.PendingAction, error) {
	shortCode = strings.ToUpper(shortCode)
	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		action, exists := s.inMemoryAppr[shortCode]
		if !exists || action.Consumed {
			return nil, sentinel.ErrConfirmationNotFound
		}
		if action.UserID != userID {
			return nil, sentinel.ErrUserMismatch
		}
		if time.Now().After(action.ExpiresAt) {
			delete(s.inMemoryAppr, shortCode)
			return nil, sentinel.ErrConfirmationExpired
		}
		action.Consumed = true
		delete(s.inMemoryAppr, shortCode)
		return action, nil
	}

	var tokenHash, toolName, paramsStr string
	var rawExpires interface{}
	var consumed bool

	query := "SELECT token_hash, tool_name, params, expires_at, consumed FROM duit_approvals WHERE short_code = ? AND user_id = ? LIMIT 1"
	err := s.db.QueryRowContext(ctx, query, shortCode, userID).Scan(&tokenHash, &toolName, &paramsStr, &rawExpires, &consumed)
	if err == sql.ErrNoRows {
		return nil, sentinel.ErrConfirmationNotFound
	}
	if err != nil {
		return nil, err
	}
	if consumed {
		return nil, sentinel.ErrConfirmationNotFound
	}

	expiresAt := parseFlexibleTime(rawExpires)
	if !expiresAt.IsZero() && time.Now().After(expiresAt) {
		return nil, sentinel.ErrConfirmationExpired
	}

	// Atomically mark consumed
	updateQuery := "UPDATE duit_approvals SET consumed = TRUE WHERE short_code = ? AND user_id = ? AND consumed = FALSE"
	res, err := s.db.ExecContext(ctx, updateQuery, shortCode, userID)
	if err != nil {
		return nil, err
	}
	rows, _ := res.RowsAffected()
	if rows == 0 {
		return nil, sentinel.ErrConfirmationNotFound
	}

	var params map[string]interface{}
	_ = json.Unmarshal([]byte(paramsStr), &params)

	return &sentinel.PendingAction{
		ShortCode: shortCode,
		TokenHash: tokenHash,
		UserID:    userID,
		ToolName:  toolName,
		Params:    params,
		ExpiresAt: expiresAt,
		Consumed:  true,
	}, nil
}

// CancelUserApprovals marks all pending approvals cancelled for a user in TiDB.
func (s *Store) CancelUserApprovals(ctx context.Context, userID string) error {
	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		for k, act := range s.inMemoryAppr {
			if act.UserID == userID {
				delete(s.inMemoryAppr, k)
			}
		}
		return nil
	}

	query := "UPDATE duit_approvals SET consumed = TRUE WHERE user_id = ? AND consumed = FALSE"
	_, err := s.db.ExecContext(ctx, query, userID)
	return err
}

// SaveVaultToken stores an encrypted OAuth token in TiDB.
func (s *Store) SaveVaultToken(ctx context.Context, userID, provider, encryptedToken string) error {
	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		s.inMemoryTokens[fmt.Sprintf("%s:%s", userID, provider)] = encryptedToken
		return nil
	}

	query := `INSERT INTO duit_vault_tokens (user_id, provider, encrypted_token)
	          VALUES (?, ?, ?)
	          ON DUPLICATE KEY UPDATE encrypted_token = VALUES(encrypted_token), updated_at = NOW()`
	_, err := s.db.ExecContext(ctx, query, userID, provider, encryptedToken)
	return err
}

// GetVaultToken retrieves an encrypted OAuth token from TiDB.
func (s *Store) GetVaultToken(ctx context.Context, userID, provider string) (string, error) {
	if s.db == nil {
		s.inMemoryMu.RLock()
		defer s.inMemoryMu.RUnlock()
		token, exists := s.inMemoryTokens[fmt.Sprintf("%s:%s", userID, provider)]
		if !exists {
			return "", sql.ErrNoRows
		}
		return token, nil
	}

	var encryptedToken string
	query := "SELECT encrypted_token FROM duit_vault_tokens WHERE user_id = ? AND provider = ? LIMIT 1"
	err := s.db.QueryRowContext(ctx, query, userID, provider).Scan(&encryptedToken)
	return encryptedToken, err
}

// GetConnectedProviders returns the set of OAuth providers with stored tokens for a user.
func (s *Store) GetConnectedProviders(ctx context.Context, userID string) (map[string]bool, error) {
	connected := make(map[string]bool)
	if userID == "" {
		return connected, nil
	}
	if s.db == nil {
		prefix := userID + ":"
		s.inMemoryMu.RLock()
		defer s.inMemoryMu.RUnlock()
		for k, v := range s.inMemoryTokens {
			if strings.HasPrefix(k, prefix) && v != "" {
				prov := strings.TrimPrefix(k, prefix)
				if prov != "" {
					connected[prov] = true
				}
			}
		}
		return connected, nil
	}

	rows, err := s.db.QueryContext(ctx, "SELECT provider FROM duit_vault_tokens WHERE user_id = ?", userID)
	if err != nil {
		return connected, err
	}
	defer rows.Close()
	for rows.Next() {
		var prov string
		if err := rows.Scan(&prov); err == nil && prov != "" {
			connected[strings.ToLower(strings.TrimSpace(prov))] = true
		}
	}
	return connected, rows.Err()
}

// SaveConversationTurn persists a chat turn in TiDB.
func (s *Store) SaveConversationTurn(ctx context.Context, userID, role, content string) error {
	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		s.inMemoryTurns[userID] = append(s.inMemoryTurns[userID], ConversationTurn{Role: role, Content: content})
		return nil
	}

	query := "INSERT INTO duit_conversation_turns (user_id, role, content) VALUES (?, ?, ?)"
	_, err := s.db.ExecContext(ctx, query, userID, role, content)
	return err
}

// GetRecentConversationTurns retrieves the latest turns in chronological order (oldest to newest).
func (s *Store) GetRecentConversationTurns(ctx context.Context, userID string, limit int) ([]ConversationTurn, error) {
	if limit <= 0 {
		limit = 12
	}

	if s.db == nil {
		s.inMemoryMu.RLock()
		defer s.inMemoryMu.RUnlock()
		turns := s.inMemoryTurns[userID]
		if len(turns) == 0 {
			return nil, nil
		}
		if len(turns) > limit {
			turns = turns[len(turns)-limit:]
		}
		result := make([]ConversationTurn, len(turns))
		copy(result, turns)
		return result, nil
	}

	query := "SELECT role, content FROM duit_conversation_turns WHERE user_id = ? ORDER BY id DESC LIMIT ?"
	rows, err := s.db.QueryContext(ctx, query, userID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var descTurns []ConversationTurn
	for rows.Next() {
		var t ConversationTurn
		if err := rows.Scan(&t.Role, &t.Content); err != nil {
			return nil, err
		}
		descTurns = append(descTurns, t)
	}

	// Reverse to chronological order (oldest first)
	n := len(descTurns)
	chronological := make([]ConversationTurn, n)
	for i, t := range descTurns {
		chronological[n-1-i] = t
	}

	return chronological, nil
}

// CreateOAuthLink generates a 32-byte secure random link token mapped to user_id and scope tier.
// The raw token is sent to the user in WhatsApp (?t=<token>); only its SHA-256 hash is persisted.
func (s *Store) CreateOAuthLink(ctx context.Context, userID, provider, scopeTier string) (string, error) {
	if scopeTier == "" {
		scopeTier = "core"
	}
	b := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, b); err != nil {
		return "", err
	}
	rawToken := hex.EncodeToString(b)
	h := sha256.Sum256([]byte(rawToken))
	tokenHash := hex.EncodeToString(h[:])
	expiresAt := time.Now().UTC().Add(10 * time.Minute)

	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		s.inMemoryOAuth[tokenHash] = &OAuthStateRecord{
			TokenHash: tokenHash,
			UserID:    userID,
			Provider:  provider,
			ScopeTier: scopeTier,
			ExpiresAt: expiresAt,
			Used:      false,
			CreatedAt: time.Now().UTC(),
		}
		return rawToken, nil
	}

	query := `INSERT INTO duit_oauth_states (token_hash, user_id, provider, scope_tier, expires_at, used)
	          VALUES (?, ?, ?, ?, ?, FALSE)
	          ON DUPLICATE KEY UPDATE user_id=VALUES(user_id), provider=VALUES(provider), scope_tier=VALUES(scope_tier), expires_at=VALUES(expires_at), used=FALSE`
	_, err := s.db.ExecContext(ctx, query, tokenHash, userID, provider, scopeTier, expiresAt.UTC())
	if err != nil {
		return "", fmt.Errorf("failed to create oauth link in tidb: %w", err)
	}
	return rawToken, nil
}

// ResolveOAuthLink validates that the link token exists, matches provider, is unused, and has not expired (10-minute TTL).
// It returns (userID, scopeTier, nil) without marking the link used, allowing preview engines and user clicks
// within the 10-minute window, while single-use consumption is strictly enforced on the OAuth state at callback.
func (s *Store) ResolveOAuthLink(ctx context.Context, rawToken, provider string) (userID, scopeTier string, err error) {
	h := sha256.Sum256([]byte(rawToken))
	tokenHash := hex.EncodeToString(h[:])

	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		rec, exists := s.inMemoryOAuth[tokenHash]
		if !exists || rec.Provider != provider {
			return "", "", ErrOAuthLinkInvalid
		}
		if rec.Used {
			return "", "", ErrOAuthLinkUsed
		}
		if time.Now().After(rec.ExpiresAt) {
			return "", "", ErrOAuthLinkExpired
		}
		return rec.UserID, rec.ScopeTier, nil
	}

	var uid, tier string
	var rawExpires interface{}
	query := "SELECT user_id, scope_tier, expires_at FROM duit_oauth_states WHERE token_hash = ? AND provider = ? AND used = FALSE AND expires_at > NOW() LIMIT 1"
	err = s.db.QueryRowContext(ctx, query, tokenHash, provider).Scan(&uid, &tier, &rawExpires)
	if err == sql.ErrNoRows {
		return "", "", ErrOAuthLinkInvalid
	}
	if err != nil {
		return "", "", err
	}

	expiresAt := parseFlexibleTime(rawExpires)
	if !expiresAt.IsZero() && time.Now().After(expiresAt) {
		return "", "", ErrOAuthLinkExpired
	}

	return uid, tier, nil
}

// ConsumeOAuthLink validates the link token hash, checks expiry, and atomically marks it used.
// Returns the resolved user_id and scope_tier. Prevents account fixation attacks.
func (s *Store) ConsumeOAuthLink(ctx context.Context, rawToken, provider string) (userID, scopeTier string, err error) {
	h := sha256.Sum256([]byte(rawToken))
	tokenHash := hex.EncodeToString(h[:])

	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		rec, exists := s.inMemoryOAuth[tokenHash]
		if !exists || rec.Provider != provider {
			return "", "", ErrOAuthLinkInvalid
		}
		if rec.Used {
			return "", "", ErrOAuthLinkUsed
		}
		if time.Now().After(rec.ExpiresAt) {
			return "", "", ErrOAuthLinkExpired
		}
		rec.Used = true
		return rec.UserID, rec.ScopeTier, nil
	}

	var uid, tier string
	var rawExpires interface{}
	var used bool
	query := "SELECT user_id, scope_tier, expires_at, used FROM duit_oauth_states WHERE token_hash = ? AND provider = ? LIMIT 1"
	err = s.db.QueryRowContext(ctx, query, tokenHash, provider).Scan(&uid, &tier, &rawExpires, &used)
	if err == sql.ErrNoRows {
		return "", "", ErrOAuthLinkInvalid
	}
	if err != nil {
		return "", "", err
	}
	if used {
		return "", "", ErrOAuthLinkUsed
	}

	expiresAt := parseFlexibleTime(rawExpires)
	if !expiresAt.IsZero() && time.Now().After(expiresAt) {
		return "", "", ErrOAuthLinkExpired
	}

	updateQuery := "UPDATE duit_oauth_states SET used = TRUE WHERE token_hash = ? AND provider = ? AND used = FALSE"
	res, err := s.db.ExecContext(ctx, updateQuery, tokenHash, provider)
	if err != nil {
		return "", "", err
	}
	rows, _ := res.RowsAffected()
	if rows == 0 {
		return "", "", ErrOAuthLinkUsed
	}

	return uid, tier, nil
}

const mobilePairingAlphabet = "23456789ABCDEFGHJKLMNPQRSTUVWXYZ"

// CreateMobilePairingCode generates a single-use 8-character code (XXXX-XXXX, 10-minute TTL)
// for pairing the DUIT Android app via WhatsApp without exposing server admin secrets.
func (s *Store) CreateMobilePairingCode(ctx context.Context, userID string) (string, error) {
	if strings.TrimSpace(userID) == "" {
		return "", fmt.Errorf("user_id required")
	}
	var raw [8]byte
	buf := make([]byte, 8)
	if _, err := io.ReadFull(rand.Reader, buf); err != nil {
		return "", err
	}
	for i := 0; i < 8; i++ {
		raw[i] = mobilePairingAlphabet[int(buf[i])%len(mobilePairingAlphabet)]
	}
	cleanCode := string(raw[:])
	formatted := cleanCode[:4] + "-" + cleanCode[4:]

	h := sha256.Sum256([]byte(cleanCode))
	tokenHash := hex.EncodeToString(h[:])
	expiresAt := time.Now().UTC().Add(10 * time.Minute)

	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		s.inMemoryOAuth[tokenHash] = &OAuthStateRecord{
			TokenHash: tokenHash,
			UserID:    userID,
			Provider:  "mobile_app",
			ScopeTier: "mobile",
			ExpiresAt: expiresAt,
			Used:      false,
			CreatedAt: time.Now().UTC(),
		}
		return formatted, nil
	}

	query := `INSERT INTO duit_oauth_states (token_hash, user_id, provider, scope_tier, expires_at, used)
	          VALUES (?, ?, 'mobile_app', 'mobile', ?, FALSE)
	          ON DUPLICATE KEY UPDATE user_id=VALUES(user_id), provider=VALUES(provider), scope_tier=VALUES(scope_tier), expires_at=VALUES(expires_at), used=FALSE`
	if _, err := s.db.ExecContext(ctx, query, tokenHash, userID, expiresAt.UTC()); err != nil {
		return "", fmt.Errorf("failed to create mobile pairing code in tidb: %w", err)
	}
	return formatted, nil
}

// ConsumeMobilePairingCode validates and atomically consumes a single-use /app-code pairing code.
func (s *Store) ConsumeMobilePairingCode(ctx context.Context, rawCode string) (string, error) {
	cleaned := strings.ToUpper(strings.TrimSpace(rawCode))
	cleaned = strings.ReplaceAll(cleaned, "-", "")
	cleaned = strings.ReplaceAll(cleaned, " ", "")
	if len(cleaned) != 8 {
		return "", ErrOAuthLinkInvalid
	}
	uid, _, err := s.ConsumeOAuthLink(ctx, cleaned, "mobile_app")
	return uid, err
}

func parseFlexibleTime(val interface{}) time.Time {
	switch v := val.(type) {
	case time.Time:
		return v
	case []byte:
		return parseTimeString(string(v))
	case string:
		return parseTimeString(v)
	}
	return time.Time{}
}

func parseTimeString(s string) time.Time {
	layouts := []string{
		"2006-01-02 15:04:05",
		time.RFC3339,
		"2006-01-02T15:04:05",
		"2006-01-02 15:04:05.999999",
	}
	for _, l := range layouts {
		if t, err := time.Parse(l, s); err == nil {
			return t
		}
	}
	return time.Time{}
}

// CreateOAuthState generates an OAuth CSRF state parameter for Google/LinkedIn callbacks.
// scopeTier defaults to "core" if omitted.
func (s *Store) CreateOAuthState(ctx context.Context, userID, provider string, scopeTier ...string) (string, error) {
	tier := "core"
	if len(scopeTier) > 0 && scopeTier[0] != "" {
		tier = scopeTier[0]
	}
	return s.CreateOAuthLink(ctx, userID, provider, tier)
}

// ValidateAndConsumeOAuthState validates the CSRF state parameter in OAuth callbacks.
// Returns the resolved userID, scopeTier, and error.
func (s *Store) ValidateAndConsumeOAuthState(ctx context.Context, rawState, provider string) (userID, scopeTier string, err error) {
	uid, tier, err := s.ConsumeOAuthLink(ctx, rawState, provider)
	if err != nil {
		if errors.Is(err, ErrOAuthLinkInvalid) {
			return "", "", ErrOAuthStateNotFound
		}
		if errors.Is(err, ErrOAuthLinkExpired) {
			return "", "", ErrOAuthStateExpired
		}
		if errors.Is(err, ErrOAuthLinkUsed) {
			return "", "", ErrOAuthStateUsed
		}
		return "", "", err
	}
	return uid, tier, nil
}

// CreateScheduledTask inserts a scheduled task.
func (s *Store) CreateScheduledTask(ctx context.Context, task *ScheduledTask) error {
	if task.ID == "" {
		b := make([]byte, 16)
		_, _ = rand.Read(b)
		task.ID = fmt.Sprintf("task_%s", hex.EncodeToString(b))
	}
	if task.CreatedAt.IsZero() {
		task.CreatedAt = time.Now()
	}
	task.DueAt = task.DueAt.UTC()
	task.CreatedAt = task.CreatedAt.UTC()
	if task.Status == "" {
		task.Status = "PENDING"
	}

	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		s.inMemoryTasks[task.ID] = task
		return nil
	}

	query := `INSERT INTO duit_scheduled_tasks (id, user_id, title, due_at, repeat_rule, status, retry_count, last_error, created_at)
	          VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
	          ON DUPLICATE KEY UPDATE repeat_rule = VALUES(repeat_rule)`
	_, err := s.db.ExecContext(ctx, query, task.ID, task.UserID, task.Title, task.DueAt, task.RepeatRule, task.Status, task.RetryCount, task.LastError, task.CreatedAt)
	return err
}

// GetDueScheduledTasks fetches all PENDING tasks where due_at <= now.
func (s *Store) GetDueScheduledTasks(ctx context.Context, targetTime ...time.Time) ([]*ScheduledTask, error) {
	now := time.Now()
	if len(targetTime) > 0 && !targetTime[0].IsZero() {
		now = targetTime[0]
	}
	if s.db == nil {
		s.inMemoryMu.RLock()
		defer s.inMemoryMu.RUnlock()
		var due []*ScheduledTask
		for _, t := range s.inMemoryTasks {
			if t.Status == "PENDING" && (t.DueAt.Before(now) || t.DueAt.Equal(now)) {
				taskCopy := *t
				due = append(due, &taskCopy)
			}
		}
		return due, nil
	}

	query := `SELECT id, user_id, title, due_at, repeat_rule, status, retry_count, COALESCE(last_error, ''), created_at
	          FROM duit_scheduled_tasks
	          WHERE status = 'PENDING' AND due_at <= ?
	          ORDER BY due_at ASC
	          LIMIT 50`
	rows, err := s.db.QueryContext(ctx, query, now.UTC())
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var tasks []*ScheduledTask
	for rows.Next() {
		var t ScheduledTask
		var rawDue, rawCreated interface{}
		var repRule sql.NullString
		if err := rows.Scan(&t.ID, &t.UserID, &t.Title, &rawDue, &repRule, &t.Status, &t.RetryCount, &t.LastError, &rawCreated); err != nil {
			return nil, err
		}
		t.DueAt = parseFlexibleTime(rawDue)
		t.CreatedAt = parseFlexibleTime(rawCreated)
		if repRule.Valid {
			t.RepeatRule = repRule.String
		}
		tasks = append(tasks, &t)
	}
	return tasks, rows.Err()
}

// ClaimScheduledTask atomically moves a PENDING task to SENDING so overlapping ticks never double-send.
func (s *Store) ClaimScheduledTask(ctx context.Context, taskID string) (bool, error) {
	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		t, ok := s.inMemoryTasks[taskID]
		if !ok || t.Status != "PENDING" {
			return false, nil
		}
		t.Status = "SENDING"
		return true, nil
	}

	res, err := s.db.ExecContext(ctx,
		"UPDATE duit_scheduled_tasks SET status = 'SENDING' WHERE id = ? AND status = 'PENDING'", taskID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// RescheduleTaskAfterFailure records a failed delivery attempt with exponential backoff.
func (s *Store) RescheduleTaskAfterFailure(ctx context.Context, taskID, errMsg string, nextDue time.Time, final bool) error {
	status := "PENDING"
	if final {
		status = "FAILED"
	}
	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		if t, ok := s.inMemoryTasks[taskID]; ok {
			t.Status = status
			t.RetryCount++
			t.LastError = errMsg
			t.DueAt = nextDue.UTC()
		}
		return nil
	}

	_, err := s.db.ExecContext(ctx,
		`UPDATE duit_scheduled_tasks
		 SET status = ?, retry_count = retry_count + 1, last_error = ?, due_at = ?
		 WHERE id = ?`,
		status, errMsg, nextDue.UTC(), taskID)
	return err
}

// MarkTaskCompleted marks a task as COMPLETED.
func (s *Store) MarkTaskCompleted(ctx context.Context, taskID string) error {
	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		if t, ok := s.inMemoryTasks[taskID]; ok {
			t.Status = "COMPLETED"
		}
		return nil
	}

	query := "UPDATE duit_scheduled_tasks SET status = 'COMPLETED' WHERE id = ?"
	_, err := s.db.ExecContext(ctx, query, taskID)
	return err
}

// UpdateTaskDue advances due_at for repeating tasks.
func (s *Store) UpdateTaskDue(ctx context.Context, taskID string, nextDue time.Time) error {
	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		if t, ok := s.inMemoryTasks[taskID]; ok {
			t.DueAt = nextDue
			t.Status = "PENDING"
		}
		return nil
	}

	query := "UPDATE duit_scheduled_tasks SET due_at = ?, status = 'PENDING' WHERE id = ?"
	_, err := s.db.ExecContext(ctx, query, nextDue, taskID)
	return err
}

// UpdateScheduledTask updates title, due_at, repeat_rule of an existing pending task.
func (s *Store) UpdateScheduledTask(ctx context.Context, task *ScheduledTask) error {
	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		if t, ok := s.inMemoryTasks[task.ID]; ok {
			t.Title = task.Title
			t.DueAt = task.DueAt
			t.RepeatRule = task.RepeatRule
			t.Status = "PENDING"
		}
		return nil
	}

	query := "UPDATE duit_scheduled_tasks SET title = ?, due_at = ?, repeat_rule = ?, status = 'PENDING' WHERE id = ?"
	_, err := s.db.ExecContext(ctx, query, task.Title, task.DueAt, task.RepeatRule, task.ID)
	return err
}

// ListScheduledTasks returns non-completed tasks for a user.
func (s *Store) ListScheduledTasks(ctx context.Context, userID string) ([]*ScheduledTask, error) {
	if s.db == nil {
		s.inMemoryMu.RLock()
		defer s.inMemoryMu.RUnlock()
		var res []*ScheduledTask
		for _, t := range s.inMemoryTasks {
			if t.UserID == userID && t.Status == "PENDING" {
				taskCopy := *t
				res = append(res, &taskCopy)
			}
		}
		return res, nil
	}

	query := `SELECT id, user_id, title, due_at, repeat_rule, status, retry_count, COALESCE(last_error, ''), created_at
	          FROM duit_scheduled_tasks
	          WHERE user_id = ? AND status = 'PENDING'
	          ORDER BY due_at ASC`
	rows, err := s.db.QueryContext(ctx, query, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var tasks []*ScheduledTask
	for rows.Next() {
		var t ScheduledTask
		var rawDue, rawCreated interface{}
		var repRule sql.NullString
		if err := rows.Scan(&t.ID, &t.UserID, &t.Title, &rawDue, &repRule, &t.Status, &t.RetryCount, &t.LastError, &rawCreated); err != nil {
			return nil, err
		}
		t.DueAt = parseFlexibleTime(rawDue)
		t.CreatedAt = parseFlexibleTime(rawCreated)
		if repRule.Valid {
			t.RepeatRule = repRule.String
		}
		tasks = append(tasks, &t)
	}
	return tasks, rows.Err()
}

// CreateCommitment inserts an open commitment.
func (s *Store) CreateCommitment(ctx context.Context, comm *Commitment) error {
	if comm.ID == "" {
		b := make([]byte, 16)
		_, _ = rand.Read(b)
		comm.ID = fmt.Sprintf("comm_%s", hex.EncodeToString(b))
	}
	if comm.NagMin <= 0 {
		comm.NagMin = 60
	}
	if comm.MaxNags <= 0 {
		comm.MaxNags = 3
	}
	if comm.Status == "" {
		comm.Status = "OPEN"
	}
	if comm.CreatedAt.IsZero() {
		comm.CreatedAt = time.Now().UTC()
	}
	if comm.LastNagAt.IsZero() {
		comm.LastNagAt = time.Now().UTC()
	}
	if comm.NextNagAt.IsZero() {
		comm.NextNagAt = comm.DueAt
	}
	if strings.TrimSpace(comm.SourceType) == "" {
		comm.SourceType = "explicit"
	}
	if strings.TrimSpace(comm.TriggerClass) == "" {
		comm.TriggerClass = "due_commitment"
	}
	if strings.TrimSpace(comm.ReminderPolicy) == "" {
		comm.ReminderPolicy = "at_due"
	}

	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		cCopy := *comm
		cCopy.DueAt = cCopy.DueAt.UTC()
		cCopy.LastNagAt = cCopy.LastNagAt.UTC()
		cCopy.NextNagAt = cCopy.NextNagAt.UTC()
		cCopy.CreatedAt = cCopy.CreatedAt.UTC()
		s.inMemoryComms[comm.ID] = &cCopy
		return nil
	}

	query := `INSERT INTO duit_commitments (id, user_id, summary, due_at, nag_min, nag_count, last_nag_at, next_nag_at, ack_required, max_nags, status, context_summary, source_type, trigger_class, dismiss_count, reminder_policy, created_at)
	          VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	_, err := s.db.ExecContext(ctx, query,
		comm.ID, comm.UserID, comm.Summary,
		comm.DueAt.UTC(), comm.NagMin, comm.NagCount,
		comm.LastNagAt.UTC(), comm.NextNagAt.UTC(),
		comm.AckRequired, comm.MaxNags, comm.Status,
		comm.ContextSummary, comm.SourceType, comm.TriggerClass, comm.DismissCount, comm.ReminderPolicy,
		comm.CreatedAt.UTC(),
	)
	return err
}

// GetDueCommitments fetches OPEN commitments where next_nag_at <= now AND nag_count < max_nags.
func (s *Store) GetDueCommitments(ctx context.Context, targetTime ...time.Time) ([]*Commitment, error) {
	now := time.Now().UTC()
	if len(targetTime) > 0 && !targetTime[0].IsZero() {
		now = targetTime[0].UTC()
	}
	if s.db == nil {
		s.inMemoryMu.RLock()
		defer s.inMemoryMu.RUnlock()
		var due []*Commitment
		for _, c := range s.inMemoryComms {
			if c.Status != "OPEN" {
				continue
			}
			maxNags := c.MaxNags
			if maxNags <= 0 {
				maxNags = 3
			}
			if c.NagCount >= maxNags {
				continue
			}
			nextNag := c.NextNagAt
			if nextNag.IsZero() {
				nextNag = c.DueAt
			}
			if !nextNag.After(now) {
				cCopy := *c
				due = append(due, &cCopy)
			}
		}
		return due, nil
	}

	query := `SELECT id, user_id, summary, due_at, nag_min, nag_count, last_nag_at, COALESCE(next_nag_at, due_at), COALESCE(ack_required, TRUE), COALESCE(max_nags, 3), status, COALESCE(context_summary, ''), COALESCE(source_type, 'explicit'), COALESCE(trigger_class, 'due_commitment'), COALESCE(dismiss_count, 0), COALESCE(reminder_policy, 'at_due'), created_at
	          FROM duit_commitments
	          WHERE status = 'OPEN' AND COALESCE(next_nag_at, due_at) <= ? AND nag_count < COALESCE(max_nags, 3)`
	rows, err := s.db.QueryContext(ctx, query, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var comms []*Commitment
	for rows.Next() {
		var c Commitment
		var rawDue, rawLastNag, rawNextNag, rawCreated interface{}
		if err := rows.Scan(&c.ID, &c.UserID, &c.Summary, &rawDue, &c.NagMin, &c.NagCount, &rawLastNag, &rawNextNag, &c.AckRequired, &c.MaxNags, &c.Status, &c.ContextSummary, &c.SourceType, &c.TriggerClass, &c.DismissCount, &c.ReminderPolicy, &rawCreated); err != nil {
			return nil, err
		}
		c.DueAt = parseFlexibleTime(rawDue)
		c.LastNagAt = parseFlexibleTime(rawLastNag)
		c.NextNagAt = parseFlexibleTime(rawNextNag)
		c.CreatedAt = parseFlexibleTime(rawCreated)
		comms = append(comms, &c)
	}
	return comms, rows.Err()
}

// UpdateCommitmentNag increments nag_count and persists last_nag_at and next_nag_at.
func (s *Store) UpdateCommitmentNag(ctx context.Context, id string, lastNagAt time.Time, count int, nextNagAt ...time.Time) error {
	lastUTC := lastNagAt.UTC()
	var explicitNext time.Time
	if len(nextNagAt) > 0 && !nextNagAt[0].IsZero() {
		explicitNext = nextNagAt[0].UTC()
	}

	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		if c, ok := s.inMemoryComms[id]; ok {
			c.LastNagAt = lastUTC
			c.NagCount = count
			if !explicitNext.IsZero() {
				c.NextNagAt = explicitNext
			} else {
				nagMin := c.NagMin
				if nagMin <= 0 {
					nagMin = 60
				}
				c.NextNagAt = lastUTC.Add(time.Duration(nagMin) * time.Minute)
			}
		}
		return nil
	}

	if !explicitNext.IsZero() {
		query := "UPDATE duit_commitments SET last_nag_at = ?, nag_count = ?, next_nag_at = ? WHERE id = ?"
		_, err := s.db.ExecContext(ctx, query, lastUTC, count, explicitNext, id)
		return err
	}
	query := "UPDATE duit_commitments SET last_nag_at = ?, nag_count = ?, next_nag_at = DATE_ADD(?, INTERVAL nag_min MINUTE) WHERE id = ?"
	_, err := s.db.ExecContext(ctx, query, lastUTC, count, lastUTC, id)
	return err
}

// UpdateCommitment updates summary, due_at, nag_min, next_nag_at of an existing open commitment.
func (s *Store) UpdateCommitment(ctx context.Context, comm *Commitment) error {
	nextNag := comm.NextNagAt
	if nextNag.IsZero() {
		nextNag = comm.DueAt
	}
	maxNags := comm.MaxNags
	if maxNags <= 0 {
		maxNags = 10
	}
	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		if c, ok := s.inMemoryComms[comm.ID]; ok {
			c.Summary = comm.Summary
			c.DueAt = comm.DueAt.UTC()
			c.NagMin = comm.NagMin
			c.NextNagAt = nextNag.UTC()
			c.AckRequired = comm.AckRequired
			c.MaxNags = maxNags
			c.Status = "OPEN"
		}
		return nil
	}

	query := "UPDATE duit_commitments SET summary = ?, due_at = ?, nag_min = ?, next_nag_at = ?, ack_required = ?, max_nags = ?, status = 'OPEN' WHERE id = ?"
	_, err := s.db.ExecContext(ctx, query, comm.Summary, comm.DueAt.UTC(), comm.NagMin, nextNag.UTC(), comm.AckRequired, maxNags, comm.ID)
	return err
}

// DismissCommitment marks a commitment as DISMISSED.
func (s *Store) DismissCommitment(ctx context.Context, id, userID string) error {
	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		if c, ok := s.inMemoryComms[id]; ok {
			if c.UserID == userID || userID == "" {
				c.Status = "DISMISSED"
			}
		}
		return nil
	}

	var query string
	var args []interface{}
	if userID != "" {
		query = "UPDATE duit_commitments SET status = 'DISMISSED' WHERE id = ? AND user_id = ?"
		args = []interface{}{id, userID}
	} else {
		query = "UPDATE duit_commitments SET status = 'DISMISSED' WHERE id = ?"
		args = []interface{}{id}
	}
	_, err := s.db.ExecContext(ctx, query, args...)
	return err
}

// CompleteLatestCommitment marks the most recent OPEN commitment for a user as COMPLETED.
func (s *Store) CompleteLatestCommitment(ctx context.Context, userID string) (*Commitment, error) {
	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		var latest *Commitment
		for _, c := range s.inMemoryComms {
			if c.UserID == userID && c.Status == "OPEN" {
				if latest == nil || c.LastNagAt.After(latest.LastNagAt) || (c.LastNagAt.Equal(latest.LastNagAt) && c.CreatedAt.After(latest.CreatedAt)) {
					latest = c
				}
			}
		}
		if latest == nil {
			return nil, nil
		}
		latest.Status = "COMPLETED"
		cCopy := *latest
		return &cCopy, nil
	}

	var c Commitment
	var rawDue, rawLastNag, rawNextNag, rawCreated interface{}
	sel := `SELECT id, user_id, summary, due_at, nag_min, nag_count, last_nag_at, COALESCE(next_nag_at, due_at), COALESCE(ack_required, TRUE), COALESCE(max_nags, 3), status, created_at
	        FROM duit_commitments
	        WHERE user_id = ? AND status = 'OPEN'
	        ORDER BY last_nag_at DESC, created_at DESC LIMIT 1`
	err := s.db.QueryRowContext(ctx, sel, userID).Scan(
		&c.ID, &c.UserID, &c.Summary, &rawDue, &c.NagMin, &c.NagCount,
		&rawLastNag, &rawNextNag, &c.AckRequired, &c.MaxNags, &c.Status, &rawCreated,
	)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	c.DueAt = parseFlexibleTime(rawDue)
	c.LastNagAt = parseFlexibleTime(rawLastNag)
	c.NextNagAt = parseFlexibleTime(rawNextNag)
	c.CreatedAt = parseFlexibleTime(rawCreated)

	if _, err := s.db.ExecContext(ctx, "UPDATE duit_commitments SET status = 'COMPLETED' WHERE id = ? AND user_id = ?", c.ID, userID); err != nil {
		return nil, err
	}
	c.Status = "COMPLETED"
	return &c, nil
}

// CloseAllCommitments marks all OPEN commitments for a user as COMPLETED so stale nags stop cleanly.
func (s *Store) CloseAllCommitments(ctx context.Context, userID string) (int64, error) {
	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		var closed int64
		for _, c := range s.inMemoryComms {
			if c.UserID == userID && c.Status == "OPEN" {
				c.Status = "COMPLETED"
				closed++
			}
		}
		return closed, nil
	}
	res, err := s.db.ExecContext(ctx, "UPDATE duit_commitments SET status = 'COMPLETED' WHERE user_id = ? AND status = 'OPEN'", userID)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// CleanUserWorkspaceState clears stale commitments, pending tasks, pending approvals,
// conversation turns, memories, digests, feature requests, and proactive markers while
// preserving OAuth Vault tokens and user approval status.
func (s *Store) CleanUserWorkspaceState(ctx context.Context, userID string) error {
	userID = NormalizePhone(userID)
	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		for _, c := range s.inMemoryComms {
			if c.UserID == userID && c.Status == "OPEN" {
				c.Status = "COMPLETED"
			}
		}
		for _, t := range s.inMemoryTasks {
			if t.UserID == userID && t.Status == "PENDING" {
				t.Status = "COMPLETED"
			}
		}
		delete(s.inMemoryTurns, userID)
		delete(s.inMemoryDigests, userID)
		delete(s.inMemoryMemories, userID)
		delete(s.inMemoryFeatures, userID)
		delete(s.inMemoryProfiles, userID)
		delete(s.inMemoryPlans, userID)
		delete(s.inMemoryArtifacts, userID)
		for id, job := range s.inMemoryAgentJobs {
			if job != nil && job.UserID == userID {
				delete(s.inMemoryAgentJobs, id)
			}
		}
		prefix := userID + "|"
		for k := range s.inMemoryMarkers {
			if strings.HasPrefix(k, prefix) {
				delete(s.inMemoryMarkers, k)
			}
		}
		return nil
	}

	stmts := []struct {
		q string
		a []interface{}
	}{
		{"UPDATE duit_commitments SET status = 'COMPLETED' WHERE user_id = ? AND status = 'OPEN'", []interface{}{userID}},
		{"UPDATE duit_scheduled_tasks SET status = 'COMPLETED' WHERE user_id = ? AND status = 'PENDING'", []interface{}{userID}},
		{"UPDATE duit_agent_jobs SET status = 'COMPLETED' WHERE user_id = ? AND status IN ('PENDING','RUNNING','PAUSED')", []interface{}{userID}},
		{"UPDATE duit_approvals SET consumed = TRUE WHERE user_id = ? AND consumed = FALSE", []interface{}{userID}},
		{"DELETE FROM duit_conversation_turns WHERE user_id = ?", []interface{}{userID}},
		{"DELETE FROM duit_user_digests WHERE user_id = ?", []interface{}{userID}},
		{"DELETE FROM duit_user_memories WHERE user_id = ?", []interface{}{userID}},
		{"DELETE FROM duit_feature_requests WHERE user_id = ?", []interface{}{userID}},
		{"DELETE FROM duit_proactive_markers WHERE user_id = ?", []interface{}{userID}},
		{"DELETE FROM duit_user_profile WHERE user_id = ?", []interface{}{userID}},
		{"DELETE FROM duit_workspace_artifacts WHERE user_id = ?", []interface{}{userID}},
		{"UPDATE duit_plans SET status = 'ARCHIVED' WHERE user_id = ? AND status = 'ACTIVE'", []interface{}{userID}},
	}
	for _, st := range stmts {
		if _, err := s.db.ExecContext(ctx, st.q, st.a...); err != nil {
			return err
		}
	}
	return nil
}

// HasFiredTaskToday returns true if the user had a scheduled task completed/fired today in IST.
func (s *Store) HasFiredTaskToday(ctx context.Context, userID string, now time.Time) (bool, error) {
	nowIST := now.In(sentinel.LocIST)
	dayStartUTC := time.Date(nowIST.Year(), nowIST.Month(), nowIST.Day(), 0, 0, 0, 0, sentinel.LocIST).UTC()
	dayEndUTC := dayStartUTC.Add(24 * time.Hour)

	if s.db == nil {
		s.inMemoryMu.RLock()
		defer s.inMemoryMu.RUnlock()
		for _, t := range s.inMemoryTasks {
			if t.UserID == userID && t.Status == "COMPLETED" && !t.DueAt.Before(dayStartUTC) && t.DueAt.Before(dayEndUTC) {
				return true, nil
			}
		}
		return false, nil
	}

	var cnt int
	err := s.db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM duit_scheduled_tasks WHERE user_id = ? AND status = 'COMPLETED' AND due_at >= ? AND due_at < ?",
		userID, dayStartUTC, dayEndUTC,
	).Scan(&cnt)
	if err != nil {
		return false, err
	}
	return cnt > 0, nil
}

// SetUserNagsSuppressedUntil suppresses commitment nags for a user until the specified timestamp.
func (s *Store) SetUserNagsSuppressedUntil(ctx context.Context, userID string, until time.Time) error {
	untilUTC := until.UTC()
	s.inMemoryMu.Lock()
	if s.inMemorySuppress == nil {
		s.inMemorySuppress = make(map[string]time.Time)
	}
	s.inMemorySuppress[userID] = untilUTC
	s.inMemoryMu.Unlock()

	if s.db == nil {
		return nil
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO duit_nag_suppressions (user_id, suppressed_until) VALUES (?, ?)
		 ON DUPLICATE KEY UPDATE suppressed_until = VALUES(suppressed_until), updated_at = NOW()`,
		userID, untilUTC,
	)
	return err
}

// IsUserNagsSuppressed returns true if commitment nags for userID are suppressed at time now.
func (s *Store) IsUserNagsSuppressed(ctx context.Context, userID string, now time.Time) (bool, error) {
	nowUTC := now.UTC()
	s.inMemoryMu.RLock()
	until, ok := s.inMemorySuppress[userID]
	s.inMemoryMu.RUnlock()
	if ok && nowUTC.Before(until) {
		return true, nil
	}

	if s.db == nil {
		return false, nil
	}
	var rawUntil interface{}
	err := s.db.QueryRowContext(ctx, "SELECT suppressed_until FROM duit_nag_suppressions WHERE user_id = ? LIMIT 1", userID).Scan(&rawUntil)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	dbUntil := parseFlexibleTime(rawUntil)
	if !dbUntil.IsZero() && nowUTC.Before(dbUntil) {
		s.inMemoryMu.Lock()
		if s.inMemorySuppress == nil {
			s.inMemorySuppress = make(map[string]time.Time)
		}
		s.inMemorySuppress[userID] = dbUntil
		s.inMemoryMu.Unlock()
		return true, nil
	}
	return false, nil
}

// ListCommitments returns open commitments for a user.
func (s *Store) ListCommitments(ctx context.Context, userID string) ([]*Commitment, error) {
	if s.db == nil {
		s.inMemoryMu.RLock()
		defer s.inMemoryMu.RUnlock()
		var res []*Commitment
		for _, c := range s.inMemoryComms {
			if c.UserID == userID && c.Status == "OPEN" {
				cCopy := *c
				res = append(res, &cCopy)
			}
		}
		return res, nil
	}

	query := `SELECT id, user_id, summary, due_at, nag_min, nag_count, last_nag_at, COALESCE(next_nag_at, due_at), COALESCE(ack_required, TRUE), COALESCE(max_nags, 3), status, COALESCE(context_summary, ''), COALESCE(source_type, 'explicit'), COALESCE(trigger_class, 'due_commitment'), COALESCE(dismiss_count, 0), COALESCE(reminder_policy, 'at_due'), created_at
	          FROM duit_commitments
	          WHERE user_id = ? AND status = 'OPEN'
	          ORDER BY due_at ASC`
	rows, err := s.db.QueryContext(ctx, query, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var comms []*Commitment
	for rows.Next() {
		var c Commitment
		var rawDue, rawLastNag, rawNextNag, rawCreated interface{}
		if err := rows.Scan(&c.ID, &c.UserID, &c.Summary, &rawDue, &c.NagMin, &c.NagCount, &rawLastNag, &rawNextNag, &c.AckRequired, &c.MaxNags, &c.Status, &c.ContextSummary, &c.SourceType, &c.TriggerClass, &c.DismissCount, &c.ReminderPolicy, &rawCreated); err != nil {
			return nil, err
		}
		c.DueAt = parseFlexibleTime(rawDue)
		c.LastNagAt = parseFlexibleTime(rawLastNag)
		c.NextNagAt = parseFlexibleTime(rawNextNag)
		c.CreatedAt = parseFlexibleTime(rawCreated)
		comms = append(comms, &c)
	}
	return comms, rows.Err()
}

// GetActiveUsers returns all distinct users who have ACTIVE status or have tokens.
func (s *Store) GetActiveUsers(ctx context.Context) ([]string, error) {
	if s.db == nil {
		s.inMemoryMu.RLock()
		seen := make(map[string]struct{})
		if s.primaryPhone != "" {
			seen[s.primaryPhone] = struct{}{}
		}
		for phone, st := range s.inMemory {
			if phone != "" && st == UserStatusActive {
				seen[phone] = struct{}{}
			}
		}
		for phone, u := range s.inMemoryUsers {
			if phone != "" && u != nil && strings.EqualFold(u.State, "ACTIVE") {
				seen[phone] = struct{}{}
			}
		}
		s.inMemoryMu.RUnlock()
		users := make([]string, 0, len(seen))
		for phone := range seen {
			users = append(users, phone)
		}
		sort.Strings(users)
		return users, nil
	}

	query := `SELECT DISTINCT phone FROM duit_users WHERE status = 'ACTIVE'
	          UNION
	          SELECT DISTINCT user_id FROM duit_vault_tokens`
	rows, err := s.db.QueryContext(ctx, query)
	if err != nil {
		// Fallback to primary phone
		return []string{s.GetPrimaryPhone()}, nil
	}
	defer rows.Close()

	var users []string
	for rows.Next() {
		var u string
		if err := rows.Scan(&u); err == nil && u != "" {
			users = append(users, u)
		}
	}
	if len(users) == 0 {
		users = append(users, s.GetPrimaryPhone())
	}
	return users, nil
}

var tidbLocIST = time.FixedZone("IST", 5*3600+1800)

// GetISTDate returns the current date in Indian Standard Time (UTC+5:30) in YYYY-MM-DD format.
func GetISTDate() string {
	return time.Now().In(tidbLocIST).Format("2006-01-02")
}

// NormalizePhone returns only numeric digits from a phone string, while preserving
// the reserved Play Store reviewer sandbox identity DemoReviewerUserID.
func NormalizePhone(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if strings.EqualFold(trimmed, DemoReviewerUserID) {
		return DemoReviewerUserID
	}
	var sb strings.Builder
	for _, r := range trimmed {
		if r >= '0' && r <= '9' {
			sb.WriteRune(r)
		}
	}
	return sb.String()
}

// ValidateInternationalPhone validates that the phone number has a country code and 10-15 digits.
// Returns normalized digits or an error.
func ValidateInternationalPhone(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("phone number cannot be empty")
	}

	hasPlus := strings.HasPrefix(trimmed, "+")
	for _, r := range trimmed {
		if (r < '0' || r > '9') && r != '+' && r != ' ' && r != '-' && r != '(' && r != ')' {
			return "", errors.New("phone contains invalid characters")
		}
	}

	digits := NormalizePhone(trimmed)
	if len(digits) < 10 || len(digits) > 15 {
		return "", fmt.Errorf("phone length must be 10-15 digits (got %d)", len(digits))
	}

	// International WhatsApp numbers require explicit country code.
	// If exactly 10 digits and was sent without '+' (e.g. Indian national mobile 9876543210),
	// country code is missing.
	if len(digits) == 10 && !hasPlus {
		return "", errors.New("missing country code")
	}

	return digits, nil
}

// BootstrapAdminUser inserts or updates ADMIN_PHONE as ACTIVE in fastagent_users and duit_users.
func (s *Store) BootstrapAdminUser(ctx context.Context, adminPhone string) error {
	adminPhone = NormalizePhone(adminPhone)
	if adminPhone == "" {
		return nil
	}
	s.primaryPhone = adminPhone

	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		s.inMemory[adminPhone] = UserStatusActive
		now := time.Now()
		if s.inMemoryUsers == nil {
			s.inMemoryUsers = make(map[string]*FastagentUser)
		}
		if existing, exists := s.inMemoryUsers[adminPhone]; exists {
			existing.State = "ACTIVE"
			existing.UpdatedAt = now
		} else {
			s.inMemoryUsers[adminPhone] = &FastagentUser{
				Phone:      adminPhone,
				Name:       "Admin",
				Email:      "",
				UseCase:    "Owner",
				Source:     "system",
				State:      "ACTIVE",
				ApprovedAt: &now,
				CreatedAt:  now,
				UpdatedAt:  now,
			}
		}
		return nil
	}

	query := `INSERT INTO fastagent_users (phone, state, name, use_case, source, created_at, updated_at)
	          VALUES (?, 'ACTIVE', 'Admin', 'Owner', 'system', NOW(), NOW())
	          ON DUPLICATE KEY UPDATE state = 'ACTIVE', updated_at = NOW()`
	_, err := s.db.ExecContext(ctx, query, adminPhone)
	if err != nil {
		return fmt.Errorf("failed to bootstrap admin user in fastagent_users: %w", err)
	}

	_ = s.SetUserStatus(ctx, adminPhone, UserStatusActive)

	// Clean up any legacy auto-seeded quote_daily task from older builds; reminders must come strictly from user intent.
	legacyQuoteID := fmt.Sprintf("quote_daily_%s", adminPhone)
	_, _ = s.db.ExecContext(ctx, "DELETE FROM duit_scheduled_tasks WHERE id = ? AND title = ?", legacyQuoteID, "Daily 7:00 AM Founder Motivation & Briefing")

	return nil
}

// UpsertWaitlistUser idempotently inserts or updates a waitlist submission in fastagent_users.
// Never downgrades ACTIVE or BLOCKED users. Returns isNew, currentState, and err.
func (s *Store) UpsertWaitlistUser(ctx context.Context, phone, name, email, useCase, source string) (bool, string, error) {
	phone = NormalizePhone(phone)
	if phone == "" {
		return false, "", errors.New("invalid phone")
	}

	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		if s.inMemoryUsers == nil {
			s.inMemoryUsers = make(map[string]*FastagentUser)
		}
		now := time.Now()
		if existing, exists := s.inMemoryUsers[phone]; exists {
			if name != "" {
				existing.Name = name
			}
			if email != "" {
				existing.Email = email
			}
			if useCase != "" {
				existing.UseCase = useCase
			}
			existing.UpdatedAt = now
			return false, existing.State, nil
		}

		s.inMemoryUsers[phone] = &FastagentUser{
			Phone:     phone,
			Name:      name,
			Email:     email,
			UseCase:   useCase,
			Source:    source,
			State:     "WAITLIST",
			CreatedAt: now,
			UpdatedAt: now,
		}
		s.inMemory[phone] = UserStatusWaitlist
		return true, "WAITLIST", nil
	}

	// 1. Check existing state
	var existingState string
	err := s.db.QueryRowContext(ctx, "SELECT state FROM fastagent_users WHERE phone = ? LIMIT 1", phone).Scan(&existingState)
	if err == nil {
		// User already exists; update profile fields without altering state
		updateQuery := `UPDATE fastagent_users 
		                SET name = COALESCE(NULLIF(?, ''), name),
		                    email = COALESCE(NULLIF(?, ''), email),
		                    use_case = COALESCE(NULLIF(?, ''), use_case),
		                    updated_at = NOW()
		                WHERE phone = ?`
		_, updateErr := s.db.ExecContext(ctx, updateQuery, name, email, useCase, phone)
		if updateErr != nil {
			return false, existingState, fmt.Errorf("failed to update existing waitlist user: %w", updateErr)
		}
		return false, existingState, nil
	} else if err != sql.ErrNoRows {
		return false, "", fmt.Errorf("failed checking fastagent_users: %w", err)
	}

	// 2. Insert new waitlist user
	insertQuery := `INSERT INTO fastagent_users (phone, name, email, use_case, source, state, message_count, created_at, updated_at)
	                VALUES (?, ?, ?, ?, ?, 'WAITLIST', 0, NOW(), NOW())`
	_, err = s.db.ExecContext(ctx, insertQuery, phone, name, email, useCase, source)
	if err != nil {
		return false, "", fmt.Errorf("failed inserting waitlist user: %w", err)
	}

	_ = s.SetUserStatus(ctx, phone, UserStatusWaitlist)
	return true, "WAITLIST", nil
}

// ApproveUser sets state = 'ACTIVE' and approved_at = NOW() in fastagent_users and updates duit_users.
func (s *Store) ApproveUser(ctx context.Context, phone string) error {
	return s.ApproveUserWithName(ctx, phone, "")
}

// ApproveUserWithName sets state = 'ACTIVE', approved_at = NOW(), and updates name if provided.
func (s *Store) ApproveUserWithName(ctx context.Context, phone, name string) error {
	phone = NormalizePhone(phone)
	name = strings.TrimSpace(name)
	if phone == "" {
		return errors.New("invalid phone")
	}

	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		s.inMemory[phone] = UserStatusActive
		now := time.Now()
		if s.inMemoryUsers == nil {
			s.inMemoryUsers = make(map[string]*FastagentUser)
		}
		if u, exists := s.inMemoryUsers[phone]; exists {
			u.State = "ACTIVE"
			if name != "" {
				u.Name = name
			}
			u.ApprovedAt = &now
			u.UpdatedAt = now
		} else {
			s.inMemoryUsers[phone] = &FastagentUser{
				Phone:      phone,
				Name:       name,
				State:      "ACTIVE",
				ApprovedAt: &now,
				CreatedAt:  now,
				UpdatedAt:  now,
			}
		}
		return nil
	}

	var query string
	var args []interface{}
	if name != "" {
		query = `INSERT INTO fastagent_users (phone, name, state, approved_at, source, created_at, updated_at) 
		          VALUES (?, ?, 'ACTIVE', NOW(), 'whatsapp_admin', NOW(), NOW()) 
		          ON DUPLICATE KEY UPDATE state = 'ACTIVE', name = IF(name IS NULL OR name = '' OR name = 'Anonymous', ?, name), approved_at = NOW(), updated_at = NOW()`
		args = []interface{}{phone, name, name}
	} else {
		query = `INSERT INTO fastagent_users (phone, state, approved_at, source, created_at, updated_at) 
		          VALUES (?, 'ACTIVE', NOW(), 'whatsapp_admin', NOW(), NOW()) 
		          ON DUPLICATE KEY UPDATE state = 'ACTIVE', approved_at = NOW(), updated_at = NOW()`
		args = []interface{}{phone}
	}
	_, err := s.db.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("failed to approve user in fastagent_users: %w", err)
	}

	return s.SetUserStatus(ctx, phone, UserStatusActive)
}

// GetUserRecord retrieves a user record from fastagent_users by phone.
func (s *Store) GetUserRecord(ctx context.Context, phone string) (*FastagentUser, error) {
	phone = NormalizePhone(phone)
	if phone == "" {
		return nil, errors.New("invalid phone")
	}

	if s.db == nil {
		s.inMemoryMu.RLock()
		defer s.inMemoryMu.RUnlock()
		if u, exists := s.inMemoryUsers[phone]; exists {
			return u, nil
		}
		return nil, errors.New("user not found")
	}

	query := `SELECT id, phone, COALESCE(name, ''), COALESCE(email, ''), COALESCE(use_case, ''), COALESCE(source, ''), state, message_count, created_at, updated_at 
	          FROM fastagent_users WHERE phone = ? LIMIT 1`
	var u FastagentUser
	err := s.db.QueryRowContext(ctx, query, phone).Scan(
		&u.ID, &u.Phone, &u.Name, &u.Email, &u.UseCase, &u.Source, &u.State, &u.MessageCount, &u.CreatedAt, &u.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	return &u, nil
}

// UpdateUserName sets or corrects a user's display name in fastagent_users.
func (s *Store) UpdateUserName(ctx context.Context, phone, name string) error {
	phone = NormalizePhone(phone)
	name = strings.TrimSpace(name)
	if phone == "" || name == "" {
		return nil
	}

	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		if u, exists := s.inMemoryUsers[phone]; exists {
			u.Name = name
			u.UpdatedAt = time.Now()
		}
		return nil
	}

	query := `UPDATE fastagent_users SET name = ?, updated_at = NOW() WHERE phone = ?`
	_, err := s.db.ExecContext(ctx, query, name, phone)
	return err
}

// RecordUserInbound tracks inbound activity from any user and sets their push name if unpopulated.
func (s *Store) RecordUserInbound(ctx context.Context, phone, pushName string) error {
	phone = NormalizePhone(phone)
	pushName = strings.TrimSpace(pushName)
	if phone == "" {
		return errors.New("invalid phone")
	}

	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		if s.inMemoryUsers == nil {
			s.inMemoryUsers = make(map[string]*FastagentUser)
		}
		now := time.Now()
		if u, exists := s.inMemoryUsers[phone]; exists {
			u.MessageCount++
			if pushName != "" && (u.Name == "" || u.Name == "Anonymous") {
				u.Name = pushName
			}
			u.LastSeen = &now
			u.UpdatedAt = now
		} else {
			s.inMemoryUsers[phone] = &FastagentUser{
				Phone:        phone,
				Name:         pushName,
				Source:       "whatsapp_dm",
				State:        "WAITLIST",
				MessageCount: 1,
				LastSeen:     &now,
				CreatedAt:    now,
				UpdatedAt:    now,
			}
			s.inMemory[phone] = UserStatusWaitlist
		}
		return nil
	}

	query := `INSERT INTO fastagent_users (phone, name, source, state, message_count, last_seen, created_at, updated_at)
	          VALUES (?, ?, 'whatsapp_dm', 'WAITLIST', 1, NOW(), NOW(), NOW())
	          ON DUPLICATE KEY UPDATE 
	              message_count = message_count + 1,
	              name = IF((name IS NULL OR name = '' OR name = 'Anonymous') AND ? != '', ?, name),
	              last_seen = NOW(),
	              updated_at = NOW()`
	_, err := s.db.ExecContext(ctx, query, phone, pushName, pushName, pushName)
	return err
}

// RevokeUser sets state = 'BLOCKED' in fastagent_users and duit_users.
func (s *Store) RevokeUser(ctx context.Context, phone string) error {
	phone = NormalizePhone(phone)
	if phone == "" {
		return errors.New("invalid phone")
	}

	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		s.inMemory[phone] = UserStatusBlocked
		now := time.Now()
		if s.inMemoryUsers == nil {
			s.inMemoryUsers = make(map[string]*FastagentUser)
		}
		if u, exists := s.inMemoryUsers[phone]; exists {
			u.State = "BLOCKED"
			u.UpdatedAt = now
		} else {
			s.inMemoryUsers[phone] = &FastagentUser{
				Phone:     phone,
				State:     "BLOCKED",
				CreatedAt: now,
				UpdatedAt: now,
			}
		}
		return nil
	}

	query := `INSERT INTO fastagent_users (phone, state, source, created_at, updated_at) 
	          VALUES (?, 'BLOCKED', 'admin_revoke', NOW(), NOW()) 
	          ON DUPLICATE KEY UPDATE state = 'BLOCKED', updated_at = NOW()`
	_, err := s.db.ExecContext(ctx, query, phone)
	if err != nil {
		return fmt.Errorf("failed to revoke user in fastagent_users: %w", err)
	}

	return s.SetUserStatus(ctx, phone, UserStatusBlocked)
}

// IgnoreUser sets state = 'BLOCKED' in fastagent_users and duit_users (upserting if not present).
func (s *Store) IgnoreUser(ctx context.Context, phone string) error {
	phone = NormalizePhone(phone)
	if phone == "" {
		return errors.New("invalid phone")
	}

	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		s.inMemory[phone] = UserStatusBlocked
		now := time.Now()
		if s.inMemoryUsers == nil {
			s.inMemoryUsers = make(map[string]*FastagentUser)
		}
		if u, exists := s.inMemoryUsers[phone]; exists {
			u.State = "BLOCKED"
			u.UpdatedAt = now
		} else {
			s.inMemoryUsers[phone] = &FastagentUser{
				Phone:     phone,
				Name:      "Blocked User",
				Source:    "admin_ignore",
				State:     "BLOCKED",
				CreatedAt: now,
				UpdatedAt: now,
			}
		}
		return nil
	}

	query := `INSERT INTO fastagent_users (phone, name, source, state, created_at, updated_at)
	          VALUES (?, 'Blocked User', 'admin_ignore', 'BLOCKED', NOW(), NOW())
	          ON DUPLICATE KEY UPDATE state = 'BLOCKED', updated_at = NOW()`
	_, err := s.db.ExecContext(ctx, query, phone)
	if err != nil {
		return fmt.Errorf("failed to ignore user in fastagent_users: %w", err)
	}

	return s.SetUserStatus(ctx, phone, UserStatusBlocked)
}

// ResetUserBudget resets today's estimated_usd to 0.0 in duit_daily_usage.
func (s *Store) ResetUserBudget(ctx context.Context, phone, dateIST string) error {
	phone = NormalizePhone(phone)
	if dateIST == "" {
		dateIST = GetISTDate()
	}

	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		s.inMemoryUsage[fmt.Sprintf("%s:%s", phone, dateIST)] = 0.0
		return nil
	}

	query := `UPDATE duit_daily_usage SET estimated_usd = 0.0 WHERE user_id = ? AND usage_date = ?`
	_, err := s.db.ExecContext(ctx, query, phone, dateIST)
	return err
}

// SetUserBudgetCap persists a custom daily budget limit (capUSD <= 0 means unlimited) for a user.
func (s *Store) SetUserBudgetCap(ctx context.Context, phone string, capUSD float64) error {
	phone = NormalizePhone(phone)
	if phone == "" {
		return errors.New("invalid phone")
	}

	s.inMemoryMu.Lock()
	if s.inMemoryCaps == nil {
		s.inMemoryCaps = make(map[string]float64)
	}
	s.inMemoryCaps[phone] = capUSD
	s.inMemoryMu.Unlock()

	if s.db == nil {
		return nil
	}

	query := `INSERT INTO duit_user_caps (user_id, daily_cap_usd) VALUES (?, ?)
		ON DUPLICATE KEY UPDATE daily_cap_usd = VALUES(daily_cap_usd), updated_at = CURRENT_TIMESTAMP`
	_, err := s.db.ExecContext(ctx, query, phone, capUSD)
	return err
}

// GetUserBudgetCap returns the custom daily budget limit for a user, or false if none configured.
func (s *Store) GetUserBudgetCap(ctx context.Context, phone string) (float64, bool, error) {
	phone = NormalizePhone(phone)
	if phone == "" {
		return 0, false, errors.New("invalid phone")
	}

	s.inMemoryMu.RLock()
	if capUSD, exists := s.inMemoryCaps[phone]; exists {
		s.inMemoryMu.RUnlock()
		return capUSD, true, nil
	}
	s.inMemoryMu.RUnlock()

	if s.db == nil {
		return 0, false, nil
	}

	var capUSD float64
	err := s.db.QueryRowContext(ctx, `SELECT daily_cap_usd FROM duit_user_caps WHERE user_id = ?`, phone).Scan(&capUSD)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return capUSD, true, nil
}

// GetAllUserBudgetCaps loads all custom user budget caps from persistent storage.
func (s *Store) GetAllUserBudgetCaps(ctx context.Context) (map[string]float64, error) {
	caps := make(map[string]float64)

	s.inMemoryMu.RLock()
	for k, v := range s.inMemoryCaps {
		caps[k] = v
	}
	s.inMemoryMu.RUnlock()

	if s.db == nil {
		return caps, nil
	}

	rows, err := s.db.QueryContext(ctx, `SELECT user_id, daily_cap_usd FROM duit_user_caps`)
	if err != nil {
		return caps, err
	}
	defer rows.Close()

	for rows.Next() {
		var uid string
		var capVal float64
		if err := rows.Scan(&uid, &capVal); err == nil {
			caps[uid] = capVal
		}
	}
	return caps, nil
}

// GetOrRecordWaitlistInbound records an inbound message from a non-active user.
// Returns true if the waitlist notification should be sent (at most once per 7 days or on first contact).
// Subsequent messages within 7 days return shouldNotify = false to prevent spam loops.
func (s *Store) GetOrRecordWaitlistInbound(ctx context.Context, phone, pushName string) (bool, error) {
	phone = NormalizePhone(phone)
	if phone == "" {
		return false, errors.New("invalid phone")
	}

	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		if s.inMemoryUsers == nil {
			s.inMemoryUsers = make(map[string]*FastagentUser)
		}
		now := time.Now()
		if u, exists := s.inMemoryUsers[phone]; exists {
			u.MessageCount++
			u.LastSeen = &now
			u.UpdatedAt = now
			shouldNotify := u.WaitlistNotifiedAt == nil || time.Since(*u.WaitlistNotifiedAt) >= 7*24*time.Hour
			if shouldNotify {
				u.WaitlistNotifiedAt = &now
			}
			return shouldNotify, nil
		}

		s.inMemoryUsers[phone] = &FastagentUser{
			Phone:              phone,
			Name:               pushName,
			Source:             "whatsapp_dm",
			State:              "WAITLIST",
			MessageCount:       1,
			LastSeen:           &now,
			WaitlistNotifiedAt: &now,
			CreatedAt:          now,
			UpdatedAt:          now,
		}
		s.inMemory[phone] = UserStatusWaitlist
		return true, nil
	}

	// Check if user already exists
	var msgCount int
	var rawNotified interface{}
	err := s.db.QueryRowContext(ctx, "SELECT message_count, waitlist_notified_at FROM fastagent_users WHERE phone = ? LIMIT 1", phone).Scan(&msgCount, &rawNotified)
	if err == sql.ErrNoRows {
		// New user: insert with message_count = 1 and waitlist_notified_at = NOW()
		insertQuery := `INSERT INTO fastagent_users (phone, name, source, state, message_count, last_seen, waitlist_notified_at, created_at, updated_at)
		                VALUES (?, ?, 'whatsapp_dm', 'WAITLIST', 1, NOW(), NOW(), NOW(), NOW())`
		_, err := s.db.ExecContext(ctx, insertQuery, phone, pushName)
		if err != nil {
			return false, err
		}
		_ = s.SetUserStatus(ctx, phone, UserStatusWaitlist)
		return true, nil
	} else if err != nil {
		return false, err
	}

	notifiedAt := parseFlexibleTime(rawNotified)
	shouldNotify := notifiedAt.IsZero() || time.Since(notifiedAt) >= 7*24*time.Hour

	var updateQuery string
	if shouldNotify {
		updateQuery = `UPDATE fastagent_users SET message_count = message_count + 1, name = IF((name IS NULL OR name = '' OR name = 'Anonymous') AND ? != '', ?, name), last_seen = NOW(), waitlist_notified_at = NOW(), updated_at = NOW() WHERE phone = ?`
		_, err = s.db.ExecContext(ctx, updateQuery, pushName, pushName, phone)
	} else {
		updateQuery = `UPDATE fastagent_users SET message_count = message_count + 1, name = IF((name IS NULL OR name = '' OR name = 'Anonymous') AND ? != '', ?, name), last_seen = NOW(), updated_at = NOW() WHERE phone = ?`
		_, err = s.db.ExecContext(ctx, updateQuery, pushName, pushName, phone)
	}
	if err != nil {
		return false, err
	}
	return shouldNotify, nil
}

// ListUsersForAdmin returns all users from fastagent_users with today's spend and summary statistics.
func (s *Store) ListUsersForAdmin(ctx context.Context, dateIST string) ([]AdminUserRecord, AdminStats, error) {
	if dateIST == "" {
		dateIST = GetISTDate()
	}

	if s.db == nil {
		s.inMemoryMu.RLock()
		defer s.inMemoryMu.RUnlock()

		var records []AdminUserRecord
		var stats AdminStats

		seen := make(map[string]bool)
		for _, u := range s.inMemoryUsers {
			seen[u.Phone] = true
			spend := s.inMemoryUsage[fmt.Sprintf("%s:%s", u.Phone, dateIST)]
			rec := AdminUserRecord{
				Phone:           u.Phone,
				Name:            u.Name,
				Email:           u.Email,
				UseCase:         u.UseCase,
				Source:          u.Source,
				State:           u.State,
				GoogleConnected: u.GoogleConnected,
				ApprovedAt:      u.ApprovedAt,
				CreatedAt:       u.CreatedAt,
				TodaySpend:      spend,
			}
			records = append(records, rec)

			switch strings.ToUpper(u.State) {
			case "ACTIVE":
				stats.ActiveCount++
			case "BLOCKED", "SUSPENDED":
				stats.BlockedCount++
			default:
				stats.WaitlistCount++
			}
			stats.TotalSpendIST += spend
		}

		for phone, status := range s.inMemory {
			if seen[phone] {
				continue
			}
			seen[phone] = true
			st := "ACTIVE"
			if status == UserStatusBlocked {
				st = "BLOCKED"
			}
			spend := s.inMemoryUsage[fmt.Sprintf("%s:%s", phone, dateIST)]
			rec := AdminUserRecord{
				Phone:      phone,
				Source:     "whatsapp_dm",
				State:      st,
				TodaySpend: spend,
			}
			records = append(records, rec)
			if st == "ACTIVE" {
				stats.ActiveCount++
			} else {
				stats.BlockedCount++
			}
			stats.TotalSpendIST += spend
		}
		return records, stats, nil
	}

	query := `SELECT all_u.phone, 
	                 COALESCE(u.name, ''), 
	                 COALESCE(u.email, ''), 
	                 COALESCE(u.use_case, ''),
	                 COALESCE(u.source, 'whatsapp_dm'), 
	                 COALESCE(u.state, d_u.status, 'WAITLIST'),
	                 COALESCE(u.google_connected, false), 
	                 u.approved_at, 
	                 COALESCE(u.created_at, d_u.updated_at, NOW()), 
	                 COALESCE(d.estimated_usd, 0.0)
	          FROM (
	              SELECT phone FROM fastagent_users
	              UNION
	              SELECT phone FROM duit_users
	          ) all_u
	          LEFT JOIN fastagent_users u ON all_u.phone = u.phone
	          LEFT JOIN duit_users d_u ON all_u.phone = d_u.phone
	          LEFT JOIN duit_daily_usage d ON all_u.phone = d.user_id AND d.usage_date = ?
	          ORDER BY COALESCE(u.created_at, d_u.updated_at) DESC`
	rows, err := s.db.QueryContext(ctx, query, dateIST)
	if err != nil {
		return nil, AdminStats{}, fmt.Errorf("failed querying users for admin: %w", err)
	}
	defer rows.Close()

	var records []AdminUserRecord
	var stats AdminStats

	for rows.Next() {
		var r AdminUserRecord
		var rawApproved, rawCreated interface{}
		var gConn sql.NullBool
		if err := rows.Scan(&r.Phone, &r.Name, &r.Email, &r.UseCase, &r.Source, &r.State, &gConn, &rawApproved, &rawCreated, &r.TodaySpend); err != nil {
			return nil, AdminStats{}, fmt.Errorf("failed scanning admin user row: %w", err)
		}
		if rawApproved != nil {
			t := parseFlexibleTime(rawApproved)
			if !t.IsZero() {
				r.ApprovedAt = &t
			}
		}
		r.CreatedAt = parseFlexibleTime(rawCreated)
		if gConn.Valid {
			r.GoogleConnected = gConn.Bool
		}
		records = append(records, r)

		switch strings.ToUpper(r.State) {
		case "ACTIVE":
			stats.ActiveCount++
		case "BLOCKED", "SUSPENDED":
			stats.BlockedCount++
		default:
			stats.WaitlistCount++
		}
		stats.TotalSpendIST += r.TodaySpend
	}

	return records, stats, rows.Err()
}

// SaveUserMemory stores a durable fact for a user in TiDB or in-memory.
// Exact duplicate facts (case-insensitive) refresh updated_at instead of inserting another row.
func (s *Store) SaveUserMemory(ctx context.Context, userID, fact, category string) (*UserMemory, error) {
	userID = NormalizePhone(userID)
	fact = strings.TrimSpace(fact)
	if fact == "" {
		return nil, errors.New("memory fact cannot be empty")
	}
	if category == "" {
		category = "general"
	}

	now := time.Now()
	factLower := strings.ToLower(fact)

	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		if s.inMemoryMemories == nil {
			s.inMemoryMemories = make(map[string][]*UserMemory)
		}
		for _, existing := range s.inMemoryMemories[userID] {
			if strings.ToLower(strings.TrimSpace(existing.Fact)) == factLower {
				existing.Fact = fact
				if category != "" {
					existing.Category = category
				}
				existing.UpdatedAt = now
				cp := *existing
				return &cp, nil
			}
		}
		b := make([]byte, 16)
		_, _ = rand.Read(b)
		mem := &UserMemory{
			ID:        fmt.Sprintf("mem_%s", hex.EncodeToString(b)),
			UserID:    userID,
			Fact:      fact,
			Category:  category,
			CreatedAt: now,
			UpdatedAt: now,
		}
		s.inMemoryMemories[userID] = append([]*UserMemory{mem}, s.inMemoryMemories[userID]...)
		return mem, nil
	}

	var existingID string
	var existingCreated time.Time
	var rawCreated interface{}
	err := s.db.QueryRowContext(ctx,
		`SELECT id, created_at FROM duit_user_memories WHERE user_id = ? AND LOWER(fact) = ? ORDER BY updated_at DESC LIMIT 1`,
		userID, factLower,
	).Scan(&existingID, &rawCreated)
	if err == nil && existingID != "" {
		existingCreated = parseFlexibleTime(rawCreated)
		_, updErr := s.db.ExecContext(ctx,
			`UPDATE duit_user_memories SET fact = ?, category = ?, updated_at = ? WHERE id = ? AND user_id = ?`,
			fact, category, now, existingID, userID,
		)
		if updErr != nil {
			return nil, fmt.Errorf("failed updating user memory: %w", updErr)
		}
		return &UserMemory{
			ID:        existingID,
			UserID:    userID,
			Fact:      fact,
			Category:  category,
			CreatedAt: existingCreated,
			UpdatedAt: now,
		}, nil
	}

	b := make([]byte, 16)
	_, _ = rand.Read(b)
	mem := &UserMemory{
		ID:        fmt.Sprintf("mem_%s", hex.EncodeToString(b)),
		UserID:    userID,
		Fact:      fact,
		Category:  category,
		CreatedAt: now,
		UpdatedAt: now,
	}

	query := `INSERT INTO duit_user_memories (id, user_id, fact, category, created_at, updated_at)
	          VALUES (?, ?, ?, ?, ?, ?)`
	_, err = s.db.ExecContext(ctx, query, mem.ID, mem.UserID, mem.Fact, mem.Category, mem.CreatedAt, mem.UpdatedAt)
	if err != nil {
		return nil, fmt.Errorf("failed saving user memory: %w", err)
	}

	return mem, nil
}

// GetUserMemories retrieves up to limit (max 15) durable facts for a user ordered by updated_at DESC.
func (s *Store) GetUserMemories(ctx context.Context, userID string, limit int) ([]UserMemory, error) {
	userID = NormalizePhone(userID)
	if limit <= 0 || limit > 15 {
		limit = 15
	}

	if s.db == nil {
		s.inMemoryMu.RLock()
		defer s.inMemoryMu.RUnlock()
		list := s.inMemoryMemories[userID]
		if len(list) == 0 {
			return nil, nil
		}
		count := len(list)
		if count > limit {
			count = limit
		}
		res := make([]UserMemory, count)
		for i := 0; i < count; i++ {
			res[i] = *list[i]
		}
		return res, nil
	}

	query := `SELECT id, user_id, fact, category, created_at, updated_at
	          FROM duit_user_memories
	          WHERE user_id = ?
	          ORDER BY updated_at DESC
	          LIMIT ?`
	rows, err := s.db.QueryContext(ctx, query, userID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var memories []UserMemory
	for rows.Next() {
		var m UserMemory
		var rawCreated, rawUpdated interface{}
		if err := rows.Scan(&m.ID, &m.UserID, &m.Fact, &m.Category, &rawCreated, &rawUpdated); err != nil {
			return nil, err
		}
		m.CreatedAt = parseFlexibleTime(rawCreated)
		m.UpdatedAt = parseFlexibleTime(rawUpdated)
		memories = append(memories, m)
	}

	return memories, rows.Err()
}

// DeleteUserMemory removes a memory matching memoryID or matching fact text.
func (s *Store) DeleteUserMemory(ctx context.Context, userID, memoryIDOrFact string) error {
	userID = NormalizePhone(userID)
	target := strings.TrimSpace(memoryIDOrFact)
	if target == "" {
		return errors.New("target memory ID or fact cannot be empty")
	}

	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		list := s.inMemoryMemories[userID]
		var filtered []*UserMemory
		for _, m := range list {
			if m.ID != target && m.Fact != target {
				filtered = append(filtered, m)
			}
		}
		s.inMemoryMemories[userID] = filtered
		return nil
	}

	query := `DELETE FROM duit_user_memories WHERE user_id = ? AND (id = ? OR fact = ?)`
	_, err := s.db.ExecContext(ctx, query, userID, target, target)
	return err
}

// CompanionVIP represents an authorized VIP contact for personal WhatsApp alerts.
type CompanionVIP struct {
	ID         string    `json:"id"`
	OwnerPhone string    `json:"owner_phone"`
	Label      string    `json:"vip_label"`
	Phone      string    `json:"vip_phone"`
	CreatedAt  time.Time `json:"created_at"`
}

// AddCompanionVIP registers a new VIP contact for the companion owner.
func (s *Store) AddCompanionVIP(ctx context.Context, ownerPhone, label, vipPhone string) error {
	cleanOwner := NormalizePhone(ownerPhone)
	cleanVIP := NormalizePhone(vipPhone)
	cleanLabel := strings.TrimSpace(label)

	if cleanOwner == "" || cleanVIP == "" || cleanLabel == "" {
		return errors.New("owner phone, vip phone, and label are required")
	}

	vipID := fmt.Sprintf("vip_%s_%s", cleanOwner, cleanVIP)

	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		list := s.inMemoryVIPs[cleanOwner]
		for _, v := range list {
			if v.Phone == cleanVIP {
				v.Label = cleanLabel
				return nil
			}
		}
		s.inMemoryVIPs[cleanOwner] = append(list, &CompanionVIP{
			ID:         vipID,
			OwnerPhone: cleanOwner,
			Label:      cleanLabel,
			Phone:      cleanVIP,
			CreatedAt:  time.Now(),
		})
		return nil
	}

	query := `INSERT INTO duit_companion_vips (id, owner_phone, vip_label, vip_phone)
		VALUES (?, ?, ?, ?)
		ON DUPLICATE KEY UPDATE vip_label = VALUES(vip_label)`
	_, err := s.db.ExecContext(ctx, query, vipID, cleanOwner, cleanLabel, cleanVIP)
	return err
}

// GetCompanionVIPs returns all configured VIP contacts for the companion owner.
func (s *Store) GetCompanionVIPs(ctx context.Context, ownerPhone string) ([]*CompanionVIP, error) {
	cleanOwner := NormalizePhone(ownerPhone)

	if s.db == nil {
		s.inMemoryMu.RLock()
		defer s.inMemoryMu.RUnlock()
		if cleanOwner == "" {
			// Return all VIPs if owner not filtered
			var all []*CompanionVIP
			for _, list := range s.inMemoryVIPs {
				all = append(all, list...)
			}
			return all, nil
		}
		res := make([]*CompanionVIP, len(s.inMemoryVIPs[cleanOwner]))
		copy(res, s.inMemoryVIPs[cleanOwner])
		return res, nil
	}

	var rows *sql.Rows
	var err error
	if cleanOwner == "" {
		rows, err = s.db.QueryContext(ctx, `SELECT id, owner_phone, vip_label, vip_phone, created_at FROM duit_companion_vips ORDER BY vip_label ASC`)
	} else {
		rows, err = s.db.QueryContext(ctx, `SELECT id, owner_phone, vip_label, vip_phone, created_at FROM duit_companion_vips WHERE owner_phone = ? ORDER BY vip_label ASC`, cleanOwner)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var vips []*CompanionVIP
	for rows.Next() {
		var v CompanionVIP
		if err := rows.Scan(&v.ID, &v.OwnerPhone, &v.Label, &v.Phone, &v.CreatedAt); err != nil {
			return nil, err
		}
		vips = append(vips, &v)
	}
	return vips, rows.Err()
}

// RemoveCompanionVIP removes a VIP contact by label or phone number.
func (s *Store) RemoveCompanionVIP(ctx context.Context, ownerPhone, identifier string) error {
	cleanOwner := NormalizePhone(ownerPhone)
	cleanTarget := strings.TrimSpace(identifier)
	cleanPhone := NormalizePhone(identifier)

	if cleanOwner == "" || cleanTarget == "" {
		return errors.New("owner phone and identifier are required")
	}

	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		list := s.inMemoryVIPs[cleanOwner]
		var filtered []*CompanionVIP
		for _, v := range list {
			if !strings.EqualFold(v.Label, cleanTarget) && v.Phone != cleanPhone && v.Phone != cleanTarget {
				filtered = append(filtered, v)
			}
		}
		s.inMemoryVIPs[cleanOwner] = filtered
		return nil
	}

	query := `DELETE FROM duit_companion_vips WHERE owner_phone = ? AND (LOWER(vip_label) = LOWER(?) OR vip_phone = ?)`
	_, err := s.db.ExecContext(ctx, query, cleanOwner, cleanTarget, cleanPhone)
	return err
}

// GetUserProfile fetches a user's onboarding and schedule profile. Returns (nil, nil) if missing.
func (s *Store) GetUserProfile(ctx context.Context, userID string) (*UserProfile, error) {
	userID = NormalizePhone(userID)
	if userID == "" {
		return nil, nil
	}
	if s.db == nil {
		s.inMemoryMu.RLock()
		defer s.inMemoryMu.RUnlock()
		if p, ok := s.inMemoryProfiles[userID]; ok {
			pCopy := *p
			return &pCopy, nil
		}
		return nil, nil
	}

	var p UserProfile
	var name, occ, org, tz, wake, busy, home, stage, prefs sql.NullString
	var rawCreated, rawUpdated interface{}
	err := s.db.QueryRowContext(ctx,
		`SELECT user_id, name, occupation, college_or_company, timezone, wake_time, busy_hours, home_time, onboarding_stage, preferences_json, created_at, updated_at
		 FROM duit_user_profile WHERE user_id = ? LIMIT 1`, userID,
	).Scan(&p.UserID, &name, &occ, &org, &tz, &wake, &busy, &home, &stage, &prefs, &rawCreated, &rawUpdated)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	p.Name = name.String
	p.Occupation = occ.String
	p.CollegeOrCompany = org.String
	p.Timezone = tz.String
	if p.Timezone == "" {
		p.Timezone = "Asia/Kolkata"
	}
	p.WakeTime = wake.String
	if p.WakeTime == "" {
		p.WakeTime = "08:00"
	}
	p.BusyHours = busy.String
	p.HomeTime = home.String
	p.OnboardingStage = stage.String
	if p.OnboardingStage == "" {
		p.OnboardingStage = "NEW"
	}
	p.PreferencesJSON = prefs.String
	p.CreatedAt = parseFlexibleTime(rawCreated)
	p.UpdatedAt = parseFlexibleTime(rawUpdated)
	SanitizeUserProfile(&p)
	return &p, nil
}

func hasAlphaNumRune(s string) bool {
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			return true
		}
	}
	return false
}

var garbageGreetings = map[string]bool{
	"good day": true, "good morning": true, "good afternoon": true, "good evening": true,
	"good night": true, "hi": true, "hello": true, "hey": true, "ola": true, "olaaa": true,
	"namaste": true, "gm": true, "gn": true, "wassup": true, "sup": true, "how are you": true,
}

// SanitizeUserProfile rejects onboarding phrase fragments, greetings, and emoji-only noise.
func SanitizeUserProfile(p *UserProfile) {
	if p == nil {
		return
	}
	cleanField := func(s string, maxLen int) string {
		s = strings.TrimSpace(s)
		if s == "" || !hasAlphaNumRune(s) || len(s) > maxLen {
			return ""
		}
		lower := strings.ToLower(s)
		if garbageGreetings[lower] || strings.Contains(lower, "don't you know") || strings.Contains(lower, "dont you know") || strings.Contains(s, "?") {
			return ""
		}
		return s
	}

	// Extract real name if mistakenly stuffed into "My name is X"
	rawOccLower := strings.ToLower(strings.TrimSpace(p.Occupation))
	if strings.HasPrefix(rawOccLower, "my name is ") && strings.TrimSpace(p.Name) == "" {
		cand := strings.TrimSpace(p.Occupation[len("my name is "):])
		p.Name = cand
	}

	// Name: 1-3 word noun phrase, reject greetings/verbs
	name := cleanField(p.Name, 48)
	if name != "" {
		nLow := strings.ToLower(name)
		if strings.HasPrefix(nLow, "my name is ") {
			name = strings.TrimSpace(name[len("my name is "):])
			nLow = strings.ToLower(name)
		}
		words := strings.Fields(name)
		if len(words) == 0 || len(words) > 3 || garbageGreetings[nLow] ||
			strings.Contains(nLow, "is ") || strings.Contains(nLow, "am ") ||
			strings.Contains(nLow, "going") || strings.Contains(nLow, "approaching") {
			name = ""
		} else {
			for i, w := range words {
				if w == strings.ToLower(w) && len(w) > 0 {
					words[i] = strings.ToUpper(w[:1]) + w[1:]
				}
			}
			name = strings.Join(words, " ")
		}
	}
	p.Name = name

	occ := cleanField(p.Occupation, 96)
	if occ != "" {
		oLow := strings.ToLower(occ)
		if strings.Contains(oLow, "my name is") || strings.HasPrefix(oLow, "hey now") {
			occ = ""
		}
	}
	p.Occupation = occ

	org := cleanField(p.CollegeOrCompany, 120)
	if org != "" {
		orgLow := strings.ToLower(org)
		if strings.HasPrefix(orgLow, "hey now") || strings.Contains(orgLow, "going to approach") {
			org = ""
		}
	}
	p.CollegeOrCompany = org

	p.BusyHours = cleanField(p.BusyHours, 64)
	p.HomeTime = cleanField(p.HomeTime, 48)
}

// UpsertUserProfile inserts or updates a user's profile after strict Fix #3 validation.
func (s *Store) UpsertUserProfile(ctx context.Context, p *UserProfile) error {
	if p == nil || strings.TrimSpace(p.UserID) == "" {
		return fmt.Errorf("user_id required")
	}
	p.UserID = NormalizePhone(p.UserID)
	SanitizeUserProfile(p)
	if p.Timezone == "" {
		p.Timezone = "Asia/Kolkata"
	}
	if p.WakeTime == "" {
		p.WakeTime = "08:00"
	}
	if p.OnboardingStage == "" {
		p.OnboardingStage = "NEW"
	}
	now := time.Now().UTC()
	if p.CreatedAt.IsZero() {
		p.CreatedAt = now
	}
	p.UpdatedAt = now

	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		if s.inMemoryProfiles == nil {
			s.inMemoryProfiles = make(map[string]*UserProfile)
		}
		pCopy := *p
		s.inMemoryProfiles[p.UserID] = &pCopy
		return nil
	}

	query := `INSERT INTO duit_user_profile (user_id, name, occupation, college_or_company, timezone, wake_time, busy_hours, home_time, onboarding_stage, preferences_json)
	          VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	          ON DUPLICATE KEY UPDATE
	            name = COALESCE(NULLIF(VALUES(name), ''), name),
	            occupation = COALESCE(NULLIF(VALUES(occupation), ''), occupation),
	            college_or_company = COALESCE(NULLIF(VALUES(college_or_company), ''), college_or_company),
	            timezone = VALUES(timezone),
	            wake_time = COALESCE(NULLIF(VALUES(wake_time), ''), wake_time),
	            busy_hours = COALESCE(NULLIF(VALUES(busy_hours), ''), busy_hours),
	            home_time = COALESCE(NULLIF(VALUES(home_time), ''), home_time),
	            onboarding_stage = VALUES(onboarding_stage),
	            preferences_json = COALESCE(NULLIF(VALUES(preferences_json), ''), preferences_json),
	            updated_at = NOW()`
	_, err := s.db.ExecContext(ctx, query,
		p.UserID, p.Name, p.Occupation, p.CollegeOrCompany, p.Timezone,
		p.WakeTime, p.BusyHours, p.HomeTime, p.OnboardingStage, p.PreferencesJSON,
	)
	return err
}

const PrefEmailPushAlerts = "email_push_alerts"

// GetPreferenceBool reads a boolean flag from user preferences_json. Missing key returns defaultVal.
func (s *Store) GetPreferenceBool(ctx context.Context, userID, key string, defaultVal bool) (bool, error) {
	userID = NormalizePhone(userID)
	key = strings.TrimSpace(key)
	if userID == "" || key == "" {
		return defaultVal, nil
	}
	p, err := s.GetUserProfile(ctx, userID)
	if err != nil {
		return defaultVal, err
	}
	if p == nil || strings.TrimSpace(p.PreferencesJSON) == "" {
		return defaultVal, nil
	}
	var prefs map[string]interface{}
	if err := json.Unmarshal([]byte(p.PreferencesJSON), &prefs); err != nil {
		return defaultVal, nil
	}
	raw, ok := prefs[key]
	if !ok {
		return defaultVal, nil
	}
	switch v := raw.(type) {
	case bool:
		return v, nil
	case string:
		lv := strings.ToLower(strings.TrimSpace(v))
		if lv == "false" || lv == "0" || lv == "off" || lv == "no" {
			return false, nil
		}
		if lv == "true" || lv == "1" || lv == "on" || lv == "yes" {
			return true, nil
		}
	case float64:
		return v != 0, nil
	}
	return defaultVal, nil
}

// SetPreferenceBool upserts a boolean flag into preferences_json without wiping other keys.
func (s *Store) SetPreferenceBool(ctx context.Context, userID, key string, value bool) error {
	userID = NormalizePhone(userID)
	key = strings.TrimSpace(key)
	if userID == "" || key == "" {
		return fmt.Errorf("user_id and key required")
	}
	prefs := map[string]interface{}{}
	p, err := s.GetUserProfile(ctx, userID)
	if err != nil {
		return err
	}
	if p != nil && strings.TrimSpace(p.PreferencesJSON) != "" {
		_ = json.Unmarshal([]byte(p.PreferencesJSON), &prefs)
		if prefs == nil {
			prefs = map[string]interface{}{}
		}
	}
	prefs[key] = value
	raw, err := json.Marshal(prefs)
	if err != nil {
		return err
	}
	if p == nil {
		p = &UserProfile{UserID: userID, Timezone: "Asia/Kolkata", WakeTime: "08:00", OnboardingStage: "DONE"}
	}
	p.UserID = userID
	p.PreferencesJSON = string(raw)
	return s.UpsertUserProfile(ctx, p)
}

// SetOnboardingStage updates only the onboarding_stage for a user profile (creating a row if missing).
func (s *Store) SetOnboardingStage(ctx context.Context, userID, stage string) error {
	userID = NormalizePhone(userID)
	if userID == "" {
		return fmt.Errorf("user_id required")
	}
	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		if s.inMemoryProfiles == nil {
			s.inMemoryProfiles = make(map[string]*UserProfile)
		}
		p, ok := s.inMemoryProfiles[userID]
		if !ok {
			p = &UserProfile{UserID: userID, Timezone: "Asia/Kolkata", WakeTime: "08:00", CreatedAt: time.Now().UTC()}
			s.inMemoryProfiles[userID] = p
		}
		p.OnboardingStage = stage
		p.UpdatedAt = time.Now().UTC()
		return nil
	}
	query := `INSERT INTO duit_user_profile (user_id, onboarding_stage) VALUES (?, ?)
	          ON DUPLICATE KEY UPDATE onboarding_stage = VALUES(onboarding_stage), updated_at = NOW()`
	_, err := s.db.ExecContext(ctx, query, userID, stage)
	return err
}

// SaveStudyPlan creates or updates a study/exam plan artifact in duit_plans.
func (s *Store) SaveStudyPlan(ctx context.Context, plan *StudyPlan) error {
	if plan == nil || strings.TrimSpace(plan.UserID) == "" {
		return fmt.Errorf("user_id required")
	}
	plan.UserID = NormalizePhone(plan.UserID)
	if plan.ID == "" {
		b := make([]byte, 12)
		_, _ = rand.Read(b)
		plan.ID = fmt.Sprintf("plan_%s", hex.EncodeToString(b))
	}
	if plan.Status == "" {
		plan.Status = "ACTIVE"
	}
	now := time.Now().UTC()
	if plan.CreatedAt.IsZero() {
		plan.CreatedAt = now
	}
	plan.UpdatedAt = now

	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		if s.inMemoryPlans == nil {
			s.inMemoryPlans = make(map[string]*StudyPlan)
		}
		pCopy := *plan
		s.inMemoryPlans[plan.ID] = &pCopy
		return nil
	}

	var examDateArg interface{}
	if plan.ExamDate != nil && !plan.ExamDate.IsZero() {
		examDateArg = plan.ExamDate.Format("2006-01-02")
	}
	query := `INSERT INTO duit_plans (id, user_id, title, exam_date, plan_json, doc_id, doc_url, status)
	          VALUES (?, ?, ?, ?, ?, ?, ?, ?)
	          ON DUPLICATE KEY UPDATE
	            title = VALUES(title),
	            exam_date = VALUES(exam_date),
	            plan_json = VALUES(plan_json),
	            doc_id = VALUES(doc_id),
	            doc_url = VALUES(doc_url),
	            status = VALUES(status),
	            updated_at = NOW()`
	_, err := s.db.ExecContext(ctx, query,
		plan.ID, plan.UserID, plan.Title, examDateArg, plan.PlanJSON, plan.DocID, plan.DocURL, plan.Status,
	)
	return err
}

// GetActiveStudyPlan returns the most recently updated ACTIVE study plan for a user.
func (s *Store) GetActiveStudyPlan(ctx context.Context, userID string) (*StudyPlan, error) {
	userID = NormalizePhone(userID)
	if s.db == nil {
		s.inMemoryMu.RLock()
		defer s.inMemoryMu.RUnlock()
		var latest *StudyPlan
		for _, p := range s.inMemoryPlans {
			if p.UserID == userID && p.Status == "ACTIVE" {
				if latest == nil || p.UpdatedAt.After(latest.UpdatedAt) {
					latest = p
				}
			}
		}
		if latest == nil {
			return nil, nil
		}
		pCopy := *latest
		return &pCopy, nil
	}

	var p StudyPlan
	var rawExamDate, rawCreated, rawUpdated interface{}
	var planJSON, docID, docURL, status sql.NullString
	err := s.db.QueryRowContext(ctx,
		`SELECT id, user_id, title, exam_date, plan_json, doc_id, doc_url, status, created_at, updated_at
		 FROM duit_plans WHERE user_id = ? AND status = 'ACTIVE' ORDER BY updated_at DESC LIMIT 1`, userID,
	).Scan(&p.ID, &p.UserID, &p.Title, &rawExamDate, &planJSON, &docID, &docURL, &status, &rawCreated, &rawUpdated)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if ed := parseFlexibleTime(rawExamDate); !ed.IsZero() {
		p.ExamDate = &ed
	}
	p.PlanJSON = planJSON.String
	p.DocID = docID.String
	p.DocURL = docURL.String
	p.Status = status.String
	p.CreatedAt = parseFlexibleTime(rawCreated)
	p.UpdatedAt = parseFlexibleTime(rawUpdated)
	return &p, nil
}

// UpdateScheduledTaskDueByKeyword shifts pending scheduled tasks matching any keyword to a new due timestamp.
func (s *Store) UpdateScheduledTaskDueByKeyword(ctx context.Context, userID, keyword string, newDue time.Time) (int, error) {
	userID = NormalizePhone(userID)
	kw := strings.ToLower(strings.TrimSpace(keyword))
	if kw == "" {
		return 0, nil
	}
	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		updated := 0
		for _, t := range s.inMemoryTasks {
			if t.UserID == userID && t.Status == "PENDING" && strings.Contains(strings.ToLower(t.Title), kw) {
				t.DueAt = newDue.UTC()
				updated++
			}
		}
		return updated, nil
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE duit_scheduled_tasks SET due_at = ? WHERE user_id = ? AND status = 'PENDING' AND LOWER(title) LIKE ?`,
		newDue.UTC(), userID, "%"+kw+"%",
	)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// ResetDigestTurnCount sets turns_since_update to 0 so concurrent messages do not spawn digest storms.
func (s *Store) ResetDigestTurnCount(ctx context.Context, userID string) error {
	userID = NormalizePhone(userID)
	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		if d, ok := s.inMemoryDigests[userID]; ok {
			d.TurnsSinceUpdate = 0
		}
		return nil
	}
	_, err := s.db.ExecContext(ctx,
		`UPDATE duit_user_digests SET turns_since_update = 0, updated_at = NOW() WHERE user_id = ?`, userID)
	return err
}

// SearchConversationTurns finds older chat turns for a user by keyword (newest first).
func (s *Store) SearchConversationTurns(ctx context.Context, userID, query string, limit int) ([]ConversationTurn, error) {
	userID = NormalizePhone(userID)
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, nil
	}
	if limit <= 0 || limit > 20 {
		limit = 10
	}
	like := "%" + query + "%"

	if s.db == nil {
		s.inMemoryMu.RLock()
		defer s.inMemoryMu.RUnlock()
		turns := s.inMemoryTurns[userID]
		var out []ConversationTurn
		for i := len(turns) - 1; i >= 0 && len(out) < limit; i-- {
			if strings.Contains(strings.ToLower(turns[i].Content), strings.ToLower(query)) {
				out = append(out, turns[i])
			}
		}
		return out, nil
	}

	rows, err := s.db.QueryContext(ctx,
		`SELECT role, content FROM duit_conversation_turns
		 WHERE user_id = ? AND content LIKE ?
		 ORDER BY id DESC LIMIT ?`,
		userID, like, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []ConversationTurn
	for rows.Next() {
		var t ConversationTurn
		if err := rows.Scan(&t.Role, &t.Content); err != nil {
			return nil, err
		}
		if len(t.Content) > 800 {
			t.Content = t.Content[:797] + "..."
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// CreateFeatureRequest inserts an OPEN request or returns the existing OPEN one for the same capability.
// created=false when an open request already existed.
func (s *Store) CreateFeatureRequest(ctx context.Context, userID, title, detail, capabilityKey string) (*FeatureRequest, bool, error) {
	userID = NormalizePhone(userID)
	title = strings.TrimSpace(title)
	detail = strings.TrimSpace(detail)
	capabilityKey = strings.ToLower(strings.TrimSpace(capabilityKey))
	if capabilityKey == "" {
		capabilityKey = "general_capability"
	}
	if title == "" {
		title = capabilityKey
	}
	if detail == "" {
		detail = title
	}
	now := time.Now()

	if existing, err := s.GetOpenFeatureRequest(ctx, userID, capabilityKey); err == nil && existing != nil {
		return existing, false, nil
	}

	b := make([]byte, 8)
	_, _ = rand.Read(b)
	fr := &FeatureRequest{
		ID:            fmt.Sprintf("fr_%s", hex.EncodeToString(b)),
		UserID:        userID,
		Title:         title,
		Detail:        detail,
		CapabilityKey: capabilityKey,
		Status:        "OPEN",
		CreatedAt:     now,
		UpdatedAt:     now,
	}

	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		s.inMemoryFeatures[userID] = append([]*FeatureRequest{fr}, s.inMemoryFeatures[userID]...)
		cp := *fr
		return &cp, true, nil
	}

	_, err := s.db.ExecContext(ctx,
		`INSERT INTO duit_feature_requests (id, user_id, title, detail, capability_key, status, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, 'OPEN', ?, ?)`,
		fr.ID, fr.UserID, fr.Title, fr.Detail, fr.CapabilityKey, fr.CreatedAt, fr.UpdatedAt,
	)
	if err != nil {
		return nil, false, err
	}
	return fr, true, nil
}

// GetOpenFeatureRequest returns the newest OPEN request for a capability key.
func (s *Store) GetOpenFeatureRequest(ctx context.Context, userID, capabilityKey string) (*FeatureRequest, error) {
	userID = NormalizePhone(userID)
	capabilityKey = strings.ToLower(strings.TrimSpace(capabilityKey))
	if s.db == nil {
		s.inMemoryMu.RLock()
		defer s.inMemoryMu.RUnlock()
		for _, fr := range s.inMemoryFeatures[userID] {
			if fr.Status == "OPEN" && fr.CapabilityKey == capabilityKey {
				cp := *fr
				return &cp, nil
			}
		}
		return nil, nil
	}

	var fr FeatureRequest
	var rawCreated, rawUpdated, rawNotified interface{}
	err := s.db.QueryRowContext(ctx,
		`SELECT id, user_id, title, detail, capability_key, status, created_at, updated_at, notified_at
		 FROM duit_feature_requests
		 WHERE user_id = ? AND capability_key = ? AND status = 'OPEN'
		 ORDER BY created_at DESC LIMIT 1`,
		userID, capabilityKey,
	).Scan(&fr.ID, &fr.UserID, &fr.Title, &fr.Detail, &fr.CapabilityKey, &fr.Status, &rawCreated, &rawUpdated, &rawNotified)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	fr.CreatedAt = parseFlexibleTime(rawCreated)
	fr.UpdatedAt = parseFlexibleTime(rawUpdated)
	if nt := parseFlexibleTime(rawNotified); !nt.IsZero() {
		fr.NotifiedAt = &nt
	}
	return &fr, nil
}

// ListFeatureRequests returns recent feature requests for a user.
func (s *Store) ListFeatureRequests(ctx context.Context, userID string, limit int) ([]*FeatureRequest, error) {
	userID = NormalizePhone(userID)
	if limit <= 0 || limit > 50 {
		limit = 10
	}
	if s.db == nil {
		s.inMemoryMu.RLock()
		defer s.inMemoryMu.RUnlock()
		list := s.inMemoryFeatures[userID]
		if len(list) > limit {
			list = list[:limit]
		}
		out := make([]*FeatureRequest, 0, len(list))
		for _, fr := range list {
			cp := *fr
			out = append(out, &cp)
		}
		return out, nil
	}

	rows, err := s.db.QueryContext(ctx,
		`SELECT id, user_id, title, detail, capability_key, status, created_at, updated_at, notified_at
		 FROM duit_feature_requests WHERE user_id = ? ORDER BY created_at DESC LIMIT ?`,
		userID, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanFeatureRequests(rows)
}

// ListOpenFeatureRequestsByCapability returns OPEN requests for a capability across users.
func (s *Store) ListOpenFeatureRequestsByCapability(ctx context.Context, capabilityKey string, limit int) ([]*FeatureRequest, error) {
	capabilityKey = strings.ToLower(strings.TrimSpace(capabilityKey))
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if s.db == nil {
		s.inMemoryMu.RLock()
		defer s.inMemoryMu.RUnlock()
		var out []*FeatureRequest
		for _, list := range s.inMemoryFeatures {
			for _, fr := range list {
				if fr.Status == "OPEN" && (capabilityKey == "" || fr.CapabilityKey == capabilityKey) {
					cp := *fr
					out = append(out, &cp)
					if len(out) >= limit {
						return out, nil
					}
				}
			}
		}
		return out, nil
	}

	var rows *sql.Rows
	var err error
	if capabilityKey == "" {
		rows, err = s.db.QueryContext(ctx,
			`SELECT id, user_id, title, detail, capability_key, status, created_at, updated_at, notified_at
			 FROM duit_feature_requests WHERE status = 'OPEN' ORDER BY created_at DESC LIMIT ?`, limit)
	} else {
		rows, err = s.db.QueryContext(ctx,
			`SELECT id, user_id, title, detail, capability_key, status, created_at, updated_at, notified_at
			 FROM duit_feature_requests WHERE status = 'OPEN' AND capability_key = ? ORDER BY created_at DESC LIMIT ?`,
			capabilityKey, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanFeatureRequests(rows)
}

// MarkFeatureRequestsShipped sets OPEN requests for a capability to SHIPPED.
func (s *Store) MarkFeatureRequestsShipped(ctx context.Context, capabilityKey string) (int, error) {
	capabilityKey = strings.ToLower(strings.TrimSpace(capabilityKey))
	if capabilityKey == "" {
		return 0, errors.New("capability_key required")
	}
	now := time.Now()
	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		n := 0
		for _, list := range s.inMemoryFeatures {
			for _, fr := range list {
				if fr.Status == "OPEN" && fr.CapabilityKey == capabilityKey {
					fr.Status = "SHIPPED"
					fr.UpdatedAt = now
					n++
				}
			}
		}
		return n, nil
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE duit_feature_requests SET status = 'SHIPPED', updated_at = ? WHERE capability_key = ? AND status = 'OPEN'`,
		now, capabilityKey,
	)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// ClaimShippedFeatureRequestsForNotify atomically moves SHIPPED -> NOTIFIED and returns claimed rows.
func (s *Store) ClaimShippedFeatureRequestsForNotify(ctx context.Context, limit int) ([]*FeatureRequest, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	now := time.Now()
	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		var out []*FeatureRequest
		for _, list := range s.inMemoryFeatures {
			for _, fr := range list {
				if fr.Status == "SHIPPED" {
					fr.Status = "NOTIFIED"
					fr.UpdatedAt = now
					fr.NotifiedAt = &now
					cp := *fr
					out = append(out, &cp)
					if len(out) >= limit {
						return out, nil
					}
				}
			}
		}
		return out, nil
	}

	rows, err := s.db.QueryContext(ctx,
		`SELECT id, user_id, title, detail, capability_key, status, created_at, updated_at, notified_at
		 FROM duit_feature_requests WHERE status = 'SHIPPED' ORDER BY updated_at ASC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	items, err := scanFeatureRequests(rows)
	_ = rows.Close()
	if err != nil {
		return nil, err
	}

	var claimed []*FeatureRequest
	for _, fr := range items {
		res, err := s.db.ExecContext(ctx,
			`UPDATE duit_feature_requests SET status = 'NOTIFIED', notified_at = ?, updated_at = ? WHERE id = ? AND status = 'SHIPPED'`,
			now, now, fr.ID,
		)
		if err != nil {
			continue
		}
		if n, _ := res.RowsAffected(); n == 1 {
			fr.Status = "NOTIFIED"
			fr.NotifiedAt = &now
			claimed = append(claimed, fr)
		}
	}
	return claimed, nil
}

func scanFeatureRequests(rows *sql.Rows) ([]*FeatureRequest, error) {
	var out []*FeatureRequest
	for rows.Next() {
		var fr FeatureRequest
		var rawCreated, rawUpdated, rawNotified interface{}
		if err := rows.Scan(&fr.ID, &fr.UserID, &fr.Title, &fr.Detail, &fr.CapabilityKey, &fr.Status, &rawCreated, &rawUpdated, &rawNotified); err != nil {
			return nil, err
		}
		fr.CreatedAt = parseFlexibleTime(rawCreated)
		fr.UpdatedAt = parseFlexibleTime(rawUpdated)
		if nt := parseFlexibleTime(rawNotified); !nt.IsZero() {
			fr.NotifiedAt = &nt
		}
		out = append(out, &fr)
	}
	return out, rows.Err()
}

// HasProactiveMarker returns whether a durable scheduler marker exists for the user/day key.
func (s *Store) HasProactiveMarker(ctx context.Context, userID, markerKey string) (bool, error) {
	userID = NormalizePhone(userID)
	markerKey = strings.TrimSpace(markerKey)
	if userID == "" || markerKey == "" {
		return false, nil
	}
	if s.db == nil {
		s.inMemoryMu.RLock()
		defer s.inMemoryMu.RUnlock()
		_, ok := s.inMemoryMarkers[userID+"|"+markerKey]
		return ok, nil
	}
	var val string
	err := s.db.QueryRowContext(ctx,
		`SELECT marker_value FROM duit_proactive_markers WHERE user_id = ? AND marker_key = ? LIMIT 1`,
		userID, markerKey,
	).Scan(&val)
	if err == sql.ErrNoRows {
		return false, nil
	}
	return err == nil, err
}

// GetProactiveMarker retrieves a durable scheduler marker value (empty string, false if missing).
func (s *Store) GetProactiveMarker(ctx context.Context, userID, markerKey string) (string, bool, error) {
	userID = NormalizePhone(userID)
	markerKey = strings.TrimSpace(markerKey)
	if userID == "" || markerKey == "" {
		return "", false, nil
	}
	if s.db == nil {
		s.inMemoryMu.RLock()
		defer s.inMemoryMu.RUnlock()
		val, ok := s.inMemoryMarkers[userID+"|"+markerKey]
		return val, ok, nil
	}
	var val string
	err := s.db.QueryRowContext(ctx,
		`SELECT marker_value FROM duit_proactive_markers WHERE user_id = ? AND marker_key = ? LIMIT 1`,
		userID, markerKey,
	).Scan(&val)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return val, true, nil
}

// SetProactiveMarker upserts a durable scheduler marker (survives process restart).
func (s *Store) SetProactiveMarker(ctx context.Context, userID, markerKey, value string) error {
	userID = NormalizePhone(userID)
	markerKey = strings.TrimSpace(markerKey)
	if userID == "" || markerKey == "" {
		return errors.New("user_id and marker_key required")
	}
	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		s.inMemoryMarkers[userID+"|"+markerKey] = value
		return nil
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO duit_proactive_markers (user_id, marker_key, marker_value, updated_at)
		 VALUES (?, ?, ?, NOW())
		 ON DUPLICATE KEY UPDATE marker_value = VALUES(marker_value), updated_at = NOW()`,
		userID, markerKey, value,
	)
	return err
}

// CreateAgentJob inserts a new PENDING agent job.
func (s *Store) CreateAgentJob(ctx context.Context, job *AgentJob) error {
	if job == nil {
		return errors.New("job is nil")
	}
	job.UserID = NormalizePhone(job.UserID)
	job.Title = strings.TrimSpace(job.Title)
	job.Instruction = strings.TrimSpace(job.Instruction)
	job.RepeatRule = NormalizeRepeatRule(job.RepeatRule)
	if job.UserID == "" || job.Title == "" || job.Instruction == "" {
		return errors.New("user_id, title, and instruction are required")
	}
	if job.ID == "" {
		b := make([]byte, 8)
		_, _ = rand.Read(b)
		job.ID = fmt.Sprintf("job_%s", hex.EncodeToString(b))
	}
	if job.Status == "" {
		job.Status = "PENDING"
	}
	if job.MaxSteps <= 0 {
		job.MaxSteps = 5
	}
	if job.AutoExecuteApproved {
		job.ConfirmWrites = false
	} else {
		job.ConfirmWrites = true
	}
	now := time.Now()
	if job.CreatedAt.IsZero() {
		job.CreatedAt = now
	}
	job.UpdatedAt = now
	if job.DueAt.IsZero() {
		job.DueAt = now.Add(time.Minute)
	}

	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		if s.inMemoryAgentJobs == nil {
			s.inMemoryAgentJobs = make(map[string]*AgentJob)
		}
		cp := *job
		s.inMemoryAgentJobs[job.ID] = &cp
		return nil
	}

	_, err := s.db.ExecContext(ctx, `INSERT INTO duit_agent_jobs
		(id, user_id, title, instruction, due_at, repeat_rule, status, confirm_writes, max_steps, retry_count, last_error, last_result, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		job.ID, job.UserID, job.Title, job.Instruction, job.DueAt, job.RepeatRule, job.Status,
		job.ConfirmWrites, job.MaxSteps, job.RetryCount, job.LastError, job.LastResult, job.CreatedAt, job.UpdatedAt,
	)
	return err
}

var repeatUnitRegex = regexp.MustCompile(`^(?:every_?)?(\d+)_?(min|mins|minute|minutes|m|hr|hrs|hour|hours|h|day|days|d)$`)

// NormalizeRepeatRule maps free-text cadence into stable scheduler tokens
// supporting minutes (clamped >= 5m: every_5m, every_15m, ...), hours, days, weekly, and weekdays.
func NormalizeRepeatRule(raw string) string {
	r := strings.ToLower(strings.TrimSpace(raw))
	r = strings.ReplaceAll(r, "-", "_")
	r = strings.ReplaceAll(r, " ", "_")
	switch r {
	case "", "none", "once", "one_shot", "oneshot":
		return ""
	case "daily", "every_day", "everyday", "each_day":
		return "daily"
	case "hourly", "every_hour", "each_hour":
		return "hourly"
	case "weekly", "every_week", "each_week":
		return "weekly"
	case "every_two_days", "every_other_day", "bi_daily":
		return "every_2d"
	case "every_three_days":
		return "every_3d"
	case "weekdays", "weekday", "every_weekday", "mon_fri", "mon-fri":
		return "weekdays"
	}
	if m := repeatUnitRegex.FindStringSubmatch(r); len(m) == 3 {
		n, err := strconv.Atoi(m[1])
		if err == nil && n > 0 {
			unit := m[2]
			switch {
			case strings.HasPrefix(unit, "m"):
				if n < 5 {
					n = 5 // minimum 5-minute poll cadence
				}
				return fmt.Sprintf("every_%dm", n)
			case strings.HasPrefix(unit, "h"):
				if n == 1 {
					return "hourly"
				}
				return fmt.Sprintf("every_%dh", n)
			case strings.HasPrefix(unit, "d"):
				if n == 1 {
					return "daily"
				}
				return fmt.Sprintf("every_%dd", n)
			}
		}
	}
	return r
}

// ParseRepeatRuleDuration returns the time interval for standardized repeat rules (every_Nm, every_Nh, every_Nd, daily, hourly, weekly).
func ParseRepeatRuleDuration(rule string) (time.Duration, bool) {
	norm := NormalizeRepeatRule(rule)
	switch norm {
	case "hourly":
		return time.Hour, true
	case "daily":
		return 24 * time.Hour, true
	case "weekly":
		return 7 * 24 * time.Hour, true
	}
	if m := repeatUnitRegex.FindStringSubmatch(norm); len(m) == 3 {
		n, err := strconv.Atoi(m[1])
		if err == nil && n > 0 {
			switch {
			case strings.HasPrefix(m[2], "m"):
				return time.Duration(n) * time.Minute, true
			case strings.HasPrefix(m[2], "h"):
				return time.Duration(n) * time.Hour, true
			case strings.HasPrefix(m[2], "d"):
				return time.Duration(n) * 24 * time.Hour, true
			}
		}
	}
	return 0, false
}

// ListAgentJobs returns non-completed jobs for a user.
func (s *Store) ListAgentJobs(ctx context.Context, userID string) ([]*AgentJob, error) {
	userID = NormalizePhone(userID)
	if s.db == nil {
		s.inMemoryMu.RLock()
		defer s.inMemoryMu.RUnlock()
		var out []*AgentJob
		for _, j := range s.inMemoryAgentJobs {
			if j != nil && j.UserID == userID && j.Status != "COMPLETED" && j.Status != "FAILED" {
				cp := *j
				out = append(out, &cp)
			}
		}
		return out, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, user_id, title, instruction, due_at, COALESCE(repeat_rule,''), status,
		COALESCE(confirm_writes, TRUE), COALESCE(max_steps,5), COALESCE(retry_count,0), COALESCE(last_error,''), COALESCE(last_result,''), created_at, updated_at
		FROM duit_agent_jobs WHERE user_id = ? AND status IN ('PENDING','RUNNING','PAUSED') ORDER BY due_at ASC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanAgentJobs(rows)
}

// GetDueAgentJobs returns PENDING jobs that are due.
func (s *Store) GetDueAgentJobs(ctx context.Context, targetTime ...time.Time) ([]*AgentJob, error) {
	now := time.Now()
	if len(targetTime) > 0 && !targetTime[0].IsZero() {
		now = targetTime[0]
	}
	if s.db == nil {
		s.inMemoryMu.RLock()
		defer s.inMemoryMu.RUnlock()
		var out []*AgentJob
		for _, j := range s.inMemoryAgentJobs {
			if j != nil && j.Status == "PENDING" && !j.DueAt.After(now) {
				cp := *j
				out = append(out, &cp)
			}
		}
		return out, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, user_id, title, instruction, due_at, COALESCE(repeat_rule,''), status,
		COALESCE(confirm_writes, TRUE), COALESCE(max_steps,5), COALESCE(retry_count,0), COALESCE(last_error,''), COALESCE(last_result,''), created_at, updated_at
		FROM duit_agent_jobs WHERE status = 'PENDING' AND due_at <= ? ORDER BY due_at ASC LIMIT 50`, now.UTC())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanAgentJobs(rows)
}

// ClaimAgentJob atomically moves PENDING -> RUNNING.
func (s *Store) ClaimAgentJob(ctx context.Context, jobID string) (bool, error) {
	jobID = strings.TrimSpace(jobID)
	if jobID == "" {
		return false, errors.New("job id required")
	}
	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		j, ok := s.inMemoryAgentJobs[jobID]
		if !ok || j.Status != "PENDING" {
			return false, nil
		}
		j.Status = "RUNNING"
		j.UpdatedAt = time.Now()
		return true, nil
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE duit_agent_jobs SET status = 'RUNNING', updated_at = NOW() WHERE id = ? AND status = 'PENDING'`, jobID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// CompleteAgentJobRun stores result and either reschedules (PENDING) or completes.
func (s *Store) CompleteAgentJobRun(ctx context.Context, jobID, result string, nextDue *time.Time) error {
	jobID = strings.TrimSpace(jobID)
	result = strings.TrimSpace(result)
	if len(result) > 4000 {
		result = result[:3997] + "..."
	}
	now := time.Now()
	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		j, ok := s.inMemoryAgentJobs[jobID]
		if !ok {
			return errors.New("job not found")
		}
		j.LastResult = result
		j.LastError = ""
		j.RetryCount = 0
		j.UpdatedAt = now
		if nextDue != nil {
			j.DueAt = *nextDue
			j.Status = "PENDING"
		} else {
			j.Status = "COMPLETED"
		}
		return nil
	}
	if nextDue != nil {
		_, err := s.db.ExecContext(ctx, `UPDATE duit_agent_jobs SET status='PENDING', due_at=?, last_result=?, last_error='', retry_count=0, updated_at=? WHERE id=?`,
			*nextDue, result, now, jobID)
		return err
	}
	_, err := s.db.ExecContext(ctx, `UPDATE duit_agent_jobs SET status='COMPLETED', last_result=?, last_error='', retry_count=0, updated_at=? WHERE id=?`,
		result, now, jobID)
	return err
}

// FailAgentJobRun records failure and optionally retries later.
func (s *Store) FailAgentJobRun(ctx context.Context, jobID, errMsg string, nextDue time.Time, final bool) error {
	jobID = strings.TrimSpace(jobID)
	if len(errMsg) > 1000 {
		errMsg = errMsg[:997] + "..."
	}
	now := time.Now()
	status := "PENDING"
	if final {
		status = "FAILED"
	}
	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		j, ok := s.inMemoryAgentJobs[jobID]
		if !ok {
			return errors.New("job not found")
		}
		j.RetryCount++
		j.LastError = errMsg
		j.UpdatedAt = now
		j.Status = status
		if !final {
			j.DueAt = nextDue
		}
		return nil
	}
	_, err := s.db.ExecContext(ctx, `UPDATE duit_agent_jobs SET status=?, due_at=?, last_error=?, retry_count=retry_count+1, updated_at=? WHERE id=?`,
		status, nextDue, errMsg, now, jobID)
	return err
}

// CancelAgentJob marks a user's job completed/cancelled.
func (s *Store) CancelAgentJob(ctx context.Context, userID, jobID string) error {
	userID = NormalizePhone(userID)
	jobID = strings.TrimSpace(jobID)
	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		j, ok := s.inMemoryAgentJobs[jobID]
		if !ok || j.UserID != userID {
			return errors.New("job not found")
		}
		j.Status = "COMPLETED"
		j.UpdatedAt = time.Now()
		return nil
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE duit_agent_jobs SET status='COMPLETED', updated_at=NOW() WHERE id=? AND user_id=? AND status IN ('PENDING','PAUSED','RUNNING')`,
		jobID, userID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return errors.New("job not found")
	}
	return nil
}

// FindAgentJobByTitle finds a pending/paused job with matching title for dedupe.
func (s *Store) FindAgentJobByTitle(ctx context.Context, userID, title string) (*AgentJob, error) {
	userID = NormalizePhone(userID)
	title = strings.TrimSpace(title)
	jobs, err := s.ListAgentJobs(ctx, userID)
	if err != nil {
		return nil, err
	}
	for _, j := range jobs {
		if strings.EqualFold(strings.TrimSpace(j.Title), title) {
			return j, nil
		}
	}
	return nil, nil
}

// UpdateAgentJob updates mutable fields of an existing job and sets it PENDING.
func (s *Store) UpdateAgentJob(ctx context.Context, job *AgentJob) error {
	if job == nil || job.ID == "" {
		return errors.New("job id required")
	}
	job.RepeatRule = NormalizeRepeatRule(job.RepeatRule)
	job.UpdatedAt = time.Now()
	job.Status = "PENDING"
	if job.MaxSteps <= 0 {
		job.MaxSteps = 5
	}
	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		existing, ok := s.inMemoryAgentJobs[job.ID]
		if !ok {
			return errors.New("job not found")
		}
		existing.Title = job.Title
		existing.Instruction = job.Instruction
		existing.DueAt = job.DueAt
		existing.RepeatRule = job.RepeatRule
		existing.ConfirmWrites = job.ConfirmWrites
		existing.MaxSteps = job.MaxSteps
		existing.Status = "PENDING"
		existing.UpdatedAt = job.UpdatedAt
		return nil
	}
	_, err := s.db.ExecContext(ctx, `UPDATE duit_agent_jobs SET title=?, instruction=?, due_at=?, repeat_rule=?, confirm_writes=?, max_steps=?, status='PENDING', updated_at=? WHERE id=?`,
		job.Title, job.Instruction, job.DueAt, job.RepeatRule, job.ConfirmWrites, job.MaxSteps, job.UpdatedAt, job.ID)
	return err
}

// GetAgentJob fetches a single AgentJob by ID cleanly from TiDB or memory.
func (s *Store) GetAgentJob(ctx context.Context, jobID string) (*AgentJob, error) {
	jobID = strings.TrimSpace(jobID)
	if jobID == "" {
		return nil, errors.New("job id required")
	}
	if s.db == nil {
		s.inMemoryMu.RLock()
		defer s.inMemoryMu.RUnlock()
		if j, ok := s.inMemoryAgentJobs[jobID]; ok && j != nil {
			cp := *j
			return &cp, nil
		}
		return nil, errors.New("job not found")
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, user_id, title, instruction, due_at, COALESCE(repeat_rule,''), status,
		COALESCE(confirm_writes, TRUE), COALESCE(max_steps,5), COALESCE(retry_count,0), COALESCE(last_error,''), COALESCE(last_result,''), created_at, updated_at
		FROM duit_agent_jobs WHERE id = ? LIMIT 1`, jobID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	jobs, err := scanAgentJobs(rows)
	if err != nil {
		return nil, err
	}
	if len(jobs) == 0 {
		return nil, errors.New("job not found")
	}
	return jobs[0], nil
}

func scanAgentJobs(rows *sql.Rows) ([]*AgentJob, error) {
	var out []*AgentJob
	for rows.Next() {
		var j AgentJob
		var rawDue, rawCreated, rawUpdated interface{}
		if err := rows.Scan(&j.ID, &j.UserID, &j.Title, &j.Instruction, &rawDue, &j.RepeatRule, &j.Status,
			&j.ConfirmWrites, &j.MaxSteps, &j.RetryCount, &j.LastError, &j.LastResult, &rawCreated, &rawUpdated); err != nil {
			return nil, err
		}
		j.DueAt = parseFlexibleTime(rawDue)
		j.CreatedAt = parseFlexibleTime(rawCreated)
		j.UpdatedAt = parseFlexibleTime(rawUpdated)
		cp := j
		out = append(out, &cp)
	}
	return out, rows.Err()
}

// RecoverStaleRunningWork resets scheduled tasks stuck in SENDING or agent jobs stuck in RUNNING
// past staleAfter back to PENDING so crash/OOM restarts never orphan due work.
func (s *Store) RecoverStaleRunningWork(ctx context.Context, staleAfter time.Duration) (int, error) {
	if staleAfter <= 0 {
		staleAfter = 5 * time.Minute
	}
	now := time.Now().UTC()
	cutoff := now.Add(-staleAfter)
	recovered := 0

	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		for _, t := range s.inMemoryTasks {
			if t != nil && t.Status == "SENDING" && !t.DueAt.After(cutoff) {
				t.Status = "PENDING"
				t.RetryCount++
				t.LastError = "recovered after interrupted run"
				recovered++
			}
		}
		for _, j := range s.inMemoryAgentJobs {
			if j != nil && j.Status == "RUNNING" && !j.UpdatedAt.After(cutoff) {
				j.Status = "PENDING"
				j.RetryCount++
				j.LastError = "recovered after interrupted run"
				j.UpdatedAt = now
				recovered++
			}
		}
		return recovered, nil
	}

	if res1, err1 := s.db.ExecContext(ctx,
		`UPDATE duit_scheduled_tasks
		 SET status = 'PENDING', retry_count = retry_count + 1, last_error = 'recovered after interrupted run'
		 WHERE status = 'SENDING' AND due_at <= ?`, cutoff); err1 == nil {
		if n, _ := res1.RowsAffected(); n > 0 {
			recovered += int(n)
		}
	}
	if res2, err2 := s.db.ExecContext(ctx,
		`UPDATE duit_agent_jobs
		 SET status = 'PENDING', retry_count = retry_count + 1, last_error = 'recovered after interrupted run', updated_at = NOW()
		 WHERE status = 'RUNNING' AND updated_at <= ?`, cutoff); err2 == nil {
		if n, _ := res2.RowsAffected(); n > 0 {
			recovered += int(n)
		}
	}
	return recovered, nil
}

// UpsertWorkspaceArtifact records or refreshes a user's Google Drive/Docs/Sheets/Slides/Forms artifact.
func (s *Store) UpsertWorkspaceArtifact(ctx context.Context, art *WorkspaceArtifact) error {
	if art == nil {
		return nil
	}
	userID := NormalizePhone(art.UserID)
	artType := strings.ToLower(strings.TrimSpace(art.ArtifactType))
	artID := strings.TrimSpace(art.ArtifactID)
	if userID == "" || artType == "" || artID == "" {
		return nil
	}
	title := strings.TrimSpace(art.Title)
	url := strings.TrimSpace(art.URL)
	now := time.Now().UTC()

	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		list := s.inMemoryArtifacts[userID]
		for _, cur := range list {
			if cur.ArtifactType == artType && cur.ArtifactID == artID {
				if title != "" {
					cur.Title = title
				}
				if url != "" {
					cur.URL = url
				}
				cur.UpdatedAt = now
				return nil
			}
		}
		s.inMemoryArtifacts[userID] = append(list, &WorkspaceArtifact{
			UserID:       userID,
			ArtifactType: artType,
			ArtifactID:   artID,
			Title:        title,
			URL:          url,
			UpdatedAt:    now,
		})
		return nil
	}

	_, err := s.db.ExecContext(ctx, `INSERT INTO duit_workspace_artifacts (user_id, artifact_type, artifact_id, title, url, updated_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON DUPLICATE KEY UPDATE
			title = IF(VALUES(title) <> '', VALUES(title), title),
			url = IF(VALUES(url) <> '', VALUES(url), url),
			updated_at = VALUES(updated_at)`,
		userID, artType, artID, title, url, now,
	)
	return err
}

// ListRecentWorkspaceArtifacts returns the most recently touched Workspace artifacts for a user.
func (s *Store) ListRecentWorkspaceArtifacts(ctx context.Context, userID string, limit int) ([]*WorkspaceArtifact, error) {
	userID = NormalizePhone(userID)
	if userID == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = 12
	}

	if s.db == nil {
		s.inMemoryMu.RLock()
		defer s.inMemoryMu.RUnlock()
		src := s.inMemoryArtifacts[userID]
		out := make([]*WorkspaceArtifact, 0, len(src))
		for _, a := range src {
			cp := *a
			out = append(out, &cp)
		}
		sort.Slice(out, func(i, j int) bool {
			return out[i].UpdatedAt.After(out[j].UpdatedAt)
		})
		if len(out) > limit {
			out = out[:limit]
		}
		return out, nil
	}

	rows, err := s.db.QueryContext(ctx,
		`SELECT user_id, artifact_type, artifact_id, title, url, updated_at
		 FROM duit_workspace_artifacts
		 WHERE user_id = ?
		 ORDER BY updated_at DESC
		 LIMIT ?`, userID, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []*WorkspaceArtifact
	for rows.Next() {
		var a WorkspaceArtifact
		var rawUpdated interface{}
		if err := rows.Scan(&a.UserID, &a.ArtifactType, &a.ArtifactID, &a.Title, &a.URL, &rawUpdated); err != nil {
			return nil, err
		}
		a.UpdatedAt = parseFlexibleTime(rawUpdated)
		cp := a
		out = append(out, &cp)
	}
	return out, rows.Err()
}
