package config

import (
	"os"
	"testing"
)

func TestLoadFromEnv_FailFastOnMissingKeys(t *testing.T) {
	origRoot := os.Getenv("SYSTEMROOT")
	os.Clearenv()
	if origRoot != "" {
		_ = os.Setenv("SYSTEMROOT", origRoot)
	}

	// Missing SESSION_ENCRYPTION_KEY
	_, err := LoadFromEnv()
	if err == nil {
		t.Fatalf("expected error when SESSION_ENCRYPTION_KEY is missing")
	}

	// Invalid length SESSION_ENCRYPTION_KEY
	_ = os.Setenv("SESSION_ENCRYPTION_KEY", "too_short")
	_, err = LoadFromEnv()
	if err != ErrInvalidEncryptionKey {
		t.Fatalf("expected ErrInvalidEncryptionKey, got %v", err)
	}

	// Set valid 64-char key
	_ = os.Setenv("SESSION_ENCRYPTION_KEY", "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")

	// Missing GATEWAY_SHARED_SECRET
	_, err = LoadFromEnv()
	if err == nil {
		t.Fatalf("expected error when GATEWAY_SHARED_SECRET is missing")
	}

	// Set GATEWAY_SHARED_SECRET
	_ = os.Setenv("GATEWAY_SHARED_SECRET", "super-secret-loopback-key-here")

	// Now should succeed with defaults
	cfg, err := LoadFromEnv()
	if err != nil {
		t.Fatalf("unexpected error loading config: %v", err)
	}

	if cfg.PortRelay != 5122 || cfg.PortBrain != 8000 {
		t.Fatalf("unexpected default ports: %+v", cfg)
	}
	if cfg.PromptBundleVersion != "" {
		t.Fatalf("expected unset DUIT_PROMPT_BUNDLE_VERSION to remain empty (single source of truth in session), got %q", cfg.PromptBundleVersion)
	}
}
