package jobstore

import (
	"encoding/json"
	"fmt"

	"github.com/inhere/gofer/internal/authz"
)

// AuthMetaLegacyCapsMigrated 是「旧能力位 / 治理开关转成数据库授权」只做一次的持久标记
// （issue gofer-rzd1）：有这一行说明这个数据库已经做过，之后配置里的旧键不再被读取。
const AuthMetaLegacyCapsMigrated = "legacy_caps_migrated"

// legacyCapsGrantActor 是这次迁移写下的授权的 granted_by 值。
const legacyCapsGrantActor = "legacy-caps-migration"

// legacyCapsGrantID 是迁移授权的确定性 id（主体 + 权限），和 seed 的 id 一样不会撞出重复行。
func legacyCapsGrantID(subject, permission string) string {
	return "legacy-caps:" + subject + ":" + permission
}

// ApplyLegacyCapabilityGrants 把旧能力位 / 治理开关推出的授权（authz.LegacyCapabilityGrants）一次性
// 写成数据库授权。
//
//   - 只做一次：标记 auth_meta(legacy_caps_migrated) 与授权行在同一个事务里写，且标记是事务里的第一条
//     语句（先拿到写锁再判断），所以两个进程同时启动也只有一个会写；已经做过时返回 applied=false，
//     不碰任何行（管理员在 web 上撤销过的授权不会被还原）；
//   - 原子：任何一行写失败都整体回滚，包括标记 —— 不留半截状态，下次启动重试；
//   - 授权表代号在同一个事务里递增，入口层的缓存据此失效。
func (s *Store) ApplyLegacyCapabilityGrants(grants []authz.LegacyGrant) (applied bool, err error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return false, fmt.Errorf("jobstore: begin legacy capability migration: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.Exec(`INSERT INTO auth_meta(key, value) VALUES (?, '1') ON CONFLICT(key) DO NOTHING`,
		AuthMetaLegacyCapsMigrated)
	if err != nil {
		return false, fmt.Errorf("jobstore: write auth_meta.%s: %w", AuthMetaLegacyCapsMigrated, err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return false, fmt.Errorf("jobstore: write auth_meta.%s: %w", AuthMetaLegacyCapsMigrated, err)
	} else if n == 0 {
		return false, nil
	}
	now := s.unixNow()
	for _, g := range grants {
		kind, _, err := authz.ParseSubject(g.Subject)
		if err != nil {
			return false, fmt.Errorf("jobstore: legacy capability grant: %w", err)
		}
		exp, err := authz.Expand(g.Permission, kind)
		if err != nil {
			return false, fmt.Errorf("jobstore: legacy capability grant %s %s: %w", g.Subject, g.Permission, err)
		}
		snapshot, err := json.Marshal(exp.Snapshot())
		if err != nil {
			return false, fmt.Errorf("jobstore: legacy capability grant %s %s: %w", g.Subject, g.Permission, err)
		}
		if _, err := tx.Exec(`INSERT INTO auth_grants
  (id, subject, pattern, scope, expires_at, session_owner, session_incarnation,
   granted_by, granted_at, revoked_at, revoked_by, orphaned_at, expand_snapshot, note,
   last_used_at, use_count)
  VALUES (?,?,?,'*',NULL,NULL,NULL,?,?,NULL,NULL,NULL,?,NULL,NULL,0)`,
			legacyCapsGrantID(g.Subject, g.Permission), g.Subject, g.Permission,
			legacyCapsGrantActor, now, string(snapshot)); err != nil {
			return false, fmt.Errorf("jobstore: legacy capability grant %s %s: %w", g.Subject, g.Permission, err)
		}
	}
	if _, err := bumpAuthGrantsVersion(tx); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("jobstore: commit legacy capability migration: %w", err)
	}
	return true, nil
}
