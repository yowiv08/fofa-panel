package backend

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"strings"
)

type DatabaseMigrationStep struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description"`
}

type DatabaseMigrationStatus struct {
	CurrentVersion int                     `json:"current_version"`
	TargetVersion  int                     `json:"target_version"`
	NeedsMigration bool                    `json:"needs_migration"`
	PendingSteps   []DatabaseMigrationStep `json:"pending_steps"`
}

type DatabaseMigrationResult struct {
	DatabaseMigrationStatus
	Migrated        bool                    `json:"migrated"`
	PreviousVersion int                     `json:"previous_version"`
	AppliedSteps    []DatabaseMigrationStep `json:"applied_steps"`
}

var requiredAuxTables = []string{
	"captcha_settings",
	"api_token_policies",
	"api_token_requests",
	"quota_disabled_accounts",
	"login_batches",
	"task_settings",
	"query_settings",
	"access_settings",
}

const auxSettingsSchema = `
CREATE TABLE IF NOT EXISTS captcha_settings (
 id INTEGER PRIMARY KEY CHECK(id=1), provider TEXT NOT NULL, api TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS task_settings (
 id INTEGER PRIMARY KEY CHECK(id=1), max_concurrent_tasks INTEGER NOT NULL CHECK(max_concurrent_tasks>=0)
);
CREATE TABLE IF NOT EXISTS query_settings (
 id INTEGER PRIMARY KEY CHECK(id=1), query_threshold INTEGER NOT NULL CHECK(query_threshold>0),
 max_page_size INTEGER NOT NULL CHECK(max_page_size>0)
);
CREATE TABLE IF NOT EXISTS access_settings (
 id INTEGER PRIMARY KEY CHECK(id=1), same_origin_only INTEGER NOT NULL CHECK(same_origin_only IN (0,1))
);`

func ensureAuxTables(exec interface {
	Exec(string, ...any) (sql.Result, error)
}) error {
	for _, ddl := range []string{auxSettingsSchema, tokenPolicySchema, accountQuotaSchema, batchLoginSchema} {
		if _, err := exec.Exec(ddl); err != nil {
			return err
		}
	}
	return nil
}

func readTableSet(q interface {
	Query(string, ...any) (*sql.Rows, error)
}) (map[string]bool, error) {
	rows, err := q.Query("SELECT name FROM sqlite_master WHERE type='table'")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tables := map[string]bool{}
	for rows.Next() {
		var name string
		if err = rows.Scan(&name); err != nil {
			return nil, err
		}
		tables[name] = true
	}
	return tables, rows.Err()
}

func migrationRequiredError(message string) *Error {
	return NewError(http.StatusConflict, "migration_required", message)
}

func (s *Store) hasTableLocked(name string) bool {
	return s.tables[name]
}

func (s *Store) hasTable(name string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.tables[name]
}

func (s *Store) pendingMigrationStepsLocked() []DatabaseMigrationStep {
	steps := []DatabaseMigrationStep{}
	if s.dbVersion == 3 {
		steps = append(steps, DatabaseMigrationStep{
			ID:          "v3_to_v4",
			Title:       "升级账号表结构（v3 → v4）",
			Description: "将 accounts.email 改为非空唯一索引，支持保存多个无邮箱的令牌登录账号。",
		})
	}
	var missing []string
	for _, name := range requiredAuxTables {
		if !s.tables[name] {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		steps = append(steps, DatabaseMigrationStep{
			ID:          "aux_tables",
			Title:       "补全扩展配置表",
			Description: "创建缺失的数据表：" + strings.Join(missing, "、") + "。",
		})
	}
	return steps
}

func (s *Store) migrationStatusLocked() DatabaseMigrationStatus {
	pending := s.pendingMigrationStepsLocked()
	return DatabaseMigrationStatus{
		CurrentVersion: s.dbVersion,
		TargetVersion:  schemaVersion,
		NeedsMigration: len(pending) > 0,
		PendingSteps:   pending,
	}
}

func (s *Store) DatabaseMigrationStatus() DatabaseMigrationStatus {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.migrationStatusLocked()
}

func (s *Store) runMigrationTx(needRebuild bool) (int, error) {
	ctx := context.Background()
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return 0, NewError(500, "migration_failed", "无法获取数据库连接，迁移未执行")
	}
	defer conn.Close()

	if needRebuild {
		if _, err = conn.ExecContext(ctx, "PRAGMA foreign_keys=OFF"); err != nil {
			return 0, NewError(500, "migration_failed", "关闭外键检查失败，迁移未执行")
		}
		defer func() {
			_, _ = conn.ExecContext(ctx, "PRAGMA foreign_keys=ON")
		}()
	}

	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return 0, NewError(500, "migration_failed", "开启迁移事务失败，迁移未执行")
	}
	defer tx.Rollback()

	var version int
	if err = tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return 0, NewError(500, "migration_failed", "读取数据库版本失败，迁移未执行")
	}
	if version != s.dbVersion {
		return 0, NewError(409, "migration_conflict", "数据库版本已变化，请刷新页面后重试")
	}
	switch version {
	case 3:
		if _, err = tx.ExecContext(ctx, migrateV3ToV4); err != nil {
			return 0, NewError(500, "migration_failed", fmt.Sprintf("迁移账号表到 v4 失败：%v", err))
		}
		version = schemaVersion
	case schemaVersion:
	default:
		return 0, NewError(400, "unsupported_schema", fmt.Sprintf("不支持从数据库版本 v%d 迁移", version))
	}
	if err = ensureAuxTables(tx); err != nil {
		return 0, NewError(500, "migration_failed", fmt.Sprintf("创建扩展数据表失败：%v", err))
	}
	fkRows, err := tx.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return 0, NewError(500, "migration_failed", "外键完整性检查失败，迁移已回滚")
	}
	hasFKError := fkRows.Next()
	fkRows.Close()
	if hasFKError {
		return 0, NewError(500, "migration_failed", "数据库外键完整性校验未通过，迁移已回滚")
	}
	if err = tx.Commit(); err != nil {
		return 0, NewError(500, "migration_failed", "提交迁移事务失败，迁移已回滚")
	}
	if needRebuild {
		if _, err = conn.ExecContext(ctx, "PRAGMA foreign_keys=ON"); err != nil {
			return 0, NewError(500, "migration_failed", "迁移已提交，但重新启用外键约束失败")
		}
	}
	return version, nil
}

func (s *Store) MigrateDatabase() (DatabaseMigrationResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lock == nil {
		return DatabaseMigrationResult{}, NewError(503, "store_closed", "后端正在关闭")
	}
	prevVersion := s.dbVersion
	pending := s.pendingMigrationStepsLocked()
	if len(pending) == 0 {
		return DatabaseMigrationResult{
			DatabaseMigrationStatus: s.migrationStatusLocked(),
			Migrated:                false,
			PreviousVersion:         prevVersion,
			AppliedSteps:            []DatabaseMigrationStep{},
		}, nil
	}

	needRebuild := s.dbVersion < schemaVersion
	version, err := s.runMigrationTx(needRebuild)
	if err != nil {
		return DatabaseMigrationResult{}, err
	}

	tables, err := readTableSet(s.db)
	if err != nil {
		return DatabaseMigrationResult{}, NewError(500, "migration_failed", "刷新数据库表结构状态失败")
	}
	s.dbVersion = version
	s.tables = tables

	next := cloneState(s.state)
	next.Version = version
	applyAccountQuotaPolicy(&next)
	if err = s.persist(next, nil); err != nil {
		return DatabaseMigrationResult{}, NewError(500, "migration_failed", "迁移完成但同步配置表失败")
	}
	s.state = next

	return DatabaseMigrationResult{
		DatabaseMigrationStatus: s.migrationStatusLocked(),
		Migrated:                true,
		PreviousVersion:         prevVersion,
		AppliedSteps:            pending,
	}, nil
}

func (s *Server) getDatabaseMigration(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.store.DatabaseMigrationStatus())
}

func (s *Server) migrateDatabase(w http.ResponseWriter, r *http.Request) {
	var body struct{}
	if err := readJSON(w, r, &body, true); err != nil {
		writeError(w, err)
		return
	}
	s.jobs.mu.Lock()
	defer s.jobs.mu.Unlock()
	if s.jobs.closed {
		writeError(w, NewError(http.StatusServiceUnavailable, "shutting_down", "后端正在关闭"))
		return
	}
	if len(s.jobs.active) > 0 || s.jobs.running > 0 || len(s.jobs.queue) > 0 {
		writeError(w, NewError(http.StatusConflict, "migration_busy", "当前有正在执行或排队的任务，请等待任务完成或取消后再迁移数据库"))
		return
	}
	result, err := s.store.MigrateDatabase()
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}
