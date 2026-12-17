// Package connectivity 负责「怎么连上一台机器」：凭据解析、连通性探测、远程命令执行。
//
// 与 hosts（这台机器是什么）和 metrics（连上后看到什么）分开，
// 是因为它们的变更原因完全不同：换认证方式只动这里，改采集口径只动 metrics。
//
// 相比 Node 版的最大改进：密码认证不再依赖系统 /usr/bin/expect 拼内联脚本，
// 而是 golang.org/x/crypto/ssh 原生支持，也就没有了「密码转义」和「进程列表泄露密码」的风险。
package connectivity

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

// ErrNoCredentials 表示既没有密码也没有私钥，无法发起认证。
// 单独定义成哨兵错误，是为了让调用方能区分「配置缺失」和「网络/认证失败」：
// 前者是运维该去补配置，后者是环境问题，日志级别和处理方式都不同。
var ErrNoCredentials = errors.New("未配置 SSH 密码或私钥")

// Credentials 是一次连接所需的完整凭据。
// 注意 Password 是明文，只在进程内存中存在，绝不写日志。
type Credentials struct {
	User     string
	Password string
	KeyPath  string
	Port     int
	Timeout  time.Duration
}

// Host 是一台可连接的目标主机，供上层（配置下发、批量执行）使用。
// 把「主机 + 凭据」打包成一个最小结构，避免上层依赖 hosts 的 Row 内部字段。
type Host struct {
	Name string
	IP   string
	Cred Credentials
}

// Address 拼出 host:port。
func (c Credentials) Address(ip string) string {
	return net.JoinHostPort(ip, strconv.Itoa(c.Port))
}

// sshConfig 把凭据翻译成 ssh.ClientConfig。
func (c Credentials) sshConfig() (*ssh.ClientConfig, error) {
	var methods []ssh.AuthMethod

	if c.Password != "" {
		methods = append(methods, ssh.Password(c.Password))
		// 部分 sshd 把密码认证走 keyboard-interactive 通道，
		// 只提供 ssh.Password 时会认证失败。补一个应答器覆盖这种情况。
		methods = append(methods, ssh.KeyboardInteractive(
			func(_, _ string, questions []string, _ []bool) ([]string, error) {
				answers := make([]string, len(questions))
				for i := range answers {
					answers[i] = c.Password
				}
				return answers, nil
			},
		))
	}

	if c.KeyPath != "" {
		key, err := os.ReadFile(c.KeyPath)
		if err != nil {
			return nil, fmt.Errorf("读取私钥失败（%s）: %w", c.KeyPath, err)
		}
		signer, err := ssh.ParsePrivateKey(key)
		if err != nil {
			if _, ok := err.(*ssh.PassphraseMissingError); ok {
				return nil, fmt.Errorf("私钥 %s 有口令保护，请改用密码认证或提供无口令密钥", c.KeyPath)
			}
			return nil, fmt.Errorf("解析私钥失败（%s）: %w", c.KeyPath, err)
		}
		methods = append(methods, ssh.PublicKeys(signer))
	}

	if len(methods) == 0 {
		return nil, fmt.Errorf("%w：请在主机编辑页填写连接凭据", ErrNoCredentials)
	}

	return &ssh.ClientConfig{
		User: c.User,
		Auth: methods,
		// 主机指纹校验由 Dial 按 SSH_HOST_KEY_POLICY 装配（见 hostkey.go）。
		// 这里先放一个拒绝一切的回调兜底：任何绕过 Dial 直接使用本配置的路径
		// 都会失败，而不是悄悄退回「不校验」。
		HostKeyCallback: func(string, net.Addr, ssh.PublicKey) error {
			return errors.New("SSH 主机指纹校验未装配")
		},
		Timeout: c.Timeout,
	}, nil
}

// Dial 建立 SSH 连接。调用方负责 Close。
// 终端（交互式会话）需要复用同一条连接，所以单独暴露。
func Dial(ctx context.Context, ip string, creds Credentials) (*ssh.Client, error) {
	cfg, err := creds.sshConfig()
	if err != nil {
		return nil, err
	}
	if err := applyHostKeyPolicy(ctx, creds.Address(ip), cfg); err != nil {
		return nil, err
	}

	timeout := creds.Timeout
	if timeout <= 0 {
		timeout = 8 * time.Second
	}

	dialer := net.Dialer{Timeout: timeout}
	netConn, err := dialer.DialContext(ctx, "tcp", creds.Address(ip))
	if err != nil {
		return nil, fmt.Errorf("无法连接 %s:%d：%w", ip, creds.Port, err)
	}

	// 把 ctx 的截止时间落到连接上：SSH 握手与后续读写都会受它约束，
	// 否则一次卡死的握手会一直占着 goroutine。
	if deadline, ok := ctx.Deadline(); ok {
		_ = netConn.SetDeadline(deadline)
	} else {
		_ = netConn.SetDeadline(time.Now().Add(timeout * 4))
	}

	sshConn, chans, reqs, err := ssh.NewClientConn(netConn, creds.Address(ip), cfg)
	if err != nil {
		_ = netConn.Close()
		if errors.Is(err, ErrHostKeyMismatch) {
			// 指纹不一致不是「认证失败」，单独透出，便于上层展示可操作提示。
			return nil, err
		}
		return nil, fmt.Errorf("SSH 认证失败（%s@%s）：%w", creds.User, ip, err)
	}

	// 握手完成后取消固定截止时间，交给上层的会话超时控制，
	// 否则长事务（如大批量采集）会在固定时刻被强制断开。
	_ = netConn.SetDeadline(time.Time{})

	return ssh.NewClient(sshConn, chans, reqs), nil
}

// Exec 在远端执行一段脚本并返回 stdout+stderr。
func Exec(ctx context.Context, ip string, creds Credentials, script string) (string, error) {
	client, err := Dial(ctx, ip, creds)
	if err != nil {
		return "", err
	}
	defer func() { _ = client.Close() }()

	session, err := client.NewSession()
	if err != nil {
		return "", fmt.Errorf("创建 SSH 会话失败: %w", err)
	}
	defer func() { _ = session.Close() }()

	var buf bytes.Buffer
	session.Stdout = &buf
	session.Stderr = &buf

	if err := session.Run(script); err != nil {
		out := strings.TrimSpace(buf.String())
		if out != "" {
			return out, fmt.Errorf("远端命令执行失败: %s", truncate(out, 300))
		}
		return "", fmt.Errorf("远端命令执行失败: %w", err)
	}
	return buf.String(), nil
}

// ProbeTCP 探测端口是否可连。用于「这台机器的 SSH / exporter 到底通不通」。
func ProbeTCP(ctx context.Context, address string, timeout time.Duration) error {
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	dialer := net.Dialer{Timeout: timeout}
	conn, err := dialer.DialContext(ctx, "tcp", address)
	if err != nil {
		return err
	}
	return conn.Close()
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "…"
}
