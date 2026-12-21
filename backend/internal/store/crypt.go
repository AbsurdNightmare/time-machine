package store

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"strings"
)

const encryptedPrefix = "enc:v1:"

// fieldCipher 对敏感字段做可选的 AES-256-GCM 静态加密。
// 密钥由 TM_ENCRYPTION_KEY 经 SHA-256 派生；空密钥表示明文（仅本地开发）。
type fieldCipher struct {
	aead cipher.AEAD
}

func newFieldCipher(passphrase string) (*fieldCipher, error) {
	if passphrase == "" {
		return nil, nil
	}
	sum := sha256.Sum256([]byte(passphrase))
	block, err := aes.NewCipher(sum[:])
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &fieldCipher{aead: aead}, nil
}

func (c *fieldCipher) encrypt(value string) (string, error) {
	if c == nil || value == "" {
		return value, nil
	}
	nonce := make([]byte, c.aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}
	sealed := c.aead.Seal(nil, nonce, []byte(value), nil)
	buf := make([]byte, 0, len(nonce)+len(sealed))
	buf = append(buf, nonce...)
	buf = append(buf, sealed...)
	return encryptedPrefix + base64.RawStdEncoding.EncodeToString(buf), nil
}

func (c *fieldCipher) decrypt(value string) (string, error) {
	if !strings.HasPrefix(value, encryptedPrefix) {
		// 兼容开启加密之前写入的明文行，便于渐进式启用。
		return value, nil
	}
	if c == nil {
		return "", errors.New("database contains encrypted fields but TM_ENCRYPTION_KEY is not set")
	}
	raw, err := base64.RawStdEncoding.DecodeString(strings.TrimPrefix(value, encryptedPrefix))
	if err != nil {
		return "", fmt.Errorf("decode encrypted field: %w", err)
	}
	if len(raw) < c.aead.NonceSize() {
		return "", errors.New("encrypted field is truncated")
	}
	nonce := raw[:c.aead.NonceSize()]
	ciphertext := raw[c.aead.NonceSize():]
	plain, err := c.aead.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return "", fmt.Errorf("decrypt field: %w", err)
	}
	return string(plain), nil
}
