// Package artifacts 提供平台内构建产物的非镜像制品（jar/war）存储与下载。
//
// jar / war 这类制品在构建完成后需要落到一个能被虚拟机部署命令
// （curl -fsSL "{{artifact}}"）拉取的地方。本模块用本地磁盘存储 + HMAC 签名 URL
// 实现最小可用的制品库：
//
//   - 制品落盘到 ArtifactDir（按 serviceKey/version 组织）；
//   - 下载 URL 带 HMAC 签名与过期时间戳，无需登录、无状态可重启，
//     虚拟机部署时匿名拉取，签名保证 URL 不可被伪造/篡改。
//
// 生产多租户应替换为对象存储 / 制品仓库（Harbor / Nexus），
// 本实现面向「单机部署、内网、快速落地」。
package artifacts

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

// Store 是制品存储：负责落盘与签名 URL 的生成/校验。
type Store struct {
	dir string
	// key 是 HMAC 签名密钥，复用平台的 CREDENTIAL_KEY（32 字节）。
	key []byte
	// ttl 是签名 URL 的有效期。
	ttl time.Duration
}

func NewStore(dir string, key []byte) *Store {
	if dir == "" {
		dir = filepath.Join("data", "artifacts")
	}
	return &Store{dir: dir, key: key, ttl: 30 * time.Minute}
}

// Dir 返回制品存储目录（供 buildResolver 计算 ArtifactDest）。
func (s *Store) Dir() string { return s.dir }

// RelPath 把 serviceKey/version/ext 拼成制品相对路径，如 auth-service/1.4.2.jar。
func (s *Store) RelPath(serviceKey, version, ext string) string {
	return sanitizeRel(serviceKey) + "/" + sanitizeRel(version) + "." + strings.TrimPrefix(sanitizeRel(ext), ".")
}

// AbsPath 返回制品的绝对落盘路径。
func (s *Store) AbsPath(relPath string) string {
	return filepath.Join(s.dir, sanitizeRel(relPath))
}

// SignURL 为某个制品相对路径签发带 HMAC 签名与过期时间的下载 URL（相对路径）。
// 返回形如 /api/artifacts/<relPath>?exp=<unix>&sig=<hex> 的值。
func (s *Store) SignURL(relPath string) string {
	relPath = sanitizeRel(relPath)
	exp := time.Now().Add(s.ttl).Unix()
	sig := s.sign(relPath, exp)
	return fmt.Sprintf("/api/artifacts/%s?exp=%d&sig=%s", relPath, exp, sig)
}

// sign 计算 HMAC-SHA256(relPath|exp)。
func (s *Store) sign(relPath string, exp int64) string {
	mac := hmac.New(sha256.New, s.key)
	_, _ = mac.Write([]byte(relPath + "|" + strconv.FormatInt(exp, 10)))
	return hex.EncodeToString(mac.Sum(nil))
}

// Verify 校验签名 URL 是否合法且未过期，返回制品相对路径。
func (s *Store) Verify(relPath string, exp int64, sig string) bool {
	if strings.TrimSpace(relPath) == "" || sig == "" {
		return false
	}
	if time.Now().Unix() > exp {
		return false
	}
	expect := s.sign(sanitizeRel(relPath), exp)
	return hmac.Equal([]byte(expect), []byte(sig))
}

// sanitizeRel 清理相对路径，防止路径穿越（../ 等）。
func sanitizeRel(p string) string {
	p = strings.TrimSpace(p)
	p = strings.ReplaceAll(p, "\\", "/")
	parts := strings.Split(p, "/")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" || part == "." || part == ".." {
			continue
		}
		out = append(out, part)
	}
	return strings.Join(out, "/")
}

// StartGC 目前签名 URL 无状态、无需内存清理，保留此方法仅为接口对称。
// 磁盘上的旧制品由运维按需清理。
func (s *Store) StartGC(ctx context.Context, interval time.Duration) {}

// Handler 是制品下载的 HTTP 端点。
type Handler struct {
	store *Store
}

func NewHandler(store *Store) *Handler { return &Handler{store: store} }

// Download 处理 /api/artifacts/{relPath}?exp=&sig=：校验签名后回传文件。
// 该端点无需登录（虚拟机匿名拉取），安全性由 HMAC 签名保证。
func (h *Handler) Download(w http.ResponseWriter, r *http.Request) {
	relPath := chi.URLParam(r, "path")
	exp, _ := strconv.ParseInt(r.URL.Query().Get("exp"), 10, 64)
	sig := r.URL.Query().Get("sig")
	if !h.store.Verify(relPath, exp, sig) {
		http.Error(w, "下载链接无效或已过期", http.StatusForbidden)
		return
	}

	abs := h.store.AbsPath(relPath)
	f, err := os.Open(abs)
	if err != nil {
		http.Error(w, "制品不存在", http.StatusNotFound)
		return
	}
	defer func() { _ = f.Close() }()

	w.Header().Set("Content-Disposition", "attachment; filename=\""+filepath.Base(abs)+"\"")
	w.Header().Set("Content-Type", "application/octet-stream")
	_, _ = io.Copy(w, f)
}
