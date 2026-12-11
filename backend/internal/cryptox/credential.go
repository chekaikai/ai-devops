// Package cryptox 提供 SSH 凭据的落库加密。
//
// 解决的问题很直接：明文把 ssh_password 写进 SQLite 时，
// 谁能读到 data/platform.db 就等于拿到全部纳管机器的 root。
//
// 方案：AES-256-GCM。带前缀 `enc:v1:` 是为了让「密文」和「历史明文」可以区分，
// 从而实现增量迁移——老数据按原样读出，第一次写入时自动加密，
// 启动时再统一扫一遍补加密，全程不需要停机也不需要改表结构。
package cryptox

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
)

// Prefix 标记密文。看到它才知道要解密，否则按历史明文处理。
const Prefix = "enc:v1:"

// ErrKeyInvalid 表示密钥长度不对。AES-256 要求 32 字节。
var ErrKeyInvalid = errors.New("凭据加密密钥必须为 32 字节")

// Cipher 是线程安全的：cipher.AEAD 本身无状态，可并发使用。
type Cipher struct {
	aead cipher.AEAD
}

func New(key []byte) (*Cipher, error) {
	if len(key) != 32 {
		return nil, ErrKeyInvalid
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("初始化 AES 失败: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("初始化 GCM 失败: %w", err)
	}
	return &Cipher{aead: aead}, nil
}

// DeriveKey 用 HKDF-SHA256 从主密钥派生用途独立的子密钥（32 字节）。
//
// 同一个 CREDENTIAL_KEY 不该既当 AES 密钥又当 HMAC 密钥：一钥两用会让
// 某一处算法被攻破时另一处的密钥直接暴露。info 用来区分用途，
// 主密钥相同、info 不同即得到互不相关的子密钥。
func DeriveKey(master []byte, info string) []byte {
	// HKDF-Extract：salt 为空时按规范使用全零块。
	extract := hmac.New(sha256.New, make([]byte, sha256.Size))
	extract.Write(master)
	prk := extract.Sum(nil)

	// HKDF-Expand 的第一个输出块（32 字节，正好够 AES-256 / HMAC-SHA256）。
	expand := hmac.New(sha256.New, prk)
	expand.Write([]byte(info))
	expand.Write([]byte{0x01})
	return expand.Sum(nil)
}

// Encrypt 加密并返回 `enc:v1:<base64(iv||ciphertext||tag)>`。
// 空串直接返回空串：语义是「没有配置密码」，不该被当成需要解密的密文。
func (c *Cipher) Encrypt(plain string) (string, error) {
	if plain == "" {
		return "", nil
	}
	if IsEncrypted(plain) {
		// 已经加密过就不要二次加密，否则读的时候要多剥一层，容易出错。
		return plain, nil
	}

	iv := make([]byte, c.aead.NonceSize())
	if _, err := rand.Read(iv); err != nil {
		return "", fmt.Errorf("生成随机 IV 失败: %w", err)
	}

	// 每次都用新 IV：GCM 下重复 IV 会直接泄露明文异或值，这是硬性要求。
	sealed := c.aead.Seal(iv, iv, []byte(plain), nil)
	return Prefix + base64.StdEncoding.EncodeToString(sealed), nil
}

// Decrypt 解密。对历史明文原样返回，保证存量数据不改也能继续用。
func (c *Cipher) Decrypt(stored string) (string, error) {
	if stored == "" {
		return "", nil
	}
	if !IsEncrypted(stored) {
		return stored, nil
	}

	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(stored, Prefix))
	if err != nil {
		return "", fmt.Errorf("凭据密文格式错误: %w", err)
	}

	nonceSize := c.aead.NonceSize()
	if len(raw) < nonceSize {
		return "", errors.New("凭据密文长度不足")
	}

	// Seal 时把 iv 放在开头，这里原样切开。
	plain, err := c.aead.Open(nil, raw[:nonceSize], raw[nonceSize:], nil)
	if err != nil {
		// 解不开通常意味着密钥换了。此时不能静默返回空串——
		// 那会变成「SSH 突然连不上但没有任何提示」，必须让调用方看到明确原因。
		return "", errors.New("凭据解密失败：密钥可能已更换，请重新录入该凭据")
	}
	return string(plain), nil
}

// IsEncrypted 判断字符串是否为密文。
func IsEncrypted(s string) bool {
	return strings.HasPrefix(s, Prefix)
}
