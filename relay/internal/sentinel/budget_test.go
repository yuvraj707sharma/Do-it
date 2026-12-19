package sentinel

import (
	"strings"
	"testing"
)

func TestBudgetManager_CapEnforcementAndBypass(t *testing.T) {
	mgr := NewBudgetManager(0.30)
	userID := "user_test_budget"

	// Initial turn allowed
	allowed, _ := mgr.CheckBudget(userID, "en")
	if !allowed {
		t.Fatalf("expected initial budget allowed")
	}

	// Record $0.35 spend
	mgr.RecordSpend(userID, 0.35)

	// Next LLM turn blocked
	allowed, notice := mgr.CheckBudget(userID, "en")
	if allowed {
		t.Fatalf("expected budget block when spend exceeded cap")
	}
	if !strings.Contains(notice, "DUIT daily limit reached") {
		t.Fatalf("unexpected notice: %s", notice)
	}

	// Check Hindi notice
	_, noticeHi := mgr.CheckBudget(userID, "hi")
	if !strings.Contains(noticeHi, "दैनिक सीमा समाप्त") {
		t.Fatalf("expected Hindi notice: %s", noticeHi)
	}

	// Stage 1 commands MUST bypass LLM check
	if !IsStage1BypassCommand("status") {
		t.Fatalf("status should be bypass")
	}
	if !IsStage1BypassCommand("YES CF-ABCD") {
		t.Fatalf("YES confirmation should be bypass")
	}
	if !IsStage1BypassCommand("NO") {
		t.Fatalf("NO should be bypass")
	}
}

func TestBudgetManager_CustomUserCaps(t *testing.T) {
	mgr := NewBudgetManager(1.00)
	vipUser := "user_vip"
	customUser := "user_custom"
	normalUser := "user_normal"

	// 1. Verify default cap is $1.00
	if mgr.GetUserCap(normalUser) != 1.00 {
		t.Fatalf("expected default cap 1.00, got: %f", mgr.GetUserCap(normalUser))
	}

	// 2. Custom cap of $2.50
	mgr.SetUserCap(customUser, 2.50)
	if mgr.GetUserCap(customUser) != 2.50 {
		t.Fatalf("expected custom cap 2.50, got: %f", mgr.GetUserCap(customUser))
	}

	// Spend $1.20: normal user blocked, custom user allowed
	mgr.RecordSpend(normalUser, 1.20)
	mgr.RecordSpend(customUser, 1.20)

	allowed, _ := mgr.CheckBudget(normalUser, "en")
	if allowed {
		t.Fatalf("expected normal user to be blocked after 1.20 spend")
	}

	allowed, _ = mgr.CheckBudget(customUser, "en")
	if !allowed {
		t.Fatalf("expected custom user to be allowed with $2.50 cap after 1.20 spend")
	}

	// 3. VIP user with 0 (unlimited)
	mgr.SetUserCap(vipUser, 0)
	mgr.RecordSpend(vipUser, 100.0) // huge spend
	allowed, _ = mgr.CheckBudget(vipUser, "en")
	if !allowed {
		t.Fatalf("expected VIP user with 0 cap to be unlimited")
	}

	// 4. SetDefaultCap updates default
	mgr.SetDefaultCap(3.00)
	if mgr.GetUserCap("new_user") != 3.00 {
		t.Fatalf("expected updated default cap 3.00, got: %f", mgr.GetUserCap("new_user"))
	}
}
