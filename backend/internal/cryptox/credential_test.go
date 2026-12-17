package cryptox

import (
	"bytes"
	"strings"
	"testing"
)

func testKey(b byte) []byte {
	return bytes.Repeat([]byte{b}, 32)
}

func TestNewInvalidKeyLength(t *testing.T) {
	for _, n := range []int{0, 16, 31, 33} {
		if _, err := New(make([]byte, n)); err != ErrKeyInvalid {
			t.Fatalf("len=%d: got err=%v, want ErrKeyInvalid", n, err)
		}
	}
}

func TestEncryptDecryptRoundTrip(t *testing.T) {
	c, err := New(testKey(0x42))
	if err != nil {
		t.Fatal(err)
	}

	plain := "p@ssw0rd!中文测试"
	ct1, err := c.Encrypt(plain)
	if err != nil {
		t.Fatal(err)
	}
	if !IsEncrypted(ct1) {
		t.Fatalf("ciphertext missing prefix: %q", ct1)
	}
	if strings.Contains(ct1, plain) {
		t.Fatal("ciphertext must not contain plaintext")
	}

	// 每次加密必须使用新的随机 IV
	ct2, err := c.Encrypt(plain)
	if err != nil {
		t.Fatal(err)
	}
	if ct1 == ct2 {
		t.Fatal("two encryptions of identical plaintext produced identical ciphertext (IV reuse)")
	}

	// 幂等：已加密文本不再二次加密
	ctDouble, err := c.Encrypt(ct1)
	if err != nil || ctDouble != ct1 {
		t.Fatalf("double encrypt should be no-op: got %q, %v", ctDouble, err)
	}

	got, err := c.Decrypt(ct1)
	if err != nil || got != plain {
		t.Fatalf("Decrypt() = %q, %v; want %q", got, err, plain)
	}
}

func TestEmptyAndLegacyPlaintext(t *testing.T) {
	c, err := New(testKey(0x11))
	if err != nil {
		t.Fatal(err)
	}

	if got, err := c.Encrypt(""); err != nil || got != "" {
		t.Fatalf("Encrypt empty = %q, %v", got, err)
	}
	if got, err := c.Decrypt(""); err != nil || got != "" {
		t.Fatalf("Decrypt empty = %q, %v", got, err)
	}
	// 无前缀的历史明文原样返回
	if got, err := c.Decrypt("legacy-plain-secret"); err != nil || got != "legacy-plain-secret" {
		t.Fatalf("Decrypt legacy = %q, %v", got, err)
	}
}

func TestDecryptRejectsWrongKeyAndTamperedCiphertext(t *testing.T) {
	c1, _ := New(testKey(0x01))
	c2, _ := New(testKey(0x02))

	ct, err := c1.Encrypt("secret-value")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c2.Decrypt(ct); err == nil {
		t.Fatal("decrypt with wrong key should fail")
	}

	// 篡改密文末尾字节
	tampered := ct[:len(ct)-1] + "A"
	if tampered == ct {
		tampered = ct[:len(ct)-1] + "B"
	}
	if _, err := c1.Decrypt(tampered); err == nil {
		t.Fatal("decrypt of tampered ciphertext should fail")
	}

	// 非法 base64 / 长度不足
	if _, err := c1.Decrypt(Prefix + "!!!not-base64!!!"); err == nil {
		t.Fatal("invalid base64 should fail")
	}
	if _, err := c1.Decrypt(Prefix + "AAAA"); err == nil {
		t.Fatal("short ciphertext should fail")
	}
}

func TestDeriveKeyDomainSeparation(t *testing.T) {
	master := testKey(0xAB)
	k1 := DeriveKey(master, "artifact-hmac")
	k2 := DeriveKey(master, "webhook-hmac")
	k1Again := DeriveKey(master, "artifact-hmac")

	if len(k1) != 32 || len(k2) != 32 {
		t.Fatalf("derived key lengths = %d, %d; want 32", len(k1), len(k2))
	}
	if !bytes.Equal(k1, k1Again) {
		t.Fatal("DeriveKey must be deterministic")
	}
	if bytes.Equal(k1, k2) {
		t.Fatal("different info strings must derive different keys")
	}
	if bytes.Equal(k1, master) {
		t.Fatal("derived key must not equal master key")
	}
}
