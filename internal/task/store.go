package task

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

// GlobalStorePath 返回全局任务库路径：tasks/syncTask.sqlite.db
// 所有任务的进度、配置快照、日志统一在这一个文件里，靠 task_id 隔离
const globalStoreDir = "tasks"
const globalStoreFile = "syncTask.sqlite.db"

func GlobalStorePath() string {
	return filepath.Join(globalStoreDir, globalStoreFile)
}

// TaskStore 封装 SQLite 任务管理
type TaskStore struct {
	db   *sql.DB
	path string
}

// OpenStore 打开（不存在则创建）全局 SQLite 任务库
func OpenStore() (*TaskStore, error) {
	return OpenStoreAtPath(GlobalStorePath())
}

// OpenStoreAtPath 打开指定路径的 SQLite（测试用）
func OpenStoreAtPath(path string) (*TaskStore, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return nil, fmt.Errorf("mkdir sqlite dir: %w", err)
	}
	// WAL 模式提升并发写性能
	dsn := path + "?_journal_mode=WAL&_busy_timeout=5000"
	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	if err := db.Ping(); err != nil {
		return nil, fmt.Errorf("ping sqlite: %w", err)
	}
	s := &TaskStore{db: db, path: path}
	if err := s.initSchema(); err != nil {
		return nil, err
	}
	return s, nil
}

// Path 返回底层文件路径
func (s *TaskStore) Path() string { return s.path }

func (s *TaskStore) Close() error { return s.db.Close() }

func (s *TaskStore) initSchema() error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS task (
			task_id        TEXT PRIMARY KEY,
			task_dir       TEXT NOT NULL,
			status         TEXT NOT NULL DEFAULT 'running',
			config_json    TEXT NOT NULL,
			config_hash    TEXT NOT NULL,
			config_path    TEXT,
			total_tables   INTEGER NOT NULL DEFAULT 0,
			start_time     TEXT NOT NULL,
			end_time       TEXT,
			error_log      TEXT
		)`,
		`CREATE TABLE IF NOT EXISTS task_table (
			id             INTEGER PRIMARY KEY AUTOINCREMENT,
			task_id        TEXT NOT NULL,
			table_name     TEXT NOT NULL,
			status         TEXT NOT NULL DEFAULT 'pending',
			config_hash    TEXT NOT NULL,
			total_rows     INTEGER NOT NULL DEFAULT 0,
			success_rows   INTEGER NOT NULL DEFAULT 0,
			failed_rows    INTEGER NOT NULL DEFAULT 0,
			start_time     TEXT,
			end_time       TEXT,
			error_log      TEXT,
			UNIQUE(task_id, table_name)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_task_table_status ON task_table(task_id, status)`,
	}
	for _, stmt := range stmts {
		if _, err := s.db.Exec(stmt); err != nil {
			return fmt.Errorf("init schema: %w", err)
		}
	}
	return nil
}

// SaveTaskConfig 写入任务级配置快照
func (s *TaskStore) SaveTaskConfig(taskID, taskDir, configJSON, configHash, configPath string, totalTables int) error {
	_, err := s.db.Exec(`INSERT OR REPLACE INTO task
		(task_id, task_dir, status, config_json, config_hash, config_path, total_tables, start_time)
		VALUES (?, ?, 'running', ?, ?, ?, ?, ?)`,
		taskID, taskDir, configJSON, configHash, configPath, totalTables, time.Now().UTC().Format(time.RFC3339Nano))
	return err
}

// MarkTaskDone 更新任务最终状态
func (s *TaskStore) MarkTaskDone(taskID, status, errorLog string) error {
	_, err := s.db.Exec(`UPDATE task SET status = ?, end_time = ?, error_log = ? WHERE task_id = ?`,
		status, time.Now().UTC().Format(time.RFC3339Nano), errorLog, taskID)
	return err
}

// LoadTaskConfig 从 SQLite 读回任务级配置（供 -resume 使用）
func (s *TaskStore) LoadTaskConfig(taskID string) (configJSON, configHash string, err error) {
	err = s.db.QueryRow(`SELECT config_json, config_hash FROM task WHERE task_id = ?`, taskID).Scan(&configJSON, &configHash)
	return
}

// LoadTaskDir 从 SQLite 读回任务目录
func (s *TaskStore) LoadTaskDir(taskID string) (taskDir string, err error) {
	err = s.db.QueryRow(`SELECT task_dir FROM task WHERE task_id = ?`, taskID).Scan(&taskDir)
	return
}

// StartTable 插入/覆盖某张表的执行记录（status=running, 重置计数）
func (s *TaskStore) StartTable(taskID, tableName, configHash string) error {
	_, err := s.db.Exec(`INSERT OR REPLACE INTO task_table
		(task_id, table_name, status, config_hash, total_rows, success_rows, failed_rows, start_time, end_time, error_log)
		VALUES (?, ?, 'running', ?, 0, 0, 0, ?, NULL, NULL)`,
		taskID, tableName, configHash, time.Now().UTC().Format(time.RFC3339Nano))
	return err
}

// FinishTable 更新某张表的最终状态
func (s *TaskStore) FinishTable(taskID, tableName, status string, totalRows, successRows, failedRows int, errLog string) error {
	_, err := s.db.Exec(`UPDATE task_table SET
		status = ?, total_rows = ?, success_rows = ?, failed_rows = ?,
		end_time = ?, error_log = ?
		WHERE task_id = ? AND table_name = ?`,
		status, totalRows, successRows, failedRows,
		time.Now().UTC().Format(time.RFC3339Nano), errLog, taskID, tableName)
	return err
}

// ListTables 需要在 resume 时读回这张表
func (s *TaskStore) ListTables(taskID string) ([]string, error) {
	rows, err := s.db.Query(`SELECT table_name FROM task_table WHERE task_id = ? ORDER BY id`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var t string
		rows.Scan(&t)
		out = append(out, t)
	}
	return out, rows.Err()
}

// GetTableStatus 查某张表在 SQLite 中的执行状态
func (s *TaskStore) GetTableStatus(taskID, tableName string) (string, error) {
	var status string
	err := s.db.QueryRow(`SELECT status FROM task_table WHERE task_id = ? AND table_name = ?`, taskID, tableName).Scan(&status)
	if err == sql.ErrNoRows {
		return "", nil // 没记录 = 待执行
	}
	return status, err
}

// TablesToRun 返回任务中所有需要执行的表：
// 未执行(pending) / 运行中(running, 上次可能崩溃) / 失败(failed)
// 跳过已成功(success)的
func (s *TaskStore) TablesToRun(taskID string) ([]string, error) {
	rows, err := s.db.Query(`
		SELECT table_name FROM task_table
		WHERE task_id = ? AND status != 'success'
		ORDER BY id`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var t string
		rows.Scan(&t)
		out = append(out, t)
	}
	return out, rows.Err()
}

// ConfigHashJSON 对 JSON 字节做 SHA256
func ConfigHashJSON(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// ConfigHashFile 对配置文件内容做 SHA256
func ConfigHashFile(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return ConfigHashJSON(data), nil
}

// DumpConfigJSON 将 SyncConfig 序列化为紧凑 JSON
func DumpConfigJSON(cfg interface{}) (string, string, error) {
	data, err := json.Marshal(cfg)
	if err != nil {
		return "", "", err
	}
	return string(data), ConfigHashJSON(data), nil
}
