package tools

import (
	"context"
	"strings"
	"testing"

	"duit.company/relay/internal/sentinel"
	"duit.company/relay/internal/store"
)

func TestFeatureRequest_CreateDedupeAndHistorySearch(t *testing.T) {
	st := store.NewInMemoryStore()
	mgr := NewToolManager(nil)
	mgr.SetStore(st)
	ctx := context.Background()
	userID := "919999999999"

	out, err := mgr.ExecuteAction(ctx, userID, "feature_request", map[string]interface{}{
		"action":         "create",
		"title":          "Send stock news to WhatsApp group",
		"detail":         "Fetch 4-5 stock headlines and post them into my founder group",
		"capability_key": "whatsapp_group_send",
	})
	if err != nil {
		t.Fatalf("create feature request: %v", err)
	}
	if !strings.Contains(out, "Logged feature request") {
		t.Fatalf("expected logged message, got: %s", out)
	}

	out2, err := mgr.ExecuteAction(ctx, userID, "feature_request", map[string]interface{}{
		"action":         "create",
		"capability_key": "send_to_group",
		"detail":         "same ask again",
	})
	if err != nil {
		t.Fatalf("dedupe feature request: %v", err)
	}
	if !strings.Contains(out2, "Already tracked") {
		t.Fatalf("expected dedupe message, got: %s", out2)
	}

	if cat := sentinel.CategorizeToolAction("feature_request", "create"); cat != sentinel.ActionOwnerLocalWrite {
		t.Fatalf("expected OWNER_LOCAL_WRITE for feature_request create, got %s", cat)
	}
	if cat := sentinel.CategorizeToolAction("memory_manage", "save_fact"); cat != sentinel.ActionOwnerLocalWrite {
		t.Fatalf("expected OWNER_LOCAL_WRITE for memory save, got %s", cat)
	}
	if cat := sentinel.CategorizeToolAction("memory_manage", "search_history"); cat != sentinel.ActionReadOnly {
		t.Fatalf("expected READ_ONLY for memory search, got %s", cat)
	}

	_ = st.SaveConversationTurn(ctx, userID, "user", "I want Nvidia and TCS stock updates from moneycontrol")
	_ = st.SaveConversationTurn(ctx, userID, "assistant", "I can fetch headlines into this chat.")
	_ = st.SaveConversationTurn(ctx, userID, "user", "also remind me about exam on Dec 4")

	searchOut, err := mgr.ExecuteAction(ctx, userID, "memory_manage", map[string]interface{}{
		"action": "search_history",
		"query":  "stock",
	})
	if err != nil {
		t.Fatalf("search_history: %v", err)
	}
	if !strings.Contains(strings.ToLower(searchOut), "stock") {
		t.Fatalf("expected stock match in history search, got: %s", searchOut)
	}

	_, _ = st.SaveUserMemory(ctx, userID, "User prefers short WhatsApp replies", "preference")
	mem2, err := st.SaveUserMemory(ctx, userID, "user prefers short whatsapp replies", "preference")
	if err != nil {
		t.Fatalf("memory dedupe save: %v", err)
	}
	list, err := st.GetUserMemories(ctx, userID, 15)
	if err != nil {
		t.Fatalf("list memories: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("expected 1 deduped memory, got %d (latest id=%s)", len(list), mem2.ID)
	}
}

func TestNormalizeCapabilityKey(t *testing.T) {
	if got := NormalizeCapabilityKey("send to group"); got != "whatsapp_group_send" {
		t.Fatalf("expected whatsapp_group_send, got %s", got)
	}
	if got := NormalizeCapabilityKey("ai_image_generation"); got != "ai_image_generation" {
		t.Fatalf("expected ai_image_generation, got %s", got)
	}
}
