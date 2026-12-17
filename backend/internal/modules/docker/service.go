package docker

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/pcxx/ops-platform/internal/apperr"
	"github.com/pcxx/ops-platform/internal/clock"
	"github.com/pcxx/ops-platform/internal/config"
	"github.com/pcxx/ops-platform/internal/cryptox"
	"github.com/pcxx/ops-platform/internal/identity"
	"github.com/pcxx/ops-platform/internal/modules/audit"
	"github.com/pcxx/ops-platform/internal/modules/connectivity"
)

// 容器 / 镜像标识符白名单：Docker 允许字母数字开头，后接 _ . - : / @。
// 拼进远端 shell 之前必须校验，否则一个带空格或分号的 ID 就能注入命令。
var identifierPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.:/@-]{0,199}$`)

// HostView 是环境列表里的一项。绝不返回密码。
type HostView struct {
	ID            string  `json:"id"`
	Name          string  `json:"name"`
	IPAddress     string  `json:"ipAddress"`
	SSHPort       int     `json:"sshPort"`
	SSHUser       string  `json:"sshUser"`
	HasCredential bool    `json:"hasCredential"`
	DockerVersion string  `json:"dockerVersion"`
	Description   string  `json:"description"`
	Status        string  `json:"status"`
	LastCheckedAt *string `json:"lastCheckedAt"`
	LastError     string  `json:"lastError"`
	CreatedAt     string  `json:"createdAt"`
}

type TestResult struct {
	OK        bool   `json:"ok"`
	Version   string `json:"version"`
	Message   string `json:"message"`
	LatencyMS int64  `json:"latencyMs"`
	CheckedAt string `json:"checkedAt"`
}

type Summary struct {
	ServerVersion     string `json:"serverVersion"`
	APIVersion        string `json:"apiVersion"`
	OperatingSystem   string `json:"os"`
	Architecture      string `json:"architecture"`
	KernelVersion     string `json:"kernel"`
	StorageDriver     string `json:"storageDriver"`
	RootDir           string `json:"rootDir"`
	Containers        int    `json:"containers"`
	ContainersRunning int    `json:"containersRunning"`
	ContainersPaused  int    `json:"containersPaused"`
	ContainersStopped int    `json:"containersStopped"`
	Images            int    `json:"images"`
	CPUs              int    `json:"cpus"`
	MemoryBytes       int64  `json:"memoryBytes"`
}

type ContainerView struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Image      string `json:"image"`
	State      string `json:"state"`
	Status     string `json:"status"`
	Ports      string `json:"ports"`
	Command    string `json:"command"`
	CreatedAt  string `json:"createdAt"`
	RunningFor string `json:"runningFor"`
}

type ImageView struct {
	ID           string `json:"id"`
	Repository   string `json:"repository"`
	Tag          string `json:"tag"`
	Digest       string `json:"digest"`
	Size         string `json:"size"`
	CreatedAt    string `json:"createdAt"`
	CreatedSince string `json:"createdSince"`
	Dangling     bool   `json:"dangling"`
}

// Service 是 docker 模块的领域服务。
type Service struct {
	repo        *Repository
	cipher      *cryptox.Cipher
	audit       *audit.Repository
	log         *slog.Logger
	defaultCred config.SSHCredential
	// Pod 终端同款：一次性票据 + 每用户并发上限。
	tickets   *execTicketStore
	execMu    sync.Mutex
	execCount map[string]int
}

const maxExecPerUser = 3

func NewService(repo *Repository, cipher *cryptox.Cipher, auditRepo *audit.Repository, defaultCred config.SSHCredential, log *slog.Logger) *Service {
	return &Service{
		repo: repo, cipher: cipher, audit: auditRepo, log: log,
		defaultCred: defaultCred,
		tickets:     newExecTicketStore(),
		execCount:   make(map[string]int),
	}
}

// ── 环境管理 ────────────────────────────────────────────────

func (s *Service) List(ctx context.Context) ([]HostView, error) {
	rows, err := s.repo.List(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]HostView, 0, len(rows))
	for _, row := range rows {
		out = append(out, toHostView(row))
	}
	return out, nil
}

func (s *Service) Create(ctx context.Context, in HostInput, actor identity.User) (HostView, error) {
	normalized, err := s.validate(ctx, in, "")
	if err != nil {
		return HostView{}, err
	}

	encrypted, err := s.cipher.Encrypt(normalized.SSHPassword)
	if err != nil {
		return HostView{}, apperr.Internal("加密 SSH 密码失败", err)
	}

	now := clock.Now()
	row := HostRow{
		ID:          uuid.NewString(),
		Name:        normalized.Name,
		IP:          normalized.IP,
		SSHPort:     normalized.SSHPort,
		SSHUser:     normalized.SSHUser,
		SSHPassword: encrypted,
		Description: normalized.Description,
		Status:      "unknown",
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := s.repo.Create(ctx, row); err != nil {
		return HostView{}, apperr.Internal("创建 Docker 环境失败", err)
	}
	s.record(ctx, actor, "docker.host.create", row.ID, fmt.Sprintf("新增 Docker 环境 %s（%s）", row.Name, row.IP))
	return toHostView(row), nil
}

func (s *Service) Update(ctx context.Context, id string, in HostInput, actor identity.User) (HostView, error) {
	existing, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return HostView{}, mapRepoError(err)
	}
	normalized, err := s.validate(ctx, in, id)
	if err != nil {
		return HostView{}, err
	}

	password := existing.SSHPassword
	if strings.TrimSpace(in.SSHPassword) != "" {
		encrypted, encErr := s.cipher.Encrypt(in.SSHPassword)
		if encErr != nil {
			return HostView{}, apperr.Internal("加密 SSH 密码失败", encErr)
		}
		password = encrypted
	}

	existing.Name = normalized.Name
	existing.IP = normalized.IP
	existing.SSHPort = normalized.SSHPort
	existing.SSHUser = normalized.SSHUser
	existing.Description = normalized.Description
	existing.SSHPassword = password

	if err := s.repo.Update(ctx, existing); err != nil {
		return HostView{}, mapRepoError(err)
	}
	s.record(ctx, actor, "docker.host.update", id, fmt.Sprintf("更新 Docker 环境 %s", existing.Name))
	return toHostView(existing), nil
}

func (s *Service) Remove(ctx context.Context, id string, actor identity.User) error {
	row, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return mapRepoError(err)
	}
	if err := s.repo.Delete(ctx, id); err != nil {
		return mapRepoError(err)
	}
	s.record(ctx, actor, "docker.host.delete", id, fmt.Sprintf("删除 Docker 环境 %s", row.Name))
	return nil
}

func (s *Service) validate(ctx context.Context, in HostInput, excludeID string) (HostInput, error) {
	in.Name = strings.TrimSpace(in.Name)
	in.IP = strings.TrimSpace(in.IP)
	in.SSHUser = strings.TrimSpace(in.SSHUser)
	in.Description = strings.TrimSpace(in.Description)

	if in.Name == "" {
		return in, apperr.Validation("环境名称不能为空", nil)
	}
	if len([]rune(in.Name)) > 80 {
		return in, apperr.Validation("环境名称不能超过 80 个字符", nil)
	}
	if net.ParseIP(in.IP) == nil {
		return in, apperr.Validation("IP 地址格式不正确", nil)
	}
	if in.SSHPort == 0 {
		in.SSHPort = 22
	}
	if in.SSHPort < 1 || in.SSHPort > 65535 {
		return in, apperr.Validation("SSH 端口必须在 1-65535 之间", nil)
	}
	if in.SSHUser == "" {
		in.SSHUser = "root"
	}

	exists, err := s.repo.NameExists(ctx, in.Name, excludeID)
	if err != nil {
		return in, apperr.Internal("检查环境名称失败", err)
	}
	if exists {
		return in, apperr.Conflict("同名 Docker 环境已存在")
	}
	return in, nil
}

// Test 通过 SSH 执行 docker version 判断环境是否可用，并把结果落库。
func (s *Service) Test(ctx context.Context, id string) (TestResult, error) {
	row, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return TestResult{}, mapRepoError(err)
	}

	start := time.Now()
	out, err := s.run(ctx, row, "docker version --format '{{.Server.Version}}'")
	latency := time.Since(start).Milliseconds()
	checkedAt := clock.Now()

	if err != nil {
		message := friendlyError(err)
		_ = s.repo.UpdateStatus(ctx, id, "failed", "", message)
		return TestResult{OK: false, Message: message, LatencyMS: latency, CheckedAt: checkedAt}, nil
	}

	version := versionLine(out)
	if version == "" {
		message := "远端 docker 未返回版本号，请确认 Docker 服务已启动"
		_ = s.repo.UpdateStatus(ctx, id, "failed", "", message)
		return TestResult{OK: false, Message: message, LatencyMS: latency, CheckedAt: checkedAt}, nil
	}
	if err := s.repo.UpdateStatus(ctx, id, "connected", version, ""); err != nil {
		s.log.Warn("记录 Docker 环境探测结果失败", "error", err)
	}
	return TestResult{OK: true, Version: version, Message: "连接正常", LatencyMS: latency, CheckedAt: checkedAt}, nil
}

func (s *Service) Summary(ctx context.Context, id string) (Summary, error) {
	row, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return Summary{}, mapRepoError(err)
	}
	out, err := s.run(ctx, row, "docker info --format '{{json .}}'")
	if err != nil {
		return Summary{}, apperr.Upstream("读取 Docker 环境概要失败："+friendlyError(err), err)
	}

	var info map[string]any
	if err := json.Unmarshal([]byte(jsonObjectLine(out)), &info); err != nil {
		return Summary{}, apperr.Upstream("Docker info 返回的内容无法解析", err)
	}
	summary := Summary{
		ServerVersion:     str(info["ServerVersion"]),
		APIVersion:        str(info["APIVersion"]),
		OperatingSystem:   str(info["OperatingSystem"]),
		Architecture:      str(info["Architecture"]),
		KernelVersion:     str(info["KernelVersion"]),
		StorageDriver:     str(info["Driver"]),
		RootDir:           str(info["DockerRootDir"]),
		Containers:        integer(info["Containers"]),
		ContainersRunning: integer(info["ContainersRunning"]),
		ContainersPaused:  integer(info["ContainersPaused"]),
		ContainersStopped: integer(info["ContainersStopped"]),
		Images:            integer(info["Images"]),
		CPUs:              integer(info["NCPU"]),
		MemoryBytes:       int64(integer64(info["MemTotal"])),
	}
	if summary.ServerVersion != "" {
		_ = s.repo.UpdateStatus(ctx, id, "connected", summary.ServerVersion, "")
	}
	return summary, nil
}

// ── 容器 ────────────────────────────────────────────────────

func (s *Service) Containers(ctx context.Context, id string) ([]ContainerView, error) {
	row, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return nil, mapRepoError(err)
	}
	out, err := s.run(ctx, row, `docker ps -a --no-trunc --format '{{json .}}'`)
	if err != nil {
		return nil, apperr.Upstream("读取容器列表失败："+friendlyError(err), err)
	}

	items := []ContainerView{}
	scanner := bufio.NewScanner(strings.NewReader(out))
	scanner.Buffer(make([]byte, 0, 64*1024), 2*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || !strings.HasPrefix(line, "{") {
			continue
		}
		var raw struct {
			ID         string `json:"ID"`
			Names      string `json:"Names"`
			Image      string `json:"Image"`
			Command    string `json:"Command"`
			CreatedAt  string `json:"CreatedAt"`
			RunningFor string `json:"RunningFor"`
			Ports      string `json:"Ports"`
			State      string `json:"State"`
			Status     string `json:"Status"`
		}
		if err := json.Unmarshal([]byte(line), &raw); err != nil {
			continue
		}
		items = append(items, ContainerView{
			ID: raw.ID, Name: raw.Names, Image: raw.Image, State: raw.State, Status: raw.Status,
			Ports: raw.Ports, Command: raw.Command, CreatedAt: raw.CreatedAt, RunningFor: raw.RunningFor,
		})
	}
	return items, nil
}

var containerActions = map[string]string{
	"start": "start", "stop": "stop", "restart": "restart",
	"pause": "pause", "unpause": "unpause", "kill": "kill",
}

func (s *Service) ContainerAction(ctx context.Context, id, containerID, action string, actor identity.User) error {
	verb, ok := containerActions[action]
	if !ok {
		return apperr.Validation("不支持的容器操作："+action, nil)
	}
	if err := validateIdentifier(containerID); err != nil {
		return err
	}
	row, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return mapRepoError(err)
	}
	if _, err := s.run(ctx, row, "docker "+verb+" "+quote(containerID)); err != nil {
		return apperr.Upstream("容器操作失败："+friendlyError(err), err)
	}
	s.record(ctx, actor, "docker.container."+verb, containerID,
		fmt.Sprintf("环境 %s 执行 docker %s", row.Name, verb))
	return nil
}

func (s *Service) RemoveContainer(ctx context.Context, id, containerID string, force bool, actor identity.User) error {
	if err := validateIdentifier(containerID); err != nil {
		return err
	}
	row, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return mapRepoError(err)
	}
	cmd := "docker rm "
	if force {
		cmd += "-f "
	}
	if _, err := s.run(ctx, row, cmd+quote(containerID)); err != nil {
		return apperr.Upstream("删除容器失败："+friendlyError(err), err)
	}
	s.record(ctx, actor, "docker.container.remove", containerID, fmt.Sprintf("环境 %s 删除容器", row.Name))
	return nil
}

func (s *Service) ContainerLogs(ctx context.Context, id, containerID string, tail int) (string, error) {
	if err := validateIdentifier(containerID); err != nil {
		return "", err
	}
	if tail <= 0 || tail > 5000 {
		tail = 300
	}
	row, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return "", mapRepoError(err)
	}
	out, err := s.run(ctx, row, fmt.Sprintf("docker logs --tail %d %s", tail, quote(containerID)))
	if err != nil {
		// 容器在跑但日志为空时 docker 会返回非零？不会。真失败才把 stderr 交给前端。
		return "", apperr.Upstream("读取容器日志失败："+friendlyError(err), err)
	}
	return out, nil
}

func (s *Service) ContainerInspect(ctx context.Context, id, containerID string) (json.RawMessage, error) {
	if err := validateIdentifier(containerID); err != nil {
		return nil, err
	}
	row, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return nil, mapRepoError(err)
	}
	out, err := s.run(ctx, row, "docker inspect "+quote(containerID))
	if err != nil {
		return nil, apperr.Upstream("读取容器详情失败："+friendlyError(err), err)
	}
	trimmed := strings.TrimSpace(out)
	if trimmed == "" {
		return json.RawMessage("{}"), nil
	}
	return json.RawMessage(trimmed), nil
}

// ── 镜像 ────────────────────────────────────────────────────

func (s *Service) Images(ctx context.Context, id string) ([]ImageView, error) {
	row, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return nil, mapRepoError(err)
	}
	out, err := s.run(ctx, row, `docker images --format '{{json .}}'`)
	if err != nil {
		return nil, apperr.Upstream("读取镜像列表失败："+friendlyError(err), err)
	}

	items := []ImageView{}
	scanner := bufio.NewScanner(strings.NewReader(out))
	scanner.Buffer(make([]byte, 0, 64*1024), 2*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || !strings.HasPrefix(line, "{") {
			continue
		}
		var raw struct {
			ID           string `json:"ID"`
			Repository   string `json:"Repository"`
			Tag          string `json:"Tag"`
			Digest       string `json:"Digest"`
			Size         string `json:"Size"`
			CreatedAt    string `json:"CreatedAt"`
			CreatedSince string `json:"CreatedSince"`
		}
		if err := json.Unmarshal([]byte(line), &raw); err != nil {
			continue
		}
		items = append(items, ImageView{
			ID: raw.ID, Repository: raw.Repository, Tag: raw.Tag, Digest: raw.Digest,
			Size: raw.Size, CreatedAt: raw.CreatedAt, CreatedSince: raw.CreatedSince,
			Dangling: raw.Repository == "<none>" || raw.Tag == "<none>",
		})
	}
	return items, nil
}

func (s *Service) RemoveImages(ctx context.Context, id string, imageIDs []string, actor identity.User) error {
	if len(imageIDs) == 0 {
		return apperr.Validation("请选择要删除的镜像", nil)
	}
	if len(imageIDs) > 50 {
		return apperr.Validation("一次最多删除 50 个镜像", nil)
	}
	for _, imageID := range imageIDs {
		if err := validateIdentifier(imageID); err != nil {
			return err
		}
	}
	row, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return mapRepoError(err)
	}
	quoted := make([]string, 0, len(imageIDs))
	for _, imageID := range imageIDs {
		quoted = append(quoted, quote(imageID))
	}
	if _, err := s.run(ctx, row, "docker rmi -f "+strings.Join(quoted, " ")); err != nil {
		return apperr.Upstream("删除镜像失败："+friendlyError(err), err)
	}
	s.record(ctx, actor, "docker.image.remove", strings.Join(imageIDs, ","),
		fmt.Sprintf("环境 %s 删除 %d 个镜像", row.Name, len(imageIDs)))
	return nil
}

func (s *Service) PruneImages(ctx context.Context, id string, actor identity.User) (string, error) {
	row, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return "", mapRepoError(err)
	}
	out, err := s.run(ctx, row, "docker image prune -f")
	if err != nil {
		return "", apperr.Upstream("清理悬空镜像失败："+friendlyError(err), err)
	}
	s.record(ctx, actor, "docker.image.prune", id, fmt.Sprintf("环境 %s 清理悬空镜像", row.Name))
	return strings.TrimSpace(out), nil
}

// DeployHost 给流水线部署提供 Docker 主机的 SSH 连接参数（密码只在内存中）。
// 支持按 ID、环境名称或 IP 解析。
func (s *Service) DeployHost(ctx context.Context, ref string) (name, ip string, creds connectivity.Credentials, err error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", "", connectivity.Credentials{}, apperr.NotFound("Docker 环境")
	}
	if row, findErr := s.repo.FindByID(ctx, ref); findErr == nil {
		c, cerr := s.credentials(row)
		return row.Name, row.IP, c, cerr
	}
	rows, listErr := s.repo.List(ctx)
	if listErr != nil {
		return "", "", connectivity.Credentials{}, listErr
	}
	for _, row := range rows {
		if row.Name == ref || row.IP == ref {
			c, cerr := s.credentials(row)
			return row.Name, row.IP, c, cerr
		}
	}
	return "", "", connectivity.Credentials{}, apperr.NotFound("Docker 环境 " + ref)
}

// ── 内部工具 ────────────────────────────────────────────────

// run 通过 SSH 在远端执行 docker 命令。统一 30 秒超时，避免一台失联机器拖住整个请求。
func (s *Service) run(ctx context.Context, row HostRow, command string) (string, error) {
	creds, err := s.credentials(row)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return connectivity.Exec(ctx, row.IP, creds, command)
}

// credentials 解析环境级 SSH 凭据，缺省回落到全局配置。
func (s *Service) credentials(row HostRow) (connectivity.Credentials, error) {
	creds := connectivity.Credentials{
		User:    s.defaultCred.User,
		Port:    s.defaultCred.Port,
		KeyPath: s.defaultCred.KeyPath,
		Timeout: s.defaultCred.Timeout,
	}
	if creds.User == "" {
		creds.User = "root"
	}
	if creds.Port == 0 {
		creds.Port = 22
	}
	if row.SSHUser != "" {
		creds.User = row.SSHUser
	}
	if row.SSHPort > 0 {
		creds.Port = row.SSHPort
	}
	if row.SSHPassword != "" {
		plain, err := s.cipher.Decrypt(row.SSHPassword)
		if err != nil {
			return creds, apperr.Internal("解密 SSH 密码失败", err)
		}
		creds.Password = plain
	} else if s.defaultCred.Password != "" {
		creds.Password = s.defaultCred.Password
	}
	if creds.Password == "" && creds.KeyPath == "" {
		return creds, apperr.Conflict(fmt.Sprintf("环境 %s 未配置 SSH 密码或私钥，请先编辑环境补充凭据", row.Name))
	}
	return creds, nil
}

func (s *Service) record(ctx context.Context, actor identity.User, action, targetID, detail string) {
	if s.audit == nil {
		return
	}
	entry := audit.Entry{
		ActorID: actor.ID, ActorName: actor.Name,
		Action: action, TargetType: "docker_host", TargetID: targetID, Detail: detail,
	}
	if err := s.audit.Record(ctx, entry); err != nil {
		s.log.Error("Docker 操作审计写入失败", "error", err, "action", action)
	}
}

func toHostView(row HostRow) HostView {
	view := HostView{
		ID: row.ID, Name: row.Name, IPAddress: row.IP, SSHPort: row.SSHPort,
		SSHUser: row.SSHUser, HasCredential: row.SSHPassword != "",
		DockerVersion: row.DockerVersion, Description: row.Description,
		Status: row.Status, LastError: row.LastError, CreatedAt: row.CreatedAt,
	}
	if row.LastCheckedAt != "" {
		checked := row.LastCheckedAt
		view.LastCheckedAt = &checked
	}
	return view
}

func mapRepoError(err error) error {
	if errors.Is(err, ErrNotFound) {
		return apperr.NotFound("Docker 环境")
	}
	return err
}

func validateIdentifier(value string) error {
	if !identifierPattern.MatchString(value) {
		return apperr.Validation("资源标识不合法", nil)
	}
	return nil
}

// quote 用单引号包裹参数，把内部的单引号转成 '\”，阻断 shell 注入。
func quote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

func firstLine(text string) string {
	for _, line := range strings.Split(text, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// versionLine 跳过 docker 写在 stderr 的告警（合并输出后它们会排在版本号前面），
// 取第一个看起来像版本号的行。
func versionLine(text string) string {
	versionPattern := regexp.MustCompile(`^v?\d+\.\d+`)
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if versionPattern.MatchString(trimmed) {
			return strings.TrimPrefix(trimmed, "v")
		}
	}
	return firstLine(text)
}

// jsonObjectLine 取第一条以 { 开头的行，避免 docker info 的告警混进 JSON。
func jsonObjectLine(text string) string {
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "{") {
			return trimmed
		}
	}
	return strings.TrimSpace(text)
}

// friendlyError 把 SSH/docker 的原始报错收敛成一句可读提示。
func friendlyError(err error) string {
	if err == nil {
		return ""
	}
	msg := strings.TrimSpace(err.Error())
	if msg == "" {
		return "未知错误"
	}
	if len([]rune(msg)) > 300 {
		runes := []rune(msg)
		msg = string(runes[:300]) + "…"
	}
	return msg
}

func str(value any) string {
	if value == nil {
		return ""
	}
	if s, ok := value.(string); ok {
		return s
	}
	return fmt.Sprint(value)
}

func integer(value any) int {
	return int(integer64(value))
}

func integer64(value any) int64 {
	switch v := value.(type) {
	case float64:
		return int64(v)
	case int64:
		return v
	case int:
		return int64(v)
	case string:
		n, _ := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		return n
	}
	return 0
}
