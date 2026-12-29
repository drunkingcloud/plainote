package core

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	remoteE2EEMetaPath   = MetaDirName + "/e2ee.json"
	e2eeMagic            = "PLNE1"
	e2eeMasterKeyAAD     = "plainote-e2ee-master-key-v1"
	DefaultE2EEIter      = 600000
	e2eeEncryptedExt     = ".enc"
)

var (
	ErrE2EEBadPassword = errors.New("主密码错误，无法解锁加密密钥")
	ErrE2EEBadCipher   = errors.New("密文格式损坏或校验失败（可能被篡改或密钥不匹配）")
	ErrE2EELocked      = errors.New("远端已启用端到端加密，请先输入主密码解锁")
)

// E2EEMeta is stored at <remotePath>/.plainote/e2ee.json.
// It contains ONLY the password-wrapped DEK, never the master password or plaintext DEK.
type E2EEMeta struct {
	Version    int    `json:"version"`
	KeyID      string `json:"keyId"`      // 8-hex fingerprint of plaintext DEK
	KDF        string `json:"kdf"`        // "pbkdf2-sha256"
	Iterations int    `json:"iterations"` // default 600000
	Salt       string `json:"salt"`       // base64 16-byte salt
	WrappedKey string `json:"wrappedKey"` // base64 PLNE1(KEK, DEK, aad=e2eeMasterKeyAAD)
	CreatedAt  int64  `json:"createdAt"`
	UpdatedAt  int64  `json:"updatedAt"`
}

// pbkdf2SHA256 implements RFC 2898 PBKDF2-HMAC-SHA256 using Go stdlib only (zero external dependencies).
func pbkdf2SHA256(password, salt []byte, iter, keyLen int) []byte {
	hashLen := sha256.Size
	numBlocks := (keyLen + hashLen - 1) / hashLen
	dk := make([]byte, 0, numBlocks*hashLen)
	var blockIdx [4]byte

	for block := 1; block <= numBlocks; block++ {
		binary.BigEndian.PutUint32(blockIdx[:], uint32(block))
		mac := hmac.New(sha256.New, password)
		mac.Write(salt)
		mac.Write(blockIdx[:])
		u := mac.Sum(nil)
		t := make([]byte, len(u))
		copy(t, u)

		for i := 1; i < iter; i++ {
			mac.Reset()
			mac.Write(u)
			u = mac.Sum(u[:0])
			for j := range t {
				t[j] ^= u[j]
			}
		}
		dk = append(dk, t...)
	}
	return dk[:keyLen]
}

// EncryptBlob encrypts plaintext with AES-256-GCM using a fresh 96-bit random nonce and AAD.
// Output format: "PLNE1" (5 bytes) || nonce (12 bytes) || ciphertext || tag (16 bytes).
func EncryptBlob(key, plaintext []byte, aad string) ([]byte, error) {
	if len(key) != 32 {
		return nil, fmt.Errorf("invalid AES-256 key length: %d", len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	sealed := gcm.Seal(nil, nonce, plaintext, []byte(aad))
	out := make([]byte, 0, len(e2eeMagic)+len(nonce)+len(sealed))
	out = append(out, e2eeMagic...)
	out = append(out, nonce...)
	out = append(out, sealed...)
	return out, nil
}

// DecryptBlob decrypts and authenticates a PLNE1 AES-256-GCM envelope.
func DecryptBlob(key, envelope []byte, aad string) ([]byte, error) {
	if len(key) != 32 {
		return nil, fmt.Errorf("invalid AES-256 key length: %d", len(key))
	}
	if len(envelope) < len(e2eeMagic)+12+16 || !bytes.Equal(envelope[:len(e2eeMagic)], []byte(e2eeMagic)) {
		return nil, ErrE2EEBadCipher
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonceStart := len(e2eeMagic)
	nonceEnd := nonceStart + gcm.NonceSize()
	nonce := envelope[nonceStart:nonceEnd]
	ct := envelope[nonceEnd:]
	plain, err := gcm.Open(nil, nonce, ct, []byte(aad))
	if err != nil {
		return nil, ErrE2EEBadCipher
	}
	return plain, nil
}

// NewE2EEMeta generates a random 256-bit DEK and wraps it with masterPassword using PBKDF2-SHA256.
func NewE2EEMeta(masterPassword string, iterations int) (*E2EEMeta, []byte, error) {
	if len(strings.TrimSpace(masterPassword)) < 4 {
		return nil, nil, fmt.Errorf("主密码至少需要 4 个字符")
	}
	if iterations <= 0 {
		iterations = DefaultE2EEIter
	}
	dek := make([]byte, 32)
	if _, err := rand.Read(dek); err != nil {
		return nil, nil, err
	}
	meta, err := wrapDEK(dek, masterPassword, iterations, time.Now().UnixMilli())
	if err != nil {
		return nil, nil, err
	}
	return meta, dek, nil
}

func wrapDEK(dek []byte, masterPassword string, iterations int, createdAt int64) (*E2EEMeta, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	kek := pbkdf2SHA256([]byte(masterPassword), salt, iterations, 32)
	wrapped, err := EncryptBlob(kek, dek, e2eeMasterKeyAAD)
	if err != nil {
		return nil, err
	}
	now := time.Now().UnixMilli()
	if createdAt <= 0 {
		createdAt = now
	}
	return &E2EEMeta{
		Version:    1,
		KeyID:      SHA256Hex(dek)[:8],
		KDF:        "pbkdf2-sha256",
		Iterations: iterations,
		Salt:       base64.StdEncoding.EncodeToString(salt),
		WrappedKey: base64.StdEncoding.EncodeToString(wrapped),
		CreatedAt:  createdAt,
		UpdatedAt:  now,
	}, nil
}

// UnwrapDEK derives KEK from masterPassword and decrypts the 32-byte DEK from E2EEMeta.
func UnwrapDEK(meta *E2EEMeta, masterPassword string) ([]byte, error) {
	if meta == nil || masterPassword == "" {
		return nil, ErrE2EEBadPassword
	}
	salt, err := base64.StdEncoding.DecodeString(meta.Salt)
	if err != nil || len(salt) < 8 {
		return nil, ErrE2EEBadCipher
	}
	wrapped, err := base64.StdEncoding.DecodeString(meta.WrappedKey)
	if err != nil {
		return nil, ErrE2EEBadCipher
	}
	iter := meta.Iterations
	if iter <= 0 {
		iter = DefaultE2EEIter
	}
	kek := pbkdf2SHA256([]byte(masterPassword), salt, iter, 32)
	dek, err := DecryptBlob(kek, wrapped, e2eeMasterKeyAAD)
	if err != nil || len(dek) != 32 {
		return nil, ErrE2EEBadPassword
	}
	return dek, nil
}

// RewrapDEK changes the master password without re-encrypting any note files.
func RewrapDEK(meta *E2EEMeta, oldPassword, newPassword string) (*E2EEMeta, []byte, error) {
	if len(strings.TrimSpace(newPassword)) < 4 {
		return nil, nil, fmt.Errorf("新主密码至少需要 4 个字符")
	}
	dek, err := UnwrapDEK(meta, oldPassword)
	if err != nil {
		return nil, nil, err
	}
	iter := meta.Iterations
	if iter <= 0 {
		iter = DefaultE2EEIter
	}
	newMeta, err := wrapDEK(dek, newPassword, iter, meta.CreatedAt)
	if err != nil {
		return nil, nil, err
	}
	return newMeta, dek, nil
}

// LoadRemoteE2EEMeta fetches <remotePath>/.plainote/e2ee.json from a raw Transport.
// Returns (nil, "", nil) if remote is not encrypted.
func LoadRemoteE2EEMeta(ctx context.Context, raw Transport) (*E2EEMeta, string, error) {
	b, etag, err := raw.Get(ctx, remoteE2EEMetaPath)
	if errors.Is(err, ErrNotFound) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	var m E2EEMeta
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, etag, fmt.Errorf("远端 e2ee.json 解析失败: %v", err)
	}
	return &m, etag, nil
}

// SaveRemoteE2EEMeta writes <remotePath>/.plainote/e2ee.json to a raw Transport.
func SaveRemoteE2EEMeta(ctx context.Context, raw Transport, meta *E2EEMeta, ifMatchETag string) error {
	if err := raw.MkdirAll(ctx, MetaDirName); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(meta, "", "  ")
	_, err := raw.Put(ctx, remoteE2EEMetaPath, append(b, '\n'), ifMatchETag)
	return err
}

// EncryptedTransport transparently wraps any Transport with AES-256-GCM encryption
// while preserving readable date-based remote filenames (e.g. 2026-12-29.md.enc).
type EncryptedTransport struct {
	Inner Transport
	DEK   []byte
}

func NewEncryptedTransport(inner Transport, dek []byte) *EncryptedTransport {
	cp := make([]byte, len(dek))
	copy(cp, dek)
	return &EncryptedTransport{Inner: inner, DEK: cp}
}

func (e *EncryptedTransport) encPath(relPath string) string {
	clean := strings.Trim(strings.ReplaceAll(relPath, "\\", "/"), "/")
	if clean == "" {
		return ""
	}
	return clean + e2eeEncryptedExt
}

func (e *EncryptedTransport) Capabilities() TransportCaps {
	return e.Inner.Capabilities()
}

func (e *EncryptedTransport) TestConnection(ctx context.Context) error {
	return e.Inner.TestConnection(ctx)
}

func (e *EncryptedTransport) Stat(ctx context.Context, relPath string) (*RemoteInfo, error) {
	info, err := e.Inner.Stat(ctx, e.encPath(relPath))
	if err != nil {
		return nil, err
	}
	info.Path = relPath
	info.Name = strings.TrimSuffix(info.Name, e2eeEncryptedExt)
	return info, nil
}

func (e *EncryptedTransport) Get(ctx context.Context, relPath string) ([]byte, string, error) {
	ct, etag, err := e.Inner.Get(ctx, e.encPath(relPath))
	if err != nil {
		return nil, "", err
	}
	plain, err := DecryptBlob(e.DEK, ct, relPath)
	if err != nil {
		return nil, etag, fmt.Errorf("解密 %s 失败: %w", relPath, err)
	}
	return plain, etag, nil
}

func (e *EncryptedTransport) Put(ctx context.Context, relPath string, data []byte, ifMatchETag string) (string, error) {
	ct, err := EncryptBlob(e.DEK, data, relPath)
	if err != nil {
		return "", err
	}
	return e.Inner.Put(ctx, e.encPath(relPath), ct, ifMatchETag)
}

func (e *EncryptedTransport) Delete(ctx context.Context, relPath string) error {
	return e.Inner.Delete(ctx, e.encPath(relPath))
}

func (e *EncryptedTransport) MkdirAll(ctx context.Context, relDir string) error {
	return e.Inner.MkdirAll(ctx, relDir)
}

func (e *EncryptedTransport) List(ctx context.Context, relDir string) ([]RemoteInfo, error) {
	items, err := e.Inner.List(ctx, relDir)
	if err != nil {
		return nil, err
	}
	var out []RemoteInfo
	for _, it := range items {
		if it.IsDir {
			out = append(out, it)
			continue
		}
		if strings.HasSuffix(it.Name, e2eeEncryptedExt) {
			it.Name = strings.TrimSuffix(it.Name, e2eeEncryptedExt)
			it.Path = strings.TrimSuffix(it.Path, e2eeEncryptedExt)
			out = append(out, it)
		}
	}
	return out, nil
}
