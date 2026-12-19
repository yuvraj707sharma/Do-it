package sentinel

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"
)

const (
	DefaultDailyUserBudgetUSD = 1.00
	NoticeEnglish             = "DUIT daily limit reached (resets at 12:00 AM IST). Basic commands (status, help, stop all) still work."
	NoticeHindi               = "DUIT की दैनिक सीमा समाप्त हो गई है (रात 12:00 बजे IST पर रीसेट होगी)। बुनियादी आदेश (status, help, stop all) अभी भी काम कर रहे हैं।"
)

var budgetLocIST = time.FixedZone("IST", 5*3600+30*60)

// CurrentISTDate returns the current date string (YYYY-MM-DD) in Indian Standard Time (UTC+5:30).
func CurrentISTDate() string {
	return time.Now().In(budgetLocIST).Format("2006-01-02")
}

// BudgetStore defines persistent storage for user daily spend.
type BudgetStore interface {
	GetDailySpend(ctx context.Context, userID, dateIST string) (float64, error)
	RecordDailyUsage(ctx context.Context, userID, dateIST string, inputTokens, outputTokens, cachedTokens int, costUSD float64) error
}

// UserDailyUsage tracks spend for a user on a specific date.
type UserDailyUsage struct {
	UserID       string  `json:"user_id"`
	DateIST      string  `json:"date_ist"`
	InputTokens  uint64  `json:"input_tokens"`
	OutputTokens uint64  `json:"output_tokens"`
	CachedTokens uint64  `json:"cached_tokens"`
	EstimatedUSD float64 `json:"estimated_usd"`
}

// BudgetManager tracks and enforces the per-user daily spend cap with TiDB persistence.
type BudgetManager struct {
	mu         sync.RWMutex
	usage      map[string]float64 // key: "userID:dateIST" -> spend USD
	customCaps map[string]float64 // key: userID -> custom cap USD (<=0 means unlimited)
	dailyCap   float64
	store      BudgetStore
}

// NewBudgetManager initializes a budget manager with the default $1.00 cap.
func NewBudgetManager(capUSD float64) *BudgetManager {
	if capUSD <= 0 {
		capUSD = DefaultDailyUserBudgetUSD
	}
	return &BudgetManager{
		usage:      make(map[string]float64),
		customCaps: make(map[string]float64),
		dailyCap:   capUSD,
	}
}

// SetUserCap sets a custom daily budget limit for a specific user (capUSD <= 0 means unlimited).
func (b *BudgetManager) SetUserCap(userID string, capUSD float64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.customCaps == nil {
		b.customCaps = make(map[string]float64)
	}
	b.customCaps[userID] = capUSD
}

// GetUserCap returns the effective daily budget limit for a user.
func (b *BudgetManager) GetUserCap(userID string) float64 {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if capUSD, exists := b.customCaps[userID]; exists {
		return capUSD
	}
	return b.dailyCap
}

// SetDefaultCap sets the global default daily budget limit for all users without custom caps.
func (b *BudgetManager) SetDefaultCap(capUSD float64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if capUSD > 0 {
		b.dailyCap = capUSD
	}
}

// GetDefaultCap returns the global default daily budget limit.
func (b *BudgetManager) GetDefaultCap() float64 {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.dailyCap
}

// SetStore configures the persistent TiDB/Neon storage backend.
func (b *BudgetManager) SetStore(s BudgetStore) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.store = s
}

// IsStage1BypassCommand checks if a query is a zero-LLM fast path command.
func IsStage1BypassCommand(text string) bool {
	clean := strings.ToLower(strings.TrimSpace(text))
	if clean == "status" || clean == "help" || clean == "stop all" || clean == "stop" || clean == "no" || clean == "hi" || clean == "hello" || clean == "hey" || clean == "delete my data" {
		return true
	}
	if clean == "/status" || clean == "/help" || clean == "/stop" || clean == "/start" {
		return true
	}
	if strings.HasPrefix(clean, "yes ") || strings.HasPrefix(clean, "confirm ") || strings.HasPrefix(clean, "connect ") || strings.HasPrefix(clean, "/admin") {
		return true
	}
	return false
}

// CheckBudget returns true if the user has budget remaining, or false with the deterministic notice.
// Automatically rehydrates usage from TiDB on process restart without holding locks over network I/O.
func (b *BudgetManager) CheckBudget(userID, preferredLang string) (allowed bool, notice string) {
	dateIST := CurrentISTDate()
	key := fmt.Sprintf("%s:%s", userID, dateIST)

	b.mu.RLock()
	spend, exists := b.usage[key]
	st := b.store
	b.mu.RUnlock()

	var dbSpend float64
	var dbErr error
	var hydrated bool
	if !exists && st != nil {
		// Rehydrate today's accumulated spend from persistent storage outside the mutex lock.
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		dbSpend, dbErr = st.GetDailySpend(ctx, userID, dateIST)
		cancel()
		if dbErr == nil {
			hydrated = true
		}
	}

	b.mu.Lock()
	if curSpend, curExists := b.usage[key]; curExists {
		spend = curSpend
	} else if hydrated {
		spend = dbSpend
		b.usage[key] = spend
	}

	effectiveCap := b.dailyCap
	if customCap, hasCustom := b.customCaps[userID]; hasCustom {
		if customCap <= 0 {
			// <= 0 signifies unlimited budget for this VIP user
			b.mu.Unlock()
			return true, ""
		}
		effectiveCap = customCap
	}
	b.mu.Unlock()

	if spend >= effectiveCap {
		if strings.ToLower(preferredLang) == "hindi" || strings.ToLower(preferredLang) == "hi" {
			return false, NoticeHindi
		}
		return false, NoticeEnglish
	}
	return true, ""
}

// RecordSpend records financial spend for a user's LLM turn.
func (b *BudgetManager) RecordSpend(userID string, amountUSD float64) {
	b.RecordSpendTokens(userID, 0, 0, 0, amountUSD)
}

// RecordSpendTokens records exact tokens and financial spend, persisting to TiDB.
func (b *BudgetManager) RecordSpendTokens(userID string, inputTokens, outputTokens, cachedTokens int, costUSD float64) {
	dateIST := CurrentISTDate()
	key := fmt.Sprintf("%s:%s", userID, dateIST)

	b.mu.Lock()
	b.usage[key] += costUSD
	if len(b.usage) > 256 {
		suffix := ":" + dateIST
		for k := range b.usage {
			if !strings.HasSuffix(k, suffix) {
				delete(b.usage, k)
			}
		}
	}
	st := b.store
	b.mu.Unlock()

	if st != nil {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = st.RecordDailyUsage(ctx, userID, dateIST, inputTokens, outputTokens, cachedTokens, costUSD)
		}()
	}
}

// ResetBudget resets today's in-memory spend for a user.
func (b *BudgetManager) ResetBudget(userID string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	dateIST := CurrentISTDate()
	key := fmt.Sprintf("%s:%s", userID, dateIST)
	b.usage[key] = 0.0
}
