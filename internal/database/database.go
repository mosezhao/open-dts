package database

import (
	"database/sql"
	"fmt"
	"net/url"

	"github.com/mosezhao/open-dts/internal/config"

	_ "github.com/go-sql-driver/mysql"
	_ "github.com/lib/pq"
	_ "github.com/mattn/go-sqlite3"
)

// driverName 把配置里的 type 映射到 database/sql 的驱动名。
// MySQL / Postgres 驱动名跟 type 一致；但 SQLite 驱动名是 "sqlite3" 不是 "sqlite"。
func driverName(t string) string {
	if t == "sqlite" {
		return "sqlite3"
	}
	return t
}

type Database struct {
	DB     *sql.DB
	Type   string
	Config *config.DBConfig
}

func NewDatabase(cfg *config.DBConfig) (*Database, error) {
	var dsn string
	var err error

	switch cfg.Type {
	case "mysql":
		dsn, err = buildMySQLDSN(cfg)
	case "postgres":
		dsn, err = buildPostgresDSN(cfg)
	case "sqlite":
		dsn = cfg.File
	default:
		return nil, fmt.Errorf("unsupported database type: %s", cfg.Type)
	}

	if err != nil {
		return nil, err
	}

	db, err := sql.Open(driverName(cfg.Type), dsn)
	if err != nil {
		return nil, fmt.Errorf("failed to open database connection: %w", err)
	}

	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("failed to ping database: %w", err)
	}

	db.SetMaxOpenConns(20)
	db.SetMaxIdleConns(10)

	return &Database{
		DB:     db,
		Type:   cfg.Type,
		Config: cfg,
	}, nil
}

func buildMySQLDSN(cfg *config.DBConfig) (string, error) {
	params := url.Values{}
	params.Add("charset", "utf8mb4")
	params.Add("parseTime", "true")
	params.Add("loc", "Local")
	params.Add("multiStatements", "true")

	if cfg.SSLMode == "disable" {
		params.Add("tls", "false")
	} else if cfg.SSLMode == "require" {
		params.Add("tls", "true")
	}

	return fmt.Sprintf("%s:%s@tcp(%s:%d)/%s?%s",
		cfg.User,
		cfg.Password,
		cfg.Host,
		cfg.Port,
		cfg.Database,
		params.Encode(),
	), nil
}

func buildPostgresDSN(cfg *config.DBConfig) (string, error) {
	params := fmt.Sprintf("host=%s port=%d user=%s password=%s dbname=%s sslmode=%s",
		cfg.Host,
		cfg.Port,
		cfg.User,
		cfg.Password,
		cfg.Database,
		cfg.SSLMode,
	)
	return params, nil
}

func (d *Database) Close() error {
	if d.DB != nil {
		return d.DB.Close()
	}
	return nil
}

func (d *Database) GetTables(excludeTables []string) ([]string, error) {
	var tables []string
	var err error

	switch d.Type {
	case "mysql":
		tables, err = d.getMySQLTables()
	case "postgres":
		tables, err = d.getPostgresTables()
	case "sqlite":
		tables, err = d.getSQLiteTables()
	default:
		return nil, fmt.Errorf("unsupported database type: %s", d.Type)
	}

	if err != nil {
		return nil, err
	}

	excludeMap := make(map[string]bool)
	for _, t := range excludeTables {
		excludeMap[t] = true
	}

	var filtered []string
	for _, t := range tables {
		if !excludeMap[t] {
			filtered = append(filtered, t)
		}
	}

	return filtered, nil
}

func (d *Database) getMySQLTables() ([]string, error) {
	rows, err := d.DB.Query("SHOW TABLES")
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var tables []string
	for rows.Next() {
		var table string
		if err := rows.Scan(&table); err != nil {
			return nil, err
		}
		tables = append(tables, table)
	}
	return tables, rows.Err()
}

func (d *Database) getPostgresTables() ([]string, error) {
	rows, err := d.DB.Query(`
		SELECT table_name 
		FROM information_schema.tables 
		WHERE table_schema = 'public' 
		AND table_type = 'BASE TABLE'
		ORDER BY table_name
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var tables []string
	for rows.Next() {
		var table string
		if err := rows.Scan(&table); err != nil {
			return nil, err
		}
		tables = append(tables, table)
	}
	return tables, rows.Err()
}

func (d *Database) getSQLiteTables() ([]string, error) {
	rows, err := d.DB.Query(`
		SELECT name FROM sqlite_master 
		WHERE type='table' 
		AND name NOT LIKE 'sqlite_%'
		ORDER BY name
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var tables []string
	for rows.Next() {
		var table string
		if err := rows.Scan(&table); err != nil {
			return nil, err
		}
		tables = append(tables, table)
	}
	return tables, rows.Err()
}
