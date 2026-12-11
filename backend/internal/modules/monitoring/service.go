package monitoring

import (
	"context"
	"log/slog"
	"math"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sync/errgroup"

	"github.com/pcxx/ops-platform/internal/apperr"
	"github.com/pcxx/ops-platform/internal/cryptox"
	"github.com/pcxx/ops-platform/internal/identity"
	"github.com/pcxx/ops-platform/internal/modules/audit"
)

// DatasourceView 是数据源的安全视图。Secret 永不回传。
type DatasourceView struct {
	ID            string  `json:"id"`
	Name          string  `json:"name"`
	Kind          string  `json:"kind"`
	BaseURL       string  `json:"baseUrl"`
	AuthType      string  `json:"authType"`
	Username      string  `json:"username"`
	HasSecret     bool    `json:"hasSecret"`
	IsDefault     bool    `json:"isDefault"`
	Enabled       bool    `json:"enabled"`
	LastStatus    string  `json:"lastStatus"`
	LastCheckedAt *string `json:"lastCheckedAt"`
	LastError     string  `json:"lastError"`
	PanelCount    int     `json:"panelCount"`
	CreatedAt     string  `json:"createdAt"`
}

type PanelView struct {
	ID           string  `json:"id"`
	DatasourceID string  `json:"datasourceId"`
	Title        string  `json:"title"`
	Query        string  `json:"query"`
	Unit         string  `json:"unit"`
	Kind         string  `json:"kind"`
	Span         int     `json:"span"`
	Sort         int     `json:"sort"`
	Warn         float64 `json:"warn"`
	Crit         float64 `json:"crit"`
}

type TestResult struct {
	OK        bool   `json:"ok"`
	Message   string `json:"message"`
	LatencyMS int64  `json:"latencyMs"`
	CheckedAt string `json:"checkedAt"`
}

type DatasourceInput struct {
	Name      string
	Kind      string
	BaseURL   string
	AuthType  string
	Username  string
	Secret    string
	IsDefault bool
	Enabled   bool
}

type PanelInput struct {
	DatasourceID string
	Title        string
	Query        string
	Unit         string
	Kind         string
	Span         int
	Sort         int
	Warn         float64
	Crit         float64
}

// HostSnapshot 是大屏上主机水位的最小结构，由组装层从 hosts 模块适配进来，
// 这样 monitoring 不必反向依赖 hosts 包。
type HostSnapshot struct {
	Name    string  `json:"name"`
	IP      string  `json:"ip"`
	Env     string  `json:"env"`
	Status  string  `json:"status"`
	CPUPct  float64 `json:"cpuPct"`
	MemPct  float64 `json:"memPct"`
	DiskPct float64 `json:"diskPct"`
	HasData bool    `json:"hasData"`
}

type HostsSnapshot func(ctx context.Context) ([]HostSnapshot, error)

// PanelResult 是一个面板求值后的完整数据，前端直接渲染。
type PanelResult struct {
	PanelView
	Datasource string   `json:"datasource"`
	Series     []Series `json:"series"`
	Value      float64  `json:"value"`
	Level      string   `json:"level"`
	Error      string   `json:"error,omitempty"`
}

// ComponentHealth 是单个组件的健康度汇总，前端用它渲染「组件健康度」卡片。
type ComponentHealth struct {
	Key      string `json:"key"`
	Label    string `json:"label"`
	Healthy  int    `json:"healthy"`
	Warning  int    `json:"warning"`
	Critical int    `json:"critical"`
	Unknown  int    `json:"unknown"`
	Total    int    `json:"total"`
	// Score 是健康度百分比 0~100：healthy / total（total 为 0 时记 100，表示「无对象即无风险」）。
	Score int `json:"score"`
}

// BigScreen 是大屏一次性拿到的全部数据。
type BigScreen struct {
	GeneratedAt   string            `json:"generatedAt"`
	KPI           PlatformKPI       `json:"kpi"`
	Health        []ComponentHealth `json:"health"`
	Hosts         []HostSnapshot    `json:"hosts"`
	Panels        []PanelResult     `json:"panels"`
	Datasources   []DatasourceView  `json:"datasources"`
	MetricsSource string            `json:"metricsSource"`
}

type Service struct {
	repo   *Repository
	cipher *cryptox.Cipher
	audit  *audit.Repository
	log    *slog.Logger
	hosts  HostsSnapshot
}

func NewService(repo *Repository, cipher *cryptox.Cipher, auditRepo *audit.Repository, hostsFn HostsSnapshot, log *slog.Logger) *Service {
	return &Service{repo: repo, cipher: cipher, audit: auditRepo, hosts: hostsFn, log: log}
}

// ── 数据源 ──────────────────────────────────────────────────

func (s *Service) ListDatasources(ctx context.Context) ([]DatasourceView, error) {
	rows, err := s.repo.ListDatasources(ctx)
	if err != nil {
		return nil, err
	}
	panels, err := s.repo.ListPanels(ctx)
	if err != nil {
		return nil, err
	}
	counts := map[string]int{}
	for _, p := range panels {
		counts[p.DatasourceID]++
	}
	out := make([]DatasourceView, 0, len(rows))
	for _, row := range rows {
		v := toDatasourceView(row)
		v.PanelCount = counts[row.ID]
		out = append(out, v)
	}
	return out, nil
}

func (s *Service) CreateDatasource(ctx context.Context, in DatasourceInput, actor identity.User) (DatasourceView, error) {
	if strings.TrimSpace(in.Name) == "" {
		return DatasourceView{}, apperr.Validation("数据源名称不能为空", nil)
	}
	in.Kind = strings.ToLower(strings.TrimSpace(in.Kind))
	if in.Kind == "" {
		in.Kind = "prometheus"
	}
	if in.Kind != "prometheus" && in.Kind != "grafana" {
		return DatasourceView{}, apperr.Validation("数据源类型只能是 prometheus 或 grafana", nil)
	}
	if strings.TrimSpace(in.BaseURL) == "" {
		return DatasourceView{}, apperr.Validation("数据源地址不能为空", nil)
	}
	switch in.AuthType {
	case "", "none":
		in.AuthType = "none"
	case "basic", "bearer":
		if strings.TrimSpace(in.Secret) == "" {
			return DatasourceView{}, apperr.Validation("该认证方式需要填写密码或 Token", nil)
		}
	default:
		return DatasourceView{}, apperr.Validation("认证方式只能是 none / basic / bearer", nil)
	}

	secret, err := s.cipher.Encrypt(in.Secret)
	if err != nil {
		return DatasourceView{}, apperr.Internal("加密凭据失败", err)
	}
	row := DatasourceRow{
		ID: uuid.NewString(), Name: strings.TrimSpace(in.Name), Kind: in.Kind,
		BaseURL:  strings.TrimRight(strings.TrimSpace(in.BaseURL), "/"),
		AuthType: in.AuthType, Username: strings.TrimSpace(in.Username), Secret: secret,
		IsDefault: in.IsDefault, Enabled: in.Enabled,
	}
	if err := s.repo.InsertDatasource(ctx, row); err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return DatasourceView{}, apperr.Conflict("已存在同名数据源：" + row.Name)
		}
		return DatasourceView{}, err
	}
	if in.IsDefault {
		_ = s.repo.SetDefault(ctx, row.ID)
	}
	s.record(ctx, actor, "monitor.datasource.create", row.ID, row.Name+" "+row.BaseURL)

	created, err := s.repo.FindDatasource(ctx, row.ID)
	if err != nil || created == nil {
		return DatasourceView{}, apperr.Internal("读取新建数据源失败", err)
	}
	return toDatasourceView(*created), nil
}

func (s *Service) UpdateDatasource(ctx context.Context, id string, in DatasourceInput, actor identity.User) (DatasourceView, error) {
	row, err := s.repo.FindDatasource(ctx, id)
	if err != nil {
		return DatasourceView{}, err
	}
	if row == nil {
		return DatasourceView{}, apperr.NotFound("数据源")
	}
	row.Name = strings.TrimSpace(in.Name)
	if k := strings.ToLower(strings.TrimSpace(in.Kind)); k == "prometheus" || k == "grafana" {
		row.Kind = k
	}
	row.BaseURL = strings.TrimRight(strings.TrimSpace(in.BaseURL), "/")
	row.AuthType = in.AuthType
	row.Username = strings.TrimSpace(in.Username)
	row.IsDefault, row.Enabled = in.IsDefault, in.Enabled
	// 空 secret 表示「不改」，与集成模块同一语义。
	if strings.TrimSpace(in.Secret) != "" {
		secret, err := s.cipher.Encrypt(in.Secret)
		if err != nil {
			return DatasourceView{}, apperr.Internal("加密凭据失败", err)
		}
		row.Secret = secret
	}
	if err := s.repo.UpdateDatasource(ctx, *row); err != nil {
		return DatasourceView{}, err
	}
	if in.IsDefault {
		_ = s.repo.SetDefault(ctx, id)
	}
	s.record(ctx, actor, "monitor.datasource.update", id, row.Name)
	updated, _ := s.repo.FindDatasource(ctx, id)
	if updated == nil {
		return DatasourceView{}, apperr.Internal("读取更新后的数据源失败", nil)
	}
	return toDatasourceView(*updated), nil
}

func (s *Service) DeleteDatasource(ctx context.Context, id string, actor identity.User) error {
	row, err := s.repo.FindDatasource(ctx, id)
	if err != nil {
		return err
	}
	if row == nil {
		return apperr.NotFound("数据源")
	}
	if err := s.repo.DeleteDatasource(ctx, id); err != nil {
		return err
	}
	s.record(ctx, actor, "monitor.datasource.delete", id, row.Name)
	return nil
}

func (s *Service) TestDatasource(ctx context.Context, id string) (TestResult, error) {
	row, err := s.repo.FindDatasource(ctx, id)
	if err != nil {
		return TestResult{}, err
	}
	if row == nil {
		return TestResult{}, apperr.NotFound("数据源")
	}
	start := time.Now()
	result := TestResult{CheckedAt: time.Now().UTC().Format("2006-01-02T15:04:05.000Z")}
	if row.Kind == "grafana" {
		var msg string
		msg, err = s.pingGrafana(ctx, *row)
		result.Message = msg
	} else {
		var client *PromClient
		client, err = s.client(*row)
		if err == nil {
			var msg string
			msg, err = client.Ping(ctx)
			result.Message = msg
		}
	}
	result.LatencyMS = time.Since(start).Milliseconds()
	if err != nil {
		_ = s.repo.MarkProbe(ctx, id, "failed", err.Error())
		result.OK, result.Message = false, err.Error()
		return result, nil
	}
	_ = s.repo.MarkProbe(ctx, id, "ok", "")
	result.OK = true
	return result, nil
}

// QueryExpr 是「自定义监控」的核心：给一个数据源 + 一条 PromQL，立即出数。
// 界面上可以先用它试表达式，确认有数据再存成面板。
func (s *Service) QueryExpr(ctx context.Context, datasourceID, expr, rangeMode string) ([]Series, error) {
	if strings.TrimSpace(expr) == "" {
		return nil, apperr.Validation("PromQL 表达式不能为空", nil)
	}
	row, err := s.resolveDatasource(ctx, datasourceID)
	if err != nil {
		return nil, err
	}
	client, err := s.client(*row)
	if err != nil {
		return nil, err
	}
	var (
		series   []Series
		queryErr error
	)
	if rangeMode == "range" {
		series, queryErr = client.QueryRange(ctx, expr, time.Now().Add(-time.Hour), time.Now(), time.Minute)
	} else {
		series, queryErr = client.Query(ctx, expr)
	}
	if queryErr != nil {
		// 上游不可达 / PromQL 语法错误都属于「外部依赖失败」，
		// 必须映射成 502 而不是漏成 500：前端对 5xx 会自动重试，对 502 会提示检查数据源。
		return nil, apperr.Upstream("PromQL 查询失败", queryErr)
	}
	return series, nil
}

// ── 面板 ────────────────────────────────────────────────────

func (s *Service) ListPanels(ctx context.Context) ([]PanelView, error) {
	rows, err := s.repo.ListPanels(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]PanelView, 0, len(rows))
	for _, row := range rows {
		out = append(out, toPanelView(row))
	}
	return out, nil
}

func (s *Service) CreatePanel(ctx context.Context, in PanelInput, actor identity.User) (PanelView, error) {
	if strings.TrimSpace(in.Title) == "" || strings.TrimSpace(in.Query) == "" {
		return PanelView{}, apperr.Validation("面板标题与 PromQL 表达式均不能为空", nil)
	}
	ds, err := s.resolveDatasource(ctx, in.DatasourceID)
	if err != nil {
		return PanelView{}, err
	}
	row := PanelRow{
		ID: uuid.NewString(), DatasourceID: ds.ID,
		Title: strings.TrimSpace(in.Title), Query: strings.TrimSpace(in.Query),
		Unit: in.Unit, Kind: defaultString(in.Kind, "line"),
		Span: clamp(in.Span, 1, 3, 1), Sort: in.Sort, Warn: in.Warn, Crit: in.Crit,
	}
	if err := s.repo.InsertPanel(ctx, row); err != nil {
		return PanelView{}, err
	}
	s.record(ctx, actor, "monitor.panel.create", row.ID, row.Title)
	return toPanelView(row), nil
}

func (s *Service) UpdatePanel(ctx context.Context, id string, in PanelInput, actor identity.User) (PanelView, error) {
	row, err := s.repo.FindPanel(ctx, id)
	if err != nil {
		return PanelView{}, err
	}
	if row == nil {
		return PanelView{}, apperr.NotFound("监控面板")
	}
	if in.DatasourceID != "" {
		if _, err := s.resolveDatasource(ctx, in.DatasourceID); err != nil {
			return PanelView{}, err
		}
		row.DatasourceID = in.DatasourceID
	}
	row.Title, row.Query, row.Unit = strings.TrimSpace(in.Title), strings.TrimSpace(in.Query), in.Unit
	row.Kind = defaultString(in.Kind, "line")
	row.Span, row.Sort = clamp(in.Span, 1, 3, 1), in.Sort
	row.Warn, row.Crit = in.Warn, in.Crit
	if err := s.repo.UpdatePanel(ctx, *row); err != nil {
		return PanelView{}, err
	}
	s.record(ctx, actor, "monitor.panel.update", id, row.Title)
	return toPanelView(*row), nil
}

func (s *Service) DeletePanel(ctx context.Context, id string, actor identity.User) error {
	if err := s.repo.DeletePanel(ctx, id); err != nil {
		return err
	}
	s.record(ctx, actor, "monitor.panel.delete", id, "")
	return nil
}

// ── 大屏 ────────────────────────────────────────────────────

// BigScreenData 并发求值所有面板。单个数据源挂掉只影响它自己的面板，
// 大屏其余部分照常展示 —— 监控大屏最忌讳「一个数据源超时整屏白板」。
func (s *Service) BigScreenData(ctx context.Context, host string) (BigScreen, error) {
	kpi, err := s.repo.KPI(ctx)
	if err != nil {
		return BigScreen{}, err
	}
	datasources, err := s.ListDatasources(ctx)
	if err != nil {
		return BigScreen{}, err
	}
	panels, err := s.repo.ListPanels(ctx)
	if err != nil {
		return BigScreen{}, err
	}

	hostPattern := sanitizeHostPattern(host)
	names := map[string]string{}
	clients := map[string]*PromClient{}
	rows, _ := s.repo.ListDatasources(ctx)
	for _, row := range rows {
		names[row.ID] = row.Name
		if !row.Enabled || row.Kind == "grafana" {
			continue
		}
		client, err := s.client(row)
		if err == nil {
			clients[row.ID] = client
		}
	}

	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()

	results := make([]PanelResult, len(panels))
	var mu sync.Mutex
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(8)
	for i, p := range panels {
		i, p := i, p
		g.Go(func() error {
			res := PanelResult{PanelView: toPanelView(p), Datasource: names[p.DatasourceID], Series: []Series{}, Level: "normal"}
			// Grafana 嵌入面板：query 存的是仪表盘 URL，不需要走 PromQL 查询。
			if p.Kind == "iframe" {
				res.Datasource = "Grafana"
				mu.Lock()
				results[i] = res
				mu.Unlock()
				return nil
			}
			client, ok := clients[p.DatasourceID]
			if !ok {
				res.Error = "数据源不可用或未启用"
				res.Level = "unknown"
			} else {
				expr := strings.ReplaceAll(p.Query, "$host", hostPattern)
				series, err := client.QueryRange(gctx, expr, time.Now().Add(-time.Hour), time.Now(), time.Minute)
				if err != nil {
					res.Error = err.Error()
					res.Level = "unknown"
				} else {
					// PromQL 里除以 0 之类会产生 NaN/Inf，直接跳过这些点，
					// 否则 encoding/json 会整包报错，大屏直接空白。
					clean := make([]Series, 0, len(series))
					for _, item := range series {
						if math.IsNaN(item.Value) || math.IsInf(item.Value, 0) {
							continue
						}
						clean = append(clean, item)
						res.Value += item.Value
					}
					if math.IsNaN(res.Value) || math.IsInf(res.Value, 0) {
						res.Value = 0
					}
					res.Series = clean
					res.Level = levelOf(res.Value, p.Warn, p.Crit)
				}
			}
			mu.Lock()
			results[i] = res
			mu.Unlock()
			return nil
		})
	}
	_ = g.Wait()

	hostList := []HostSnapshot{}
	if s.hosts != nil {
		if list, err := s.hosts(ctx); err == nil {
			hostList = list
		} else {
			s.log.Warn("大屏读取主机水位失败", "reason", err)
		}
	}
	sort.SliceStable(results, func(i, j int) bool { return results[i].Sort < results[j].Sort })

	return BigScreen{
		GeneratedAt:   time.Now().UTC().Format("2006-01-02T15:04:05.000Z"),
		KPI:           kpi,
		Health:        buildHealth(kpi),
		Hosts:         hostList,
		Panels:        results,
		Datasources:   datasources,
		MetricsSource: "prometheus+ssh",
	}, nil
}

// buildHealth 基于 KPI 汇总各组件健康度。
// 业务服务暂无独立健康检查结果，健康度用「最近发布成功率」近似；
// 主机/集群/数据源用各自的探测状态；发布流水线用成功/失败发布单。
func buildHealth(kpi PlatformKPI) []ComponentHealth {
	items := []ComponentHealth{
		{
			Key: "hosts", Label: "主机",
			Healthy:  kpi.OnlineHosts,
			Warning:  kpi.DegradedHosts,
			Critical: kpi.OfflineHosts,
			Total:    kpi.Hosts,
		},
		{
			Key: "clusters", Label: "K8s 集群",
			Healthy:  kpi.HealthyCluster,
			Critical: kpi.Clusters - kpi.HealthyCluster,
			Total:    kpi.Clusters,
		},
		{
			Key: "datasources", Label: "数据源",
			Healthy:  kpi.HealthyDatasource,
			Critical: kpi.Datasources - kpi.HealthyDatasource,
			Total:    kpi.Datasources,
		},
		{
			Key: "services", Label: "业务服务",
			Healthy: kpi.Services,
			Total:   kpi.Services,
		},
		{
			Key: "pipelines", Label: "发布流水线",
			Healthy:  kpi.SuccessRelease,
			Critical: kpi.FailedRelease,
			Total:    kpi.SuccessRelease + kpi.FailedRelease,
		},
	}
	for i := range items {
		it := &items[i]
		if it.Total == 0 {
			it.Score = 100
			continue
		}
		it.Score = it.Healthy * 100 / it.Total
	}
	return items
}

// ── 内部 ────────────────────────────────────────────────────

func (s *Service) resolveDatasource(ctx context.Context, id string) (*DatasourceRow, error) {
	if strings.TrimSpace(id) != "" {
		row, err := s.repo.FindDatasource(ctx, id)
		if err != nil {
			return nil, err
		}
		if row == nil {
			return nil, apperr.NotFound("数据源")
		}
		return row, nil
	}
	row, err := s.repo.FindDefaultDatasource(ctx)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, apperr.Validation("尚未配置 Prometheus 数据源，请先在「自定义监控」里添加", nil)
	}
	return row, nil
}

// pingGrafana 用 /api/health 判断 Grafana 是否可达。
func (s *Service) pingGrafana(ctx context.Context, row DatasourceRow) (string, error) {
	secret, err := s.cipher.Decrypt(row.Secret)
	if err != nil {
		return "", apperr.Internal("解密数据源凭据失败，请重新录入", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, row.BaseURL+"/api/health", nil)
	if err != nil {
		return "", err
	}
	switch row.AuthType {
	case "basic":
		req.SetBasicAuth(row.Username, secret)
	case "bearer":
		req.Header.Set("Authorization", "Bearer "+secret)
	}
	client := &http.Client{Timeout: 8 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		return "", apperr.Validation("Grafana 返回 HTTP "+resp.Status, nil)
	}
	return "Grafana 连接正常", nil
}

// HostValues 读取 Prometheus 的 host 标签，给自定义监控的主机下拉框用。
func (s *Service) HostValues(ctx context.Context) ([]string, error) {
	row, err := s.repo.FindDefaultDatasource(ctx)
	if err != nil {
		return nil, err
	}
	if row == nil || !row.Enabled || row.Kind == "grafana" {
		return []string{}, nil
	}
	client, err := s.client(*row)
	if err != nil {
		return nil, err
	}
	return client.LabelValues(ctx, "host")
}

// sanitizeHostPattern 只允许主机名/标签值，避免把用户输入直接拼进 PromQL。
func sanitizeHostPattern(host string) string {
	host = strings.TrimSpace(host)
	if host == "" || host == "all" {
		return ".*"
	}
	for _, r := range host {
		if !(r == '.' || r == '-' || r == '_' || r == ':' || (r >= '0' && r <= '9') ||
			(r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')) {
			return ".*"
		}
	}
	return host
}

func (s *Service) client(row DatasourceRow) (*PromClient, error) {
	if row.Kind == "grafana" {
		return nil, apperr.Validation("Grafana 数据源不支持 PromQL 查询，请使用 Grafana 嵌入面板", nil)
	}
	secret, err := s.cipher.Decrypt(row.Secret)
	if err != nil {
		return nil, apperr.Internal("解密数据源凭据失败，请重新录入", err)
	}
	client, err := NewPromClient(row.BaseURL, row.AuthType, row.Username, secret)
	if err != nil {
		return nil, apperr.Validation("数据源配置不合法: "+err.Error(), nil)
	}
	return client, nil
}

func (s *Service) record(ctx context.Context, actor identity.User, action, targetID, detail string) {
	if s.audit == nil {
		return
	}
	_ = s.audit.Record(ctx, audit.Entry{
		ActorID: actor.ID, ActorName: actor.Name, Action: action,
		TargetType: "monitoring", TargetID: targetID, Detail: detail,
	})
}

func toDatasourceView(r DatasourceRow) DatasourceView {
	return DatasourceView{
		ID: r.ID, Name: r.Name, Kind: r.Kind, BaseURL: r.BaseURL, AuthType: r.AuthType,
		Username: r.Username, HasSecret: r.Secret != "", IsDefault: r.IsDefault,
		Enabled: r.Enabled, LastStatus: r.LastStatus, LastCheckedAt: r.LastCheckedAt,
		LastError: r.LastError, CreatedAt: r.CreatedAt,
	}
}

func toPanelView(p PanelRow) PanelView {
	return PanelView{
		ID: p.ID, DatasourceID: p.DatasourceID, Title: p.Title, Query: p.Query,
		Unit: p.Unit, Kind: p.Kind, Span: p.Span, Sort: p.Sort, Warn: p.Warn, Crit: p.Crit,
	}
}

func levelOf(value, warn, crit float64) string {
	if crit > 0 && value >= crit {
		return "critical"
	}
	if warn > 0 && value >= warn {
		return "warning"
	}
	return "normal"
}

func defaultString(v, fallback string) string {
	if strings.TrimSpace(v) == "" {
		return fallback
	}
	return v
}

func clamp(v, min, max, fallback int) int {
	if v == 0 {
		return fallback
	}
	if v < min {
		return min
	}
	if v > max {
		return max
	}
	return v
}
