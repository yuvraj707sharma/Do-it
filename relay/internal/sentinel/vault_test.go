package sentinel

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"testing"
)

func TestVault_RoundtripSuccess(t *testing.T) {
	key := make([]byte, 32)
	_, _ = rand.Read(key)

	vault, err := NewVault(key)
	if err != nil {
		t.Fatalf("failed to create vault: %v", err)
	}

	userID := "user_15550000000"
	plaintext := []byte("secret_oauth_token_ya29.a0AfH6SM...")

	encrypted, err := vault.Encrypt(plaintext, userID)
	if err != nil {
		t.Fatalf("encryption failed: %v", err)
	}

	decrypted, err := vault.Decrypt(encrypted, userID)
	if err != nil {
		t.Fatalf("decryption failed: %v", err)
	}

	if !bytes.Equal(plaintext, decrypted) {
		t.Fatalf("decrypted text mismatch")
	}
}

func TestVault_UserAADBindingPreventsUserSwap(t *testing.T) {
	key := make([]byte, 32)
	_, _ = rand.Read(key)

	vault, _ := NewVault(key)
	userA := "user_alice"
	userB := "user_bob"
	plaintext := []byte("confidential_data")

	encrypted, err := vault.Encrypt(plaintext, userA)
	if err != nil {
		t.Fatalf("encrypt error: %v", err)
	}

	// Attempting to decrypt with userB MUST fail
	_, err = vault.Decrypt(encrypted, userB)
	if err == nil {
		t.Fatalf("expected error when decrypting with different user ID, got nil")
	}
}

func TestVault_TamperedCiphertextFails(t *testing.T) {
	key := make([]byte, 32)
	_, _ = rand.Read(key)

	vault, _ := NewVault(key)
	userID := "user_test"
	plaintext := []byte("original_payload")

	encrypted, err := vault.Encrypt(plaintext, userID)
	if err != nil {
		t.Fatalf("encrypt error: %v", err)
	}

	raw, _ := base64.StdEncoding.DecodeString(encrypted)
	// Tamper with the last byte
	raw[len(raw)-1] ^= 0xFF
	tampered := base64.StdEncoding.EncodeToString(raw)

	_, err = vault.Decrypt(tampered, userID)
	if err == nil {
		t.Fatalf("expected tampering error, got nil")
	}
}
