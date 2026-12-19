package session

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"os"

	"go.mau.fi/whatsmeow/proto/waAdv"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/util/keys"
)

// BaileysCreds represents the JSON structure of Baileys creds.json auth file.
type BaileysCreds struct {
	NoiseKey struct {
		Private struct {
			Data string `json:"data"`
		} `json:"private"`
		Public struct {
			Data string `json:"data"`
		} `json:"public"`
	} `json:"noiseKey"`
	SignedIdentityKey struct {
		Private struct {
			Data string `json:"data"`
		} `json:"private"`
		Public struct {
			Data string `json:"data"`
		} `json:"public"`
	} `json:"signedIdentityKey"`
	SignedPreKey struct {
		KeyPair struct {
			Private struct {
				Data string `json:"data"`
			} `json:"private"`
			Public struct {
				Data string `json:"data"`
			} `json:"public"`
		} `json:"keyPair"`
		Signature struct {
			Data string `json:"data"`
		} `json:"signature"`
		KeyID uint32 `json:"keyId"`
	} `json:"signedPreKey"`
	RegistrationID uint32 `json:"registrationId"`
	AdvSecretKey   string `json:"advSecretKey"`
	Account        struct {
		Details             string `json:"details"`
		AccountSignatureKey string `json:"accountSignatureKey"`
		AccountSignature    string `json:"accountSignature"`
		DeviceSignature     string `json:"deviceSignature"`
	} `json:"account"`
	Me struct {
		ID   string `json:"id"`
		LID  string `json:"lid"`
		Name string `json:"name"`
	} `json:"me"`
	Platform string `json:"platform"`
}

func decode32(b64 string) (*[32]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return nil, err
	}
	if len(raw) != 32 {
		return nil, fmt.Errorf("expected 32 bytes, got %d", len(raw))
	}
	var arr [32]byte
	copy(arr[:], raw)
	return &arr, nil
}

func decode64(b64 string) (*[64]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return nil, err
	}
	if len(raw) != 64 {
		return nil, fmt.Errorf("expected 64 bytes, got %d", len(raw))
	}
	var arr [64]byte
	copy(arr[:], raw)
	return &arr, nil
}

// ImportBaileysCreds parses a Baileys creds.json byte slice into a whatsmeow Device.
func ImportBaileysCreds(data []byte, dev *store.Device) error {
	var creds BaileysCreds
	if err := json.Unmarshal(data, &creds); err != nil {
		return fmt.Errorf("failed to unmarshal creds.json: %w", err)
	}

	if creds.Me.ID == "" {
		return fmt.Errorf("creds.json missing me.id")
	}

	noisePriv, err := decode32(creds.NoiseKey.Private.Data)
	if err != nil {
		return fmt.Errorf("noiseKey.private: %w", err)
	}
	noisePub, err := decode32(creds.NoiseKey.Public.Data)
	if err != nil {
		return fmt.Errorf("noiseKey.public: %w", err)
	}
	dev.NoiseKey = &keys.KeyPair{Priv: noisePriv, Pub: noisePub}

	idPriv, err := decode32(creds.SignedIdentityKey.Private.Data)
	if err != nil {
		return fmt.Errorf("signedIdentityKey.private: %w", err)
	}
	idPub, err := decode32(creds.SignedIdentityKey.Public.Data)
	if err != nil {
		return fmt.Errorf("signedIdentityKey.public: %w", err)
	}
	dev.IdentityKey = &keys.KeyPair{Priv: idPriv, Pub: idPub}

	spkPriv, err := decode32(creds.SignedPreKey.KeyPair.Private.Data)
	if err != nil {
		return fmt.Errorf("signedPreKey.private: %w", err)
	}
	spkPub, err := decode32(creds.SignedPreKey.KeyPair.Public.Data)
	if err != nil {
		return fmt.Errorf("signedPreKey.public: %w", err)
	}
	spkSig, err := decode64(creds.SignedPreKey.Signature.Data)
	if err != nil {
		return fmt.Errorf("signedPreKey.signature: %w", err)
	}
	dev.SignedPreKey = &keys.PreKey{
		KeyPair:   keys.KeyPair{Priv: spkPriv, Pub: spkPub},
		KeyID:     creds.SignedPreKey.KeyID,
		Signature: spkSig,
	}

	dev.RegistrationID = creds.RegistrationID
	advSecret, err := base64.StdEncoding.DecodeString(creds.AdvSecretKey)
	if err == nil {
		dev.AdvSecretKey = advSecret
	}

	// Parse JIDs
	jid, err := types.ParseJID(creds.Me.ID)
	if err != nil {
		return fmt.Errorf("failed to parse me.id %s: %w", creds.Me.ID, err)
	}
	dev.ID = &jid

	if creds.Me.LID != "" {
		lid, err := types.ParseJID(creds.Me.LID)
		if err == nil {
			dev.LID = lid
		}
	}

	// Parse ADV Account
	details, _ := base64.StdEncoding.DecodeString(creds.Account.Details)
	sigKey, _ := base64.StdEncoding.DecodeString(creds.Account.AccountSignatureKey)
	accSig, _ := base64.StdEncoding.DecodeString(creds.Account.AccountSignature)
	devSig, _ := base64.StdEncoding.DecodeString(creds.Account.DeviceSignature)

	dev.Account = &waAdv.ADVSignedDeviceIdentity{
		Details:             details,
		AccountSignatureKey: sigKey,
		AccountSignature:    accSig,
		DeviceSignature:     devSig,
	}

	dev.Platform = creds.Platform
	if dev.Platform == "" {
		dev.Platform = "android"
	}
	dev.PushName = creds.Me.Name
	if dev.PushName == "" {
		dev.PushName = "Duit AI"
	}

	return nil
}

// MigrateFromBaileysIfAvailable checks standard paths for Baileys creds.json and imports into container if no device exists.
func MigrateFromBaileysIfAvailable(ctx context.Context, container *sqlstore.Container, paths ...string) (*store.Device, error) {
	device, err := container.GetFirstDevice(ctx)
	if err == nil && device != nil && device.ID != nil {
		log.Printf("[DUIT Device] Existing whatsmeow device found for JID: %s", device.ID.String())
		return device, nil
	}

	searchPaths := append(paths,
		"auth_bot/creds.json",
		"/root/auth_bot_backup/creds.json",
		"/root/duit_app/duit/storage/auth_bot/creds.json",
		"../storage/auth_bot/creds.json",
	)

	for _, p := range searchPaths {
		if data, err := os.ReadFile(p); err == nil && len(data) > 0 {
			log.Printf("[DUIT Device] Found Baileys creds.json at: %s. Migrating to whatsmeow...", p)
			newDev := container.NewDevice()
			if err := ImportBaileysCreds(data, newDev); err != nil {
				log.Printf("[DUIT Device] Warning: Failed to parse Baileys creds from %s: %v", p, err)
				continue
			}

			if err := newDev.Save(ctx); err != nil {
				return nil, fmt.Errorf("failed to save migrated device: %w", err)
			}

			log.Printf("[DUIT Device] Successfully migrated Baileys session for JID: %s to SQLite!", newDev.ID.String())
			return newDev, nil
		}
	}

	log.Println("[DUIT Device] No Baileys creds.json found; returning default device store")
	if device != nil {
		return device, nil
	}
	return container.NewDevice(), nil
}
