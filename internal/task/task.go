package task

import (
	"fmt"
	"os"
	"path/filepath"
	"time"
)

type Task struct {
	TaskID     string
	TaskDir    string
	SchemaDir  string
	SQLDumpDir string
	ReportFile string
	LogFile    string
	SQLiteFile string // 新增：SQLite 任务库路径
	StartTime  time.Time
	Store      *TaskStore // 新增：打开的 SQLite 存储
}

func GenerateTaskID() string {
	now := time.Now()
	return fmt.Sprintf("dts_%s_%06d",
		now.Format("20060102_150405"),
		now.Nanosecond()/1000%1000000)
}

func NewTask(baseDir string) (*Task, error) {
	if baseDir == "" {
		baseDir = "tasks"
	}

	taskID := GenerateTaskID()
	taskDir := filepath.Join(baseDir, taskID)
	schemaDir := filepath.Join(taskDir, "schema")
	sqlDumpDir := filepath.Join(taskDir, "sql")
	logFile := filepath.Join(taskDir, "run.log")
	reportFile := filepath.Join(taskDir, "migration_report.json")
	sqliteFile := DBPath(taskDir, taskID)

	dirs := []string{taskDir, schemaDir, sqlDumpDir}
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0755); err != nil {
			return nil, fmt.Errorf("failed to create directory %s: %w", d, err)
		}
	}

	store, err := OpenStore(taskDir, taskID)
	if err != nil {
		return nil, fmt.Errorf("failed to open task store: %w", err)
	}

	return &Task{
		TaskID:     taskID,
		TaskDir:    taskDir,
		SchemaDir:  schemaDir,
		SQLDumpDir: sqlDumpDir,
		ReportFile: reportFile,
		LogFile:    logFile,
		SQLiteFile: sqliteFile,
		StartTime:  time.Now(),
		Store:      store,
	}, nil
}

// OpenTaskForResume 打开已存在任务的目录 + SQLite（用于 -resume）
func OpenTaskForResume(baseDir, taskID string) (*Task, error) {
	if baseDir == "" {
		baseDir = "tasks"
	}
	taskDir := filepath.Join(baseDir, taskID)
	if _, err := os.Stat(taskDir); err != nil {
		return nil, fmt.Errorf("task directory %s not found: %w", taskDir, err)
	}
	store, err := OpenStore(taskDir, taskID)
	if err != nil {
		return nil, fmt.Errorf("open task store: %w", err)
	}
	return &Task{
		TaskID:     taskID,
		TaskDir:    taskDir,
		SchemaDir:  filepath.Join(taskDir, "schema"),
		SQLDumpDir: filepath.Join(taskDir, "sql"),
		ReportFile: filepath.Join(taskDir, "migration_report.json"),
		LogFile:    filepath.Join(taskDir, "run.log"),
		SQLiteFile: DBPath(taskDir, taskID),
		StartTime:  time.Now(),
		Store:      store,
	}, nil
}

// Close 关闭 SQLite 连接
func (t *Task) Close() {
	if t.Store != nil {
		t.Store.Close()
	}
}

func (t *Task) GetSchemaFile(tableName string) string {
	return filepath.Join(t.SchemaDir, fmt.Sprintf("%s.sql", tableName))
}

func (t *Task) GetSQLDumpFile(tableName string, batchNo int) string {
	if batchNo <= 0 {
		return filepath.Join(t.SQLDumpDir, fmt.Sprintf("%s.sql", tableName))
	}
	return filepath.Join(t.SQLDumpDir, fmt.Sprintf("%s_%06d.sql", tableName, batchNo))
}

func (t *Task) GetSQLDumpFiles(tableName string) ([]string, error) {
	pattern := filepath.Join(t.SQLDumpDir, fmt.Sprintf("%s*.sql", tableName))
	matches, err := filepath.Glob(pattern)
	if err != nil {
		return nil, err
	}
	if len(matches) == 0 {
		single := t.GetSQLDumpFile(tableName, 0)
		if _, err := os.Stat(single); err == nil {
			return []string{single}, nil
		}
	}
	return matches, nil
}
