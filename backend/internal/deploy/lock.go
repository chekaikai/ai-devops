package deploy

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"sort"
	"strings"
	"time"
)

// All keys for a deployment belong to one MySQL session. Never return a
// session to the pool with advisory locks still held, even after cancellation.
func LockTargets(ctx context.Context, db *sql.DB, keys ...string) (func(), error) {
	if len(keys) == 0 {
		return nil, fmt.Errorf("无法识别发布目标")
	}
	wait, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	conn, err := db.Conn(wait)
	if err != nil {
		return nil, err
	}
	held := []string{}
	discard := false
	release := func() {
		defer conn.Close()
		cleanup, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		for _, name := range held {
			var ok int
			if err := conn.QueryRowContext(cleanup, "SELECT RELEASE_LOCK(?)", name).Scan(&ok); err != nil || ok != 1 {
				discard = true
				break
			}
		}
		if discard {
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		}
	}
	sort.Strings(keys)
	for i, key := range keys {
		if i > 0 && key == keys[i-1] {
			continue
		}
		name := fmt.Sprintf("%x", sha256.Sum256([]byte("ai-devops/deploy/"+key)))
		var ok int
		if err := conn.QueryRowContext(wait, "SELECT GET_LOCK(?,0)", name).Scan(&ok); err != nil {
			discard = true
			release()
			return nil, fmt.Errorf("获取发布锁失败: %w", err)
		}
		if ok != 1 {
			release()
			return nil, fmt.Errorf("目标 %s 正在发布，请等待完成后重试", key)
		}
		held = append(held, name)
	}
	return release, nil
}

func WorkloadKey(cluster string, t Target) string {
	return strings.ToLower(strings.Join([]string{"k8s", strings.TrimSpace(cluster), strings.TrimSpace(t.Namespace), t.WorkloadKindOrDefault(), strings.TrimSpace(t.Deployment)}, "/"))
}
func HostKey(ip string) string { return "host/" + strings.ToLower(strings.TrimSpace(ip)) }

func (d *K8sDeployer) LockKeys(ctx context.Context, req Request) ([]string, error) {
	_, name, err := d.resolve(ctx, req.Target.ClusterID)
	if err != nil {
		return nil, err
	}
	return []string{WorkloadKey(name, req.Target)}, nil
}
func (d *VMDeployer) LockKeys(ctx context.Context, req Request) ([]string, error) {
	hosts, err := d.hosts(ctx, req, func(string) {})
	if err != nil {
		return nil, err
	}
	keys := []string{}
	for _, h := range hosts {
		keys = append(keys, HostKey(h.IP))
	}
	return keys, nil
}

type TargetLocker func(context.Context, ...string) (func(), error)

func DatabaseLocker(db *sql.DB) TargetLocker {
	return func(ctx context.Context, keys ...string) (func(), error) { return LockTargets(ctx, db, keys...) }
}
