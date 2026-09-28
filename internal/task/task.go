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
	StartTime  time.Time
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

	dirs := []string{taskDir, schemaDir, sqlDumpDir}
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0755); err != nil {
			return nil, fmt.Errorf("failed to create directory %s: %w", d, err)
		}
	}

	return &Task{
		TaskID:     taskID,
		TaskDir:    taskDir,
		SchemaDir:  schemaDir,
		SQLDumpDir: sqlDumpDir,
		ReportFile: reportFile,
		LogFile:    logFile,
		StartTime:  time.Now(),
	}, nil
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
