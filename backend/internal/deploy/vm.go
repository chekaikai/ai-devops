package deploy

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/pcxx/ops-platform/internal/modules/connectivity"
)

// VMHost 是一次 SSH 部署所需的主机信息。密码/私钥只在内存中，
// 由 hosts.Service 从加密列解出后经 HostResolver 注入，绝不写入发布单或日志。
type VMHost struct {
	ID          string
	Name        string
	IP          string
	Credentials connectivity.Credentials
}

type HostResolver func(ctx context.Context, hostID string) (VMHost, error)

const defaultRestartCmd = "sudo systemctl restart {{service}}"

type VMDeployer struct {
	resolve HostResolver
}

func NewVMDeployer(resolve HostResolver) *VMDeployer {
	return &VMDeployer{resolve: resolve}
}

func (d *VMDeployer) Type() string { return TypeVM }

// hosts 解析目标主机。历史发布单可能只有 Ansible 主机组、没有具体主机 ID，
// 那种情况下预演会明确说明「不会连接任何机器」，真实执行则直接拒绝。
func (d *VMDeployer) hosts(ctx context.Context, req Request, log func(string)) ([]VMHost, error) {
	ids := req.Target.HostIDs
	if len(ids) == 0 {
		group := req.Target.AnsibleGroup
		if group == "" {
			group = "（未配置）"
		}
		if req.DryRun {
			log(dryPrefix(req) + "目标主机组 " + group + "，但未选择具体主机")
			log("[预演] 不会连接任何机器，也不执行部署命令")
			return nil, nil
		}
		return nil, fmt.Errorf("真实执行必须至少选择一台纳管主机（当前仅配置主机组 %s）", group)
	}
	if d.resolve == nil {
		return nil, fmt.Errorf("主机凭据解析器未配置，无法发布到虚拟机")
	}
	out := make([]VMHost, 0, len(ids))
	seen := map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		host, err := d.resolve(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("读取目标主机 %s 失败：%w", id, err)
		}
		out = append(out, host)
	}
	return out, nil
}

// Apply 在每台目标主机上执行部署脚本（拉取制品、替换版本、写配置等）。
// 脚本用 {{image}} / {{service}} / {{version}} / {{env}} / {{port}} 占位符，
// 由管理员在发布表单里填写，平台不预设任何技术栈（docker / systemd / 脚本都行）。
func (d *VMDeployer) Apply(ctx context.Context, req Request, log func(string)) error {
	hosts, err := d.hosts(ctx, req, log)
	if err != nil {
		return err
	}
	cmd := strings.TrimSpace(req.Target.DeployCmd)
	if cmd == "" {
		if req.DryRun {
			log("[预演] 未配置部署命令：此阶段只记录目标，真实执行时需要填写脚本")
			return nil
		}
		return fmt.Errorf("真实执行必须配置部署命令（支持 {{image}} {{service}} {{version}} 占位符）")
	}
	if len(hosts) == 0 {
		return nil
	}
	log(dryPrefix(req) + fmt.Sprintf("部署目标：%d 台主机，镜像 %s", len(hosts), req.Image))
	for _, host := range hosts {
		script := req.Target.Render(cmd, req)
		log(fmt.Sprintf("→ %s (%s)：%s", host.Name, host.IP, script))
		if req.DryRun {
			log("[预演] 未建立 SSH 连接，命令未执行")
			continue
		}
		out, err := connectivity.Exec(ctx, host.IP, host.Credentials, script)
		if strings.TrimSpace(out) != "" {
			log(strings.TrimSpace(out))
		}
		if err != nil {
			return fmt.Errorf("主机 %s(%s) 部署失败：%w", host.Name, host.IP, err)
		}
		log(fmt.Sprintf("主机 %s 部署脚本执行完成", host.Name))
	}
	return nil
}

// Rollout 分批次重启业务进程，避免所有实例同时不可用。
// 配置了灰度权重（GrayWeights）时按权重序列逐步放量：每批重启对应比例的主机，
// 批与批之间留出观察窗口；未配置灰度时按固定两批滚动。
func (d *VMDeployer) Rollout(ctx context.Context, req Request, log func(string)) error {
	hosts, err := d.hosts(ctx, req, log)
	if err != nil {
		return err
	}
	if len(hosts) == 0 {
		return nil
	}
	cmd := strings.TrimSpace(req.Target.RestartCmd)
	if cmd == "" {
		cmd = defaultRestartCmd
	}

	// 有灰度权重时按权重分批；否则回落到固定两批。
	if len(req.GrayWeights) > 0 {
		return d.rolloutByWeight(ctx, req, hosts, cmd, log)
	}

	batches := 2
	if len(hosts) < 2 {
		batches = 1
	}
	for b := 0; b < batches; b++ {
		part := hosts[b*len(hosts)/batches : (b+1)*len(hosts)/batches]
		log(fmt.Sprintf("%s第 %d/%d 批重启（%d 台）", dryPrefix(req), b+1, batches, len(part)))
		for _, host := range part {
			script := req.Target.Render(cmd, req)
			log(fmt.Sprintf("→ %s (%s)：%s", host.Name, host.IP, script))
			if req.DryRun {
				log("[预演] 未建立 SSH 连接，命令未执行")
				continue
			}
			out, err := connectivity.Exec(ctx, host.IP, host.Credentials, script)
			if strings.TrimSpace(out) != "" {
				log(strings.TrimSpace(out))
			}
			if err != nil {
				return fmt.Errorf("主机 %s(%s) 重启失败：%w", host.Name, host.IP, err)
			}
		}
	}
	if len(hosts) > 0 {
		if req.DryRun {
			log("[预演] 未执行任何重启动作，目标主机进程保持原样")
		} else {
			log("全部批次重启完成")
		}
	}
	return nil
}

// rolloutByWeight 按灰度权重序列分批重启主机：每批放量 = 累计占比 × 主机数。
// 例如 [10,50,100] 在 20 台主机上即先重启 2 台、再补到 10 台、最后全量 20 台。
func (d *VMDeployer) rolloutByWeight(ctx context.Context, req Request, hosts []VMHost, cmd string, log func(string)) error {
	total := len(hosts)
	restarted := 0
	for i, w := range req.GrayWeights {
		if err := ctx.Err(); err != nil {
			return err
		}
		target := int(float64(total)*float64(w)/100 + 0.5)
		if target > total {
			target = total
		}
		if target <= restarted {
			continue
		}
		part := hosts[restarted:target]
		log(fmt.Sprintf("%s灰度第 %d/%d 批：放量到 %d%%（本次 %d 台，累计 %d/%d）",
			dryPrefix(req), i+1, len(req.GrayWeights), w, len(part), target, total))
		for _, host := range part {
			script := req.Target.Render(cmd, req)
			log(fmt.Sprintf("→ %s (%s)：%s", host.Name, host.IP, script))
			if req.DryRun {
				log("[预演] 未建立 SSH 连接，命令未执行")
				continue
			}
			out, err := connectivity.Exec(ctx, host.IP, host.Credentials, script)
			if strings.TrimSpace(out) != "" {
				log(strings.TrimSpace(out))
			}
			if err != nil {
				return fmt.Errorf("主机 %s(%s) 重启失败：%w", host.Name, host.IP, err)
			}
		}
		restarted = target
		// 批与批之间留观察窗口，让上一批先稳住再放下一批。
		if restarted < total && !req.DryRun {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(2 * time.Second):
			}
		}
	}
	if restarted < total {
		log(fmt.Sprintf("%s灰度序列未覆盖全部主机（%d/%d），其余保持原版本", dryPrefix(req), restarted, total))
	}
	return nil
}

// Verify 优先从目标主机视角探活（curl 本机地址），
// 没有健康地址时退化为检查服务单元是否 active。
func (d *VMDeployer) Verify(ctx context.Context, req Request, log func(string)) error {
	hosts, err := d.hosts(ctx, req, log)
	if err != nil {
		return err
	}
	health := req.Target.HealthURL
	if health == "" {
		health = req.HealthURL
	}
	var script string
	if health != "" {
		script = fmt.Sprintf("curl -fsS -o /dev/null -w 'HTTP %%{http_code}' %q", health)
	} else {
		script = req.Target.Render("systemctl is-active {{service}}", req)
	}
	if health != "" {
		log(dryPrefix(req) + "健康地址：" + health)
	} else {
		log(dryPrefix(req) + "未配置健康地址，改用 systemctl is-active 判定")
	}
	if len(hosts) == 0 {
		return nil
	}
	for _, host := range hosts {
		log(fmt.Sprintf("→ %s (%s)：%s", host.Name, host.IP, script))
		if req.DryRun {
			log("[预演] 未发起健康检查")
			continue
		}
		out, err := connectivity.Exec(ctx, host.IP, host.Credentials, script)
		if strings.TrimSpace(out) != "" {
			log(strings.TrimSpace(out))
		}
		if err != nil {
			return fmt.Errorf("主机 %s(%s) 健康检查失败：%w", host.Name, host.IP, err)
		}
	}
	if len(hosts) > 0 {
		if req.DryRun {
			log("[预演] 未执行任何验证动作，本结果不代表目标已就绪")
		} else {
			log("目标主机验证通过，服务已就绪")
		}
	}
	return nil
}
