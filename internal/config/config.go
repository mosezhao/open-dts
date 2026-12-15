package config

import "fmt"

type DBConfig struct {
	Name     string `json:"name,omitempty"` // 数据库别名，用于日志/报告显示（如 "prod" / "staging" / "本地开发"）
	Type     string `json:"type"`
	Host     string `json:"host"`
	Port     int    `json:"port"`
	User     string `json:"user"`
	Password string `json:"password"`
	Database string `json:"database"`
	SSLMode  string `json:"ssl_mode,omitempty"`
	File     string `json:"file,omitempty"`
}

// DisplayName 返回数据库显示名：优先用 Name，否则自动拼成 host:port/db
func (c *DBConfig) DisplayName() string {
	if c.Name != "" {
		return c.Name
	}
	return c.Type + "://" + c.Host + ":" + fmt.Sprintf("%d", c.Port) + "/" + c.Database
}

type SchemaMigrateOptions struct {
	EnableAlterExisting bool   `json:"enable_alter_existing,omitempty"`
	BackupDir           string `json:"backup_dir,omitempty"`
	SkipDropColumn      bool   `json:"skip_drop_column,omitempty"`
	SkipDropIndex       bool   `json:"skip_drop_index,omitempty"`
	SkipDropForeignKey  bool   `json:"skip_drop_foreign_key,omitempty"`
	DryRun              bool   `json:"dry_run,omitempty"`
}

type SyncConfig struct {
	Name           string               `json:"name,omitempty"` // 同步任务别名，整份配置的人类可读标识
	Source         DBConfig             `json:"source"`
	Target         DBConfig             `json:"target"`
	IncludeTables  []string             `json:"include_tables,omitempty"`
	ExcludeTables  []string             `json:"exclude_tables,omitempty"`
	BatchSize      int                  `json:"batch_size,omitempty"`
	Workers        int                  `json:"workers,omitempty"`
	SkipSchemaSync bool                 `json:"skip_schema_sync,omitempty"`
	SkipDataSync   bool                 `json:"skip_data_sync,omitempty"`
	SkipVerify     bool                 `json:"skip_verify,omitempty"`
	AutoRepair     bool                 `json:"auto_repair,omitempty"`
	ReportFile     string               `json:"report_file,omitempty"`
	SchemaMigrate  SchemaMigrateOptions `json:"schema_migrate,omitempty"`
}

// TaskTitle 返回任务显示名：优先 Name，否则默认 "数据同步"
func (c *SyncConfig) TaskTitle() string {
	if c.Name != "" {
		return c.Name
	}
	return "数据同步"
}

func (c *SyncConfig) SetDefaults() {
	if c.BatchSize <= 0 {
		c.BatchSize = 1000
	}
	if c.Workers <= 0 {
		c.Workers = 4
	}
	if c.ReportFile == "" {
		c.ReportFile = "migration_report.json"
	}
}
