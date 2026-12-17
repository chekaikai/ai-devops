package connectivity

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"net"
	"sync"
	"testing"

	"golang.org/x/crypto/ssh"
)

type memHostKeyStore struct {
	mu      sync.Mutex
	records map[string]KnownHost
	touched int
	err     error
}

func newMemHostKeyStore() *memHostKeyStore {
	return &memHostKeyStore{records: map[string]KnownHost{}}
}

func (m *memHostKeyStore) Lookup(_ context.Context, addr string) (KnownHost, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return KnownHost{}, false, m.err
	}
	h, ok := m.records[addr]
	return h, ok, nil
}

func (m *memHostKeyStore) Trust(_ context.Context, h KnownHost) (KnownHost, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return KnownHost{}, m.err
	}
	if existing, ok := m.records[h.Address]; ok {
		return existing, nil
	}
	m.records[h.Address] = h
	return h, nil
}

func (m *memHostKeyStore) Touch(_ context.Context, _ string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.touched++
	return nil
}

func (m *memHostKeyStore) Forget(_ context.Context, addr string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.records, addr)
	return nil
}

func genTestPubKey(t *testing.T) ssh.PublicKey {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	k, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestHostKeyTOFU(t *testing.T) {
	store := newMemHostKeyStore()
	SetHostKeyVerifier(store, HostKeyPolicyTOFU, nil)
	t.Cleanup(func() { SetHostKeyVerifier(nil, HostKeyPolicyOff, nil) })

	key1 := genTestPubKey(t)
	key2 := genTestPubKey(t)
	addr := "10.0.0.10:22"
	remote := &net.TCPAddr{IP: net.ParseIP("10.0.0.10"), Port: 22}

	// 首次连接：自动登记并放行
	cfg := &ssh.ClientConfig{}
	if err := applyHostKeyPolicy(context.Background(), addr, cfg); err != nil {
		t.Fatalf("applyHostKeyPolicy: %v", err)
	}
	if err := cfg.HostKeyCallback(addr, remote, key1); err != nil {
		t.Fatalf("首次连接应放行: %v", err)
	}

	// 再次连接同一公钥：放行且收窄算法列表
	cfg2 := &ssh.ClientConfig{}
	if err := applyHostKeyPolicy(context.Background(), addr, cfg2); err != nil {
		t.Fatalf("applyHostKeyPolicy(2): %v", err)
	}
	if len(cfg2.HostKeyAlgorithms) != 1 || cfg2.HostKeyAlgorithms[0] != ssh.KeyAlgoED25519 {
		t.Fatalf("期望算法收窄为 ed25519，实际 %v", cfg2.HostKeyAlgorithms)
	}
	if err := cfg2.HostKeyCallback(addr, remote, key1); err != nil {
		t.Fatalf("相同指纹应放行: %v", err)
	}
	if store.touched != 1 {
		t.Fatalf("期望更新 last_seen_at 1 次，实际 %d", store.touched)
	}

	// 公钥变化：拒绝并返回 ErrHostKeyMismatch
	if err := cfg2.HostKeyCallback(addr, remote, key2); !errors.Is(err, ErrHostKeyMismatch) {
		t.Fatalf("期望 ErrHostKeyMismatch，实际 %v", err)
	}

	// 重置后：再次连接 key2 可重新登记
	if err := store.Forget(context.Background(), addr); err != nil {
		t.Fatal(err)
	}
	cfg3 := &ssh.ClientConfig{}
	if err := applyHostKeyPolicy(context.Background(), addr, cfg3); err != nil {
		t.Fatal(err)
	}
	if err := cfg3.HostKeyCallback(addr, remote, key2); err != nil {
		t.Fatalf("重置后应重新信任新公钥: %v", err)
	}
}

func TestHostKeyLookupErrorBlocksConnection(t *testing.T) {
	store := newMemHostKeyStore()
	store.err = errors.New("db down")
	SetHostKeyVerifier(store, HostKeyPolicyTOFU, nil)
	t.Cleanup(func() { SetHostKeyVerifier(nil, HostKeyPolicyOff, nil) })

	cfg := &ssh.ClientConfig{}
	if err := applyHostKeyPolicy(context.Background(), "10.0.0.11:22", cfg); err == nil {
		t.Fatal("数据库故障时不应放行 SSH 连接")
	}
}

func TestParseHostKeyPolicy(t *testing.T) {
	if p, err := ParseHostKeyPolicy(""); err != nil || p != HostKeyPolicyTOFU {
		t.Fatalf("默认策略应为 tofu: %q, %v", p, err)
	}
	if p, err := ParseHostKeyPolicy("OFF"); err != nil || p != HostKeyPolicyOff {
		t.Fatalf("OFF 应解析为 off: %q, %v", p, err)
	}
	if _, err := ParseHostKeyPolicy("invalid"); err == nil {
		t.Fatal("非法值应返回错误")
	}
}
