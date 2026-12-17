package connectivity

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/ssh"
)

// ── SSH 主机指纹校验（TOFU：Trust On First Use）────────────────────
//
// 以前所有 SSH 连接都用 ssh.InsecureIgnoreHostKey()：任何人只要能劫持
// 到目标 IP，就能冒充主机并拿到明文 SSH 密码。
//
// 内网场景无法预置 known_hosts，所以采用 TOFU：
//   - 第一次连接某个 ip:port 时记录它的公钥指纹；
//   - 之后每次连接都与记录比对，不一致直接拒绝并给出可操作提示；
//   - 主机重装 / IP 复用导致指纹合法变化时，由管理员在主机页「重置指纹」。
//
// 校验器是进程级单例：Dial 被 hosts / docker / metrics / deploy / configs
// 多处直接调用，逐个传参改动面太大，也容易漏掉某一条连接路径。

// HostKeyPolicy 决定未知 / 变化的主机指纹如何处理。
type HostKeyPolicy string

const (
	// HostKeyPolicyTOFU 首次连接记录指纹，之后严格比对（默认）。
	HostKeyPolicyTOFU HostKeyPolicy = "tofu"
	// HostKeyPolicyOff 关闭校验，等价于旧行为。只用于排障或测试环境。
	HostKeyPolicyOff HostKeyPolicy = "off"
)

// ParseHostKeyPolicy 解析配置值；空串取默认 tofu。
func ParseHostKeyPolicy(v string) (HostKeyPolicy, error) {
	switch HostKeyPolicy(strings.ToLower(strings.TrimSpace(v))) {
	case "", HostKeyPolicyTOFU:
		return HostKeyPolicyTOFU, nil
	case HostKeyPolicyOff, "insecure", "none":
		return HostKeyPolicyOff, nil
	default:
		return "", fmt.Errorf("SSH_HOST_KEY_POLICY 只能是 tofu / off，当前为 %q", v)
	}
}

// ErrHostKeyMismatch 表示主机指纹与首次记录的不一致：可能是中间人攻击，
// 也可能是主机重装。调用方不应自动重试。
var ErrHostKeyMismatch = errors.New("SSH 主机指纹与登记记录不一致")

// KnownHost 是一条已信任的主机指纹记录。
type KnownHost struct {
	Address     string `json:"address"`     // ip:port
	KeyType     string `json:"keyType"`     // ssh-ed25519 / ecdsa-sha2-nistp256 / ssh-rsa ...
	Fingerprint string `json:"fingerprint"` // SHA256:xxxx
	PublicKey   string `json:"-"`           // authorized_keys 格式，用于精确比对
	FirstSeenAt string `json:"firstSeenAt"`
	LastSeenAt  string `json:"lastSeenAt"`
}

// HostKeyStore 持久化已信任的主机指纹。
type HostKeyStore interface {
	// Lookup 查询某个地址的记录；不存在时 ok=false、err=nil。
	Lookup(ctx context.Context, address string) (KnownHost, bool, error)
	// Trust 仅在该地址尚无记录时写入（INSERT IGNORE 语义），返回落库后的权威记录。
	// 并发首次连接时只有一条会生效，另一方拿到的是先写入的那条。
	Trust(ctx context.Context, h KnownHost) (KnownHost, error)
	// Touch 更新最近一次校验通过的时间，失败可忽略。
	Touch(ctx context.Context, address string) error
	// Forget 删除记录，下一次连接重新走 TOFU。
	Forget(ctx context.Context, address string) error
}

type hostKeyVerifier struct {
	store  HostKeyStore
	policy HostKeyPolicy
	log    *slog.Logger
}

var activeVerifier atomic.Pointer[hostKeyVerifier]

// SetHostKeyVerifier 在启动时装配主机指纹校验。未调用时保持旧行为（不校验），
// 这样单元测试与离线工具无需准备数据库。
func SetHostKeyVerifier(store HostKeyStore, policy HostKeyPolicy, log *slog.Logger) {
	if log == nil {
		log = slog.Default()
	}
	if store == nil || policy == HostKeyPolicyOff {
		activeVerifier.Store(&hostKeyVerifier{policy: HostKeyPolicyOff, log: log})
		return
	}
	activeVerifier.Store(&hostKeyVerifier{store: store, policy: policy, log: log})
}

// HostKeys 返回当前装配的指纹仓库（未开启校验时为 nil），供管理接口查询 / 重置。
func HostKeys() HostKeyStore {
	v := activeVerifier.Load()
	if v == nil || v.policy == HostKeyPolicyOff {
		return nil
	}
	return v.store
}

// FingerprintSHA256 与 ssh-keygen -lf 的输出格式一致（SHA256:base64）。
func FingerprintSHA256(key ssh.PublicKey) string { return ssh.FingerprintSHA256(key) }

// applyHostKeyPolicy 在握手前把校验回调装进 cfg。
//
// 已登记过的地址会把 HostKeyAlgorithms 收窄到登记时的密钥类型：
// sshd 通常同时持有 ed25519 / ecdsa / rsa 多把主机密钥，协商结果取决于客户端偏好，
// 不收窄的话库升级调整了算法顺序，就会被误判成「指纹变化」。
func applyHostKeyPolicy(ctx context.Context, address string, cfg *ssh.ClientConfig) error {
	v := activeVerifier.Load()
	if v == nil || v.policy == HostKeyPolicyOff || v.store == nil {
		cfg.HostKeyCallback = ssh.InsecureIgnoreHostKey() //nolint:gosec // 显式关闭校验时的旧行为
		return nil
	}

	lookupCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	known, ok, err := v.store.Lookup(lookupCtx, address)
	cancel()
	if err != nil {
		// 查不到记录时不能放行：否则数据库抖动就等于关闭了校验。
		return fmt.Errorf("读取 SSH 主机指纹失败（%s）：%w", address, err)
	}
	if ok {
		cfg.HostKeyAlgorithms = hostKeyAlgorithmsFor(known.KeyType)
	}
	cfg.HostKeyCallback = func(_ string, _ net.Addr, key ssh.PublicKey) error {
		return v.verify(ctx, address, key, known, ok)
	}
	return nil
}

// hostKeyAlgorithmsFor 把公钥类型映射成可协商的签名算法列表。
func hostKeyAlgorithmsFor(keyType string) []string {
	switch keyType {
	case ssh.KeyAlgoRSA:
		// 同一把 RSA 密钥可用三种签名算法，优先 SHA-2。
		return []string{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSA}
	case "":
		return nil
	default:
		return []string{keyType}
	}
}

func (v *hostKeyVerifier) verify(parent context.Context, address string, key ssh.PublicKey, known KnownHost, ok bool) error {
	// 写库不能拖住握手：单独给 5 秒上限，同时尊重调用方的取消。
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()

	presented := KnownHost{
		Address:     address,
		KeyType:     key.Type(),
		Fingerprint: ssh.FingerprintSHA256(key),
		PublicKey:   strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key))),
	}

	var err error
	if !ok {
		known, err = v.store.Trust(ctx, presented)
		if err != nil {
			return fmt.Errorf("登记 SSH 主机指纹失败（%s）：%w", address, err)
		}
		if known.PublicKey == presented.PublicKey {
			v.log.Info("首次连接，已登记 SSH 主机指纹", "address", address, "type", presented.KeyType, "fingerprint", presented.Fingerprint)
			return nil
		}
		// 并发首次连接：别的请求先登记了不同的公钥，按不一致处理。
	}

	if known.PublicKey == presented.PublicKey {
		_ = v.store.Touch(ctx, address)
		return nil
	}

	v.log.Warn("SSH 主机指纹不一致，已拒绝连接",
		"address", address,
		"expected", known.Fingerprint, "expectedType", known.KeyType,
		"presented", presented.Fingerprint, "presentedType", presented.KeyType)
	return fmt.Errorf("%w：%s 登记的是 %s %s，本次收到 %s %s。"+
		"若确认主机已重装或 IP 已更换，请管理员在主机页「重置 SSH 指纹」后重试；否则可能存在中间人攻击",
		ErrHostKeyMismatch, address, known.KeyType, known.Fingerprint, presented.KeyType, presented.Fingerprint)
}
