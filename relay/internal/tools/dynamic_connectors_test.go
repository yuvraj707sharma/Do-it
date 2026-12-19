package tools

import (
	"context"
	"testing"

	"duit.company/relay/internal/sentinel"
	"duit.company/relay/internal/store"
)

func TestDynamicConnectors_TemplateAndCustomSecurity(t *testing.T) {
	ctx := context.Background()
	st := store.NewInMemoryStore()
	mgr := NewToolManager(nil)
	mgr.SetStore(st)

	// SSRF / insecure scheme must be rejected at registration time
	if _, err := mgr.ManageCustomConnector(ctx, "u1", map[string]interface{}{
		"action":       "register",
		"connector_id": "bad_local",
		"base_url":     "http://127.0.0.1:8080",
	}); err == nil {
		t.Fatalf("expected non-HTTPS loopback URL to be rejected")
	}

	// Built-in template install should succeed
	msg, err := mgr.ManageCustomConnector(ctx, "u1", map[string]interface{}{
		"action":       "install_template",
		"connector_id": "stripe",
	})
	if err != nil {
		t.Fatalf("install_template failed: %v", err)
	}
	if msg == "" {
		t.Fatalf("expected install message")
	}

	// Sentinel policy checks
	if got := DynamicConnectorPolicyAction("dynamic_connector_action", map[string]interface{}{"method": "GET"}); got != sentinel.ActionReadOnly {
		t.Fatalf("expected GET to be read-only, got %v", got)
	}
	if got := DynamicConnectorPolicyAction("dynamic_connector_action", map[string]interface{}{"method": "POST"}); got != sentinel.ActionGatedWrite {
		t.Fatalf("expected POST to be gated write, got %v", got)
	}
	if got := DynamicConnectorPolicyAction("custom_connector_manage", map[string]interface{}{"action": "list"}); got != sentinel.ActionReadOnly {
		t.Fatalf("expected list to be read-only, got %v", got)
	}
}
