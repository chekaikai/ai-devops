package connectivity

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/pcxx/ops-platform/internal/clock"
	"github.com/pcxx/ops-platform/internal/store"
)

// KnownHostsRepository 是 HostKeyStore 的 MySQL 实现（表 ssh_known_hosts）。
//
// 主键是 ip:port 而不是主机 ID：同一台机器可能同时被「主机管理」和「Docker 环境」
// 纳管，它们连的是同一个 sshd，理应共享同一份信任记录。
type KnownHostsRepository struct {
	db *store.DB
}

func NewKnownHostsRepository(db *store.DB) *KnownHostsRepository {
	return &KnownHostsRepository{db: db}
}

// EnsureSchema 幂等建表。正式部署走 sql/ 下的升级脚本；这里兜底，
// 避免「升级了二进制但忘了跑 SQL」时所有 SSH 连接都因查表失败而中断。
func (r *KnownHostsRepository) EnsureSchema(ctx context.Context) error {
	_, err := r.db.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS ssh_known_hosts (
		  address       VARCHAR(191)  NOT NULL,
		  key_type      VARCHAR(64)   NOT NULL,
		  fingerprint   VARCHAR(128)  NOT NULL,
		  public_key    TEXT          NOT NULL,
		  first_seen_at VARCHAR(40)   NOT NULL,
		  last_seen_at  VARCHAR(40)   NOT NULL,
		  PRIMARY KEY (address)
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`)
	if err != nil {
		return fmt.Errorf("创建 ssh_known_hosts 表失败: %w", err)
	}
	return nil
}

func (r *KnownHostsRepository) Lookup(ctx context.Context, address string) (KnownHost, bool, error) {
	var h KnownHost
	err := r.db.QueryRowContext(ctx,
		`SELECT address, key_type, fingerprint, public_key, first_seen_at, last_seen_at
		   FROM ssh_known_hosts WHERE address = ?`, address,
	).Scan(&h.Address, &h.KeyType, &h.Fingerprint, &h.PublicKey, &h.FirstSeenAt, &h.LastSeenAt)
	if errors.Is(err, sql.ErrNoRows) {
		return KnownHost{}, false, nil
	}
	if err != nil {
		return KnownHost{}, false, err
	}
	return h, true, nil
}

func (r *KnownHostsRepository) Trust(ctx context.Context, h KnownHost) (KnownHost, error) {
	now := clock.Now()
	if _, err := r.db.ExecContext(ctx,
		`INSERT IGNORE INTO ssh_known_hosts (address, key_type, fingerprint, public_key, first_seen_at, last_seen_at)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		h.Address, h.KeyType, h.Fingerprint, h.PublicKey, now, now,
	); err != nil {
		return KnownHost{}, err
	}
	stored, ok, err := r.Lookup(ctx, h.Address)
	if err != nil {
		return KnownHost{}, err
	}
	if !ok {
		return KnownHost{}, fmt.Errorf("写入后未查到主机指纹记录 %s", h.Address)
	}
	return stored, nil
}

func (r *KnownHostsRepository) Touch(ctx context.Context, address string) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE ssh_known_hosts SET last_seen_at = ? WHERE address = ?`, clock.Now(), address)
	return err
}

func (r *KnownHostsRepository) Forget(ctx context.Context, address string) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM ssh_known_hosts WHERE address = ?`, address)
	return err
}
