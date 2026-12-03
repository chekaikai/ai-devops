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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/pcxx/ops-platform/internal/cryptox"
)

// Store 是制品存储：负责落盘与签名 URL 的生成/校验。
type Store struct {
	dir string
	// key 是 HMAC 签名密钥。由平台的 CREDENTIAL_KEY 经 HKDF 派生，
	// 与凭据的 AES 加密密钥相互独立，避免一钥两用。
	key []byte
	// ttl 是签名 URL 的有效期。
	ttl time.Duration
}

func NewStore(dir string, masterKey []byte) *Store {
	if dir == "" {
		dir = filepath.Join("data", "artifacts")
	}
	return &Store{
		dir: dir,
		key: cryptox.DeriveKey(masterKey, "artifacts-url-hmac-v1"),
		ttl: 30 * time.Minute,
	}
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

// Artifact 是下载中心展示的一项制品。
type Artifact struct {
	Path       string `json:"path"`
	Name       string `json:"name"`
	Service    string `json:"service"`
	Version    string `json:"version"`
	Size       int64  `json:"size"`
	ModifiedAt string `json:"modifiedAt"`

	mod time.Time // 仅用于排序，不参与序列化
}

// List 递归列出存储目录下的制品，按修改时间倒序（最新的在最前）。
// 目录尚不存在时返回空列表，而不是报错。
func (s *Store) List() ([]Artifact, error) {
	items := make([]Artifact, 0)
	err := filepath.WalkDir(s.dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if d.IsDir() || !d.Type().IsRegular() {
			return nil
		}

		info, err := d.Info()
		if err != nil {
			return nil // 文件可能刚好被清理，跳过即可
		}
		rel, err := filepath.Rel(s.dir, p)
		if err != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)

		item := Artifact{
			Path:       rel,
			Name:       path.Base(rel),
			Size:       info.Size(),
			ModifiedAt: info.ModTime().Format(time.RFC3339),
			mod:        info.ModTime(),
		}
		// 约定目录结构为 serviceKey/version.ext，多余层级时按最后一段取版本。
		parts := strings.Split(rel, "/")
		if len(parts) >= 2 {
			item.Service = parts[0]
			item.Version = strings.TrimSuffix(parts[len(parts)-1], path.Ext(parts[len(parts)-1]))
		}
		items = append(items, item)
		return nil
	})
	if err != nil {
		return nil, err
	}

	sort.Slice(items, func(i, j int) bool { return items[i].mod.After(items[j].mod) })
	return items, nil
}

// Open 打开一个制品用于下载。路径会被重新清理，并确认最终位置仍在存储目录内，
// 避免通过 path=../ 读到数据目录外的文件。
func (s *Store) Open(relPath string) (*os.File, os.FileInfo, error) {
	clean := sanitizeRel(relPath)
	if clean == "" {
		return nil, nil, os.ErrNotExist
	}

	root, err := filepath.Abs(s.dir)
	if err != nil {
		return nil, nil, err
	}
	abs, err := filepath.Abs(filepath.Join(root, filepath.FromSlash(clean)))
	if err != nil {
		return nil, nil, err
	}
	if abs != root && !strings.HasPrefix(abs, root+string(os.PathSeparator)) {
		return nil, nil, os.ErrPermission
	}

	f, err := os.Open(abs)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	if info.IsDir() {
		_ = f.Close()
		return nil, nil, os.ErrNotExist
	}
	return f, info, nil
}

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

// List 处理 GET /api/downloads：返回存储目录下的全部制品，供下载中心展示。
func (h *Handler) List(w http.ResponseWriter, r *http.Request) {
	items, err := h.store.List()
	if err != nil {
		http.Error(w, "读取制品列表失败", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
}

// File 处理 GET /api/downloads/file?path=...：需要登录的制品下载。
// 与 /api/artifacts/{path} 的签名 URL 是两条路径——后者给虚拟机匿名拉取，
// 前者给下载中心里的登录用户，签名过期不影响页面上的下载按钮。
func (h *Handler) File(w http.ResponseWriter, r *http.Request) {
	relPath := r.URL.Query().Get("path")
	f, info, err := h.store.Open(relPath)
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			http.Error(w, "非法的下载路径", http.StatusBadRequest)
			return
		}
		http.Error(w, "制品不存在", http.StatusNotFound)
		return
	}
	defer func() { _ = f.Close() }()

	name := path.Base(strings.ReplaceAll(relPath, "\\", "/"))
	w.Header().Set("Content-Disposition", "attachment; filename=\""+name+"\"")
	w.Header().Set("Content-Type", "application/octet-stream")
	// ServeContent 支持 Range 请求，大文件断点续传/浏览器下载器都能正常工作。
	http.ServeContent(w, r, name, info.ModTime(), f)
}
