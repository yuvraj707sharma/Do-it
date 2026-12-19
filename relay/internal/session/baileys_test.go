package session

import (
	"context"
	"os"
	"testing"

	"go.mau.fi/whatsmeow/store/sqlstore"
	_ "modernc.org/sqlite"
)

const sampleBaileysCreds = `{
  "noiseKey": {
    "private": { "type": "Buffer", "data": "4HvsKroKG8YNW0u9V57hMb/wYDxA3IBNIqb9O739D1U=" },
    "public": { "type": "Buffer", "data": "MOgplhuoQpGHLL9HOxcaNFpsrlbEb4zzO6pIw9S3zlc=" }
  },
  "signedIdentityKey": {
    "private": { "type": "Buffer", "data": "CIqjm8r3B17ANRPXPpGuOKSMWfspflGmFShbTK8MS14=" },
    "public": { "type": "Buffer", "data": "zLUnou06/6DRLXxpaw/ZLKUv7Ix5yW0tHsnCrcpKGRI=" }
  },
  "signedPreKey": {
    "keyPair": {
      "private": { "type": "Buffer", "data": "2Cfe6U0K95YrXn+3hQPMDcFqZJPD5pLnE/ys49k/N1Y=" },
      "public": { "type": "Buffer", "data": "bwTXieBTKwtCaHvr0NhOCBYOuE0H+sPqX9Rq91DdGTM=" }
    },
    "signature": { "type": "Buffer", "data": "3an9BcJUjDsrf8z9qpB9NO4olYmZx+6iq10JYk9usdFAMEr06FZZytmVabaB0Ro7vYbtgzAsce8NFhrXCaA1Cg==" },
    "keyId": 1
  },
  "registrationId": 120,
  "advSecretKey": "d+bGYx3phMfmNO+3XR6Yy9d64fnFZ0KkDzND2fgCM0Q=",
  "account": {
    "details": "CMO+/4MEEJPfjNgGGAEgACgA",
    "accountSignatureKey": "EMw79SIOJiy6XTaCtyH5qXI5Z5HgWFq9AvtuOROxdQI=",
    "accountSignature": "Og0QZLc1vzRSAG5GVlzSmd2rgOFH1akNFVz2NRhTjOHduGpGdRvsIBbVZvuCaW6hKPdAcEj/d5lCLfqTRkQlDg==",
    "deviceSignature": "GKSkx6BKzAJtReoKS6i31dCvekGCynxqwnAwwfOm7Cjg4zAPwfV40h8iWkaJkmIzr9IaBQ4GybuGcKU2cQOpDw=="
  },
  "me": {
    "id": "15550000001:8@s.whatsapp.net",
    "lid": "143392466018306:8@lid",
    "name": "Duit AI"
  },
  "platform": "android"
}`

func TestImportBaileysCreds(t *testing.T) {
	ctx := context.Background()
	dbFile := "test_baileys_migration.db"
	defer os.Remove(dbFile)

	container, err := sqlstore.New(ctx, "sqlite", "file:"+dbFile+"?_pragma=foreign_keys(1)", nil)
	if err != nil {
		t.Fatalf("failed to create sqlstore: %v", err)
	}

	dev := container.NewDevice()
	err = ImportBaileysCreds([]byte(sampleBaileysCreds), dev)
	if err != nil {
		t.Fatalf("ImportBaileysCreds failed: %v", err)
	}

	if dev.ID == nil || dev.ID.User != "15550000001" {
		t.Fatalf("expected user 15550000001, got %v", dev.ID)
	}

	if dev.RegistrationID != 120 {
		t.Fatalf("expected registration ID 120, got %d", dev.RegistrationID)
	}

	if err := dev.Save(ctx); err != nil {
		t.Fatalf("failed to save migrated device: %v", err)
	}

	// Verify reload from container
	loadedDev, err := container.GetFirstDevice(ctx)
	if err != nil {
		t.Fatalf("failed to load device: %v", err)
	}
	if loadedDev == nil || loadedDev.ID == nil || loadedDev.ID.User != "15550000001" {
		t.Fatalf("loaded device user mismatch")
	}
}
