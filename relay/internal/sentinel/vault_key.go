package sentinel

import (
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strings"
)

// NewVaultFromSecret accepts either:
//   - a base64-encoded 32-byte key (44 chars, from `openssl rand -base64 32`), or
//   - a hex-encoded 32-byte key (64 chars, from `openssl rand -hex 32`).
func NewVaultFromSecret(secret string) (*Vault, error) {
	secret = strings.TrimSpace(secret)
	if secret == "" {
		return nil, fmt.Errorf("vault key is empty")
	}

	// Hex form: 64 hex chars -> 32 bytes -> re-encode as base64 for NewVaultFromBase64.
	if raw, err := hex.DecodeString(secret); err == nil && len(raw) == 32 {
		return NewVaultFromBase64(base64.StdEncoding.EncodeToString(raw))
	}

	return NewVaultFromBase64(secret)
}
