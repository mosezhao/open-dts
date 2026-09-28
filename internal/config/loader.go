package config

import (
	"encoding/json"
	"fmt"
	"os"
)

func LoadConfig(filePath string) (*SyncConfig, error) {
	data, err := os.ReadFile(filePath)
	if err != nil {
		return nil, fmt.Errorf("failed to read config file: %w", err)
	}

	var cfg SyncConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("failed to parse config JSON: %w", err)
	}

	if err := cfg.validate(); err != nil {
		return nil, err
	}

	cfg.SetDefaults()
	return &cfg, nil
}

func (c *SyncConfig) validate() error {
	if err := validateDBConfig(&c.Source, "source"); err != nil {
		return err
	}
	if err := validateDBConfig(&c.Target, "target"); err != nil {
		return err
	}
	if len(c.IncludeTables) > 0 && len(c.ExcludeTables) > 0 {
		return fmt.Errorf("include_tables and exclude_tables cannot be specified at the same time")
	}
	return nil
}

func validateDBConfig(c *DBConfig, name string) error {
	if c.Type == "" {
		return fmt.Errorf("%s database type is required", name)
	}
	switch c.Type {
	case "mysql", "postgres", "sqlite":
	default:
		return fmt.Errorf("%s database type '%s' is not supported, use 'mysql', 'postgres', or 'sqlite'", name, c.Type)
	}

	if c.Type == "sqlite" {
		if c.File == "" {
			return fmt.Errorf("%s sqlite database file path is required", name)
		}
		return nil
	}

	if c.Host == "" {
		return fmt.Errorf("%s database host is required", name)
	}
	if c.Port <= 0 {
		switch c.Type {
		case "mysql":
			c.Port = 3306
		case "postgres":
			c.Port = 5432
		}
	}
	if c.User == "" {
		return fmt.Errorf("%s database user is required", name)
	}
	if c.Database == "" {
		return fmt.Errorf("%s database name is required", name)
	}
	if c.SSLMode == "" {
		c.SSLMode = "disable"
	}
	return nil
}
