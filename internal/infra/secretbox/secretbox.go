package secretbox

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	prefix  = "aes256gcm-v1$"
	keySize = 32
)

type Box struct {
	aead cipher.AEAD
}

func New(key []byte) (*Box, error) {
	if len(key) != keySize {
		return nil, fmt.Errorf("secretbox key must be %d bytes, got %d", keySize, len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Box{aead: aead}, nil
}

// ParseOrLoadKey parses a raw secret key from environment input (64-char hex,
// 32-byte base64, or passphrase hashed via SHA-256), or loads/generates a
// persistent 0600 key file inside dataDir when envValue is empty.
func ParseOrLoadKey(envValue, dataDir string) ([]byte, error) {
	trimmed := strings.TrimSpace(envValue)
	if trimmed != "" {
		if len(trimmed) == 64 {
			if decoded, err := hex.DecodeString(trimmed); err == nil && len(decoded) == keySize {
				return decoded, nil
			}
		}
		for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
			if decoded, err := enc.DecodeString(trimmed); err == nil && len(decoded) == keySize {
				return decoded, nil
			}
		}
		if len(trimmed) < 16 {
			return nil, errors.New("PGONE_SECRET_KEY must be at least 16 characters (or 32-byte base64 / 64-char hex)")
		}
		sum := sha256.Sum256([]byte(trimmed))
		return sum[:], nil
	}

	absDir, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(absDir, 0o700); err != nil {
		return nil, err
	}
	keyPath := filepath.Join(absDir, "master.key")
	if raw, err := os.ReadFile(keyPath); err == nil {
		text := strings.TrimSpace(string(raw))
		if decoded, decErr := hex.DecodeString(text); decErr == nil && len(decoded) == keySize {
			return decoded, nil
		}
		return nil, fmt.Errorf("invalid master key file %s", keyPath)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	key := make([]byte, keySize)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("generate master key: %w", err)
	}
	encoded := hex.EncodeToString(key) + "\n"
	if err := os.WriteFile(keyPath, []byte(encoded), 0o600); err != nil {
		return nil, fmt.Errorf("persist master key: %w", err)
	}
	return key, nil
}

func (b *Box) Seal(plaintext, aad string) (string, error) {
	nonce := make([]byte, b.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("generate nonce: %w", err)
	}
	sealed := b.aead.Seal(nonce, nonce, []byte(plaintext), []byte(aad))
	return prefix + base64.RawStdEncoding.EncodeToString(sealed), nil
}

func (b *Box) Open(ciphertext, aad string) (string, error) {
	if !strings.HasPrefix(ciphertext, prefix) {
		return "", errors.New("unsupported ciphertext format")
	}
	raw, err := base64.RawStdEncoding.DecodeString(strings.TrimPrefix(ciphertext, prefix))
	if err != nil {
		return "", errors.New("corrupt ciphertext encoding")
	}
	ns := b.aead.NonceSize()
	if len(raw) < ns {
		return "", errors.New("ciphertext too short")
	}
	opened, err := b.aead.Open(nil, raw[:ns], raw[ns:], []byte(aad))
	if err != nil {
		return "", errors.New("decrypt credential failed")
	}
	return string(opened), nil
}
