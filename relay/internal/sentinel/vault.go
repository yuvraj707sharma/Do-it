package sentinel

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

var (
	ErrInvalidKeyLength = errors.New("sentinel vault: encryption key must be 32 bytes (AES-256)")
	ErrCiphertextShort  = errors.New("sentinel vault: ciphertext too short (missing nonce)")
	ErrDecryptionFailed = errors.New("sentinel vault: authentication failed (tampered ciphertext or invalid AAD)")
	ErrInvalidGrant     = errors.New("google token expired or revoked (invalid_grant)")
)

// OAuthTokenData models structured OAuth credentials stored in the Vault.
type OAuthTokenData struct {
	AccessToken     string    `json:"access_token"`
	RefreshToken    string    `json:"refresh_token,omitempty"`
	UserAccessToken string    `json:"user_access_token,omitempty"`
	ClientID        string    `json:"client_id,omitempty"`
	TokenType       string    `json:"token_type,omitempty"`
	ExpiresIn       int       `json:"expires_in,omitempty"`
	ExpiresAt       time.Time `json:"expires_at,omitempty"`
	Scope           string    `json:"scope,omitempty"`
}

// TokenStore defines persistent storage for OAuth and credential tokens in TiDB.
type TokenStore interface {
	SaveVaultToken(ctx context.Context, userID, provider, encryptedToken string) error
	GetVaultToken(ctx context.Context, userID, provider string) (string, error)
}

// Vault handles AES-256-GCM authenticated encryption with strict user_id AAD binding.
type Vault struct {
	key           []byte
	mu            sync.RWMutex
	store         TokenStore
	httpClient    *http.Client
	tokenEndpoint string
	userLocks     sync.Map
}

const defaultGoogleTokenEndpoint = "https://oauth2.googleapis.com/token"

var defaultVaultClient = &http.Client{
	Timeout: 10 * time.Second,
	Transport: &http.Transport{
		MaxIdleConns:        20,
		MaxIdleConnsPerHost: 5,
		IdleConnTimeout:     90 * time.Second,
	},
}

// NewVault initializes a Vault with a 32-byte master key.
func NewVault(key []byte) (*Vault, error) {
	if len(key) != 32 {
		return nil, ErrInvalidKeyLength
	}
	return &Vault{key: key}, nil
}

// SetStore configures persistent TiDB token storage.
func (v *Vault) SetStore(s TokenStore) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.store = s
}

// SetHTTPClient overrides the HTTP client used for OAuth token refresh (intended for tests).
func (v *Vault) SetHTTPClient(c *http.Client) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.httpClient = c
}

// SetTokenEndpoint overrides the Google OAuth token endpoint (intended for tests).
func (v *Vault) SetTokenEndpoint(endpoint string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.tokenEndpoint = strings.TrimSpace(endpoint)
}

func (v *Vault) getStore() TokenStore {
	v.mu.RLock()
	defer v.mu.RUnlock()
	return v.store
}

func (v *Vault) getHTTPClient() *http.Client {
	v.mu.RLock()
	c := v.httpClient
	v.mu.RUnlock()
	if c != nil {
		return c
	}
	return defaultVaultClient
}

func (v *Vault) getTokenEndpoint() string {
	v.mu.RLock()
	ep := v.tokenEndpoint
	v.mu.RUnlock()
	if ep != "" {
		return ep
	}
	return defaultGoogleTokenEndpoint
}

// StoreToken encrypts plaintext using AES-256-GCM and persists it to TiDB.
func (v *Vault) StoreToken(ctx context.Context, userID, provider string, plaintext []byte) error {
	enc, err := v.Encrypt(plaintext, userID)
	if err != nil {
		return err
	}
	if st := v.getStore(); st != nil {
		return st.SaveVaultToken(ctx, userID, provider, enc)
	}
	return nil
}

// RetrieveToken retrieves encrypted token from TiDB and decrypts it with userID AAD verification.
func (v *Vault) RetrieveToken(ctx context.Context, userID, provider string) ([]byte, error) {
	st := v.getStore()
	if st == nil {
		return nil, errors.New("vault token store is nil")
	}
	enc, err := st.GetVaultToken(ctx, userID, provider)
	if err != nil {
		return nil, err
	}
	return v.Decrypt(enc, userID)
}

// StoreOAuthToken stores structured OAuth credentials securely in the Vault.
func (v *Vault) StoreOAuthToken(ctx context.Context, userID, provider string, token *OAuthTokenData) error {
	if token.ExpiresAt.IsZero() && token.ExpiresIn > 0 {
		token.ExpiresAt = time.Now().Add(time.Duration(token.ExpiresIn) * time.Second)
	}
	bytes, err := json.Marshal(token)
	if err != nil {
		return err
	}
	return v.StoreToken(ctx, userID, provider, bytes)
}

// RetrieveOAuthToken retrieves and parses OAuth credentials from the Vault.
func (v *Vault) RetrieveOAuthToken(ctx context.Context, userID, provider string) (*OAuthTokenData, error) {
	bytes, err := v.RetrieveToken(ctx, userID, provider)
	if err != nil {
		return nil, err
	}
	var token OAuthTokenData
	if err := json.Unmarshal(bytes, &token); err != nil {
		return nil, err
	}
	return &token, nil
}

// RefreshGoogleTokenIfNeeded checks if the user's Google access token is expired (or close to expiry).
// If so, it calls Google's token refresh endpoint, saves the updated token in the Vault, and returns the valid access token.
func (v *Vault) RefreshGoogleTokenIfNeeded(ctx context.Context, userID, clientID, clientSecret string) (string, error) {
	lockVal, _ := v.userLocks.LoadOrStore(userID, &sync.Mutex{})
	uLock := lockVal.(*sync.Mutex)
	uLock.Lock()
	defer uLock.Unlock()

	token, err := v.RetrieveOAuthToken(ctx, userID, "google")
	if err != nil {
		return "", err
	}

	// If token has > 60s remaining, return current access token
	if !token.ExpiresAt.IsZero() && time.Now().Add(60*time.Second).Before(token.ExpiresAt) {
		return token.AccessToken, nil
	}

	if token.RefreshToken == "" {
		if !token.ExpiresAt.IsZero() && time.Now().After(token.ExpiresAt) {
			return "", ErrInvalidGrant
		}
		return token.AccessToken, nil // Return current access token if expiry unknown or not yet expired
	}

	form := url.Values{
		"client_id":     {clientID},
		"client_secret": {clientSecret},
		"refresh_token": {token.RefreshToken},
		"grant_type":    {"refresh_token"},
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, v.getTokenEndpoint(), strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := v.getHTTPClient().Do(req)
	if err != nil {
		return "", fmt.Errorf("google token refresh request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if strings.Contains(string(body), "invalid_grant") {
			return "", ErrInvalidGrant
		}
		return "", fmt.Errorf("google token refresh failed (HTTP %d): %s", resp.StatusCode, string(body))
	}

	var refreshResp struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
		TokenType   string `json:"token_type"`
		Scope       string `json:"scope"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&refreshResp); err != nil {
		return "", err
	}

	token.AccessToken = refreshResp.AccessToken
	if refreshResp.ExpiresIn > 0 {
		token.ExpiresAt = time.Now().Add(time.Duration(refreshResp.ExpiresIn) * time.Second)
	}
	if strings.TrimSpace(refreshResp.Scope) != "" {
		token.Scope = strings.TrimSpace(refreshResp.Scope)
	}
	if strings.TrimSpace(refreshResp.TokenType) != "" {
		token.TokenType = strings.TrimSpace(refreshResp.TokenType)
	}

	if err := v.StoreOAuthToken(ctx, userID, "google", token); err != nil {
		return "", fmt.Errorf("failed to persist refreshed token: %w", err)
	}

	return token.AccessToken, nil
}

// NewVaultFromBase64 initializes a Vault from a base64-encoded 32-byte key.
func NewVaultFromBase64(b64Key string) (*Vault, error) {
	raw, err := base64.StdEncoding.DecodeString(b64Key)
	if err != nil {
		return nil, fmt.Errorf("invalid base64 key: %w", err)
	}
	return NewVault(raw)
}

// Encrypt encrypts plaintext using AES-256-GCM with a random 12-byte nonce
// and binds it to additional authenticated data (AAD) derived from userID.
func (v *Vault) Encrypt(plaintext []byte, userID string) (string, error) {
	block, err := aes.NewCipher(v.key)
	if err != nil {
		return "", err
	}

	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}

	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}

	aad := []byte(userID)
	ciphertext := gcm.Seal(nonce, nonce, plaintext, aad)

	return base64.StdEncoding.EncodeToString(ciphertext), nil
}

// Decrypt decrypts base64-encoded ciphertext using AES-256-GCM and verifies
// that the AAD matches userID. Fails if tampered or mismatched user.
func (v *Vault) Decrypt(encodedCiphertext string, userID string) ([]byte, error) {
	data, err := base64.StdEncoding.DecodeString(encodedCiphertext)
	if err != nil {
		return nil, fmt.Errorf("invalid base64 ciphertext: %w", err)
	}

	block, err := aes.NewCipher(v.key)
	if err != nil {
		return nil, err
	}

	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}

	nonceSize := gcm.NonceSize()
	if len(data) < nonceSize {
		return nil, ErrCiphertextShort
	}

	nonce, ciphertext := data[:nonceSize], data[nonceSize:]
	aad := []byte(userID)

	plaintext, err := gcm.Open(nil, nonce, ciphertext, aad)
	if err != nil {
		return nil, ErrDecryptionFailed
	}

	return plaintext, nil
}
