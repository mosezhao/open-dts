package schema

import (
	"fmt"
	"strings"
	"time"

	"github.com/mosezhao/open-dts/internal/database"
)

type Synchronizer struct {
	SourceDB    *database.Database
	TargetDB    *database.Database
	MigrateCfg  MigratorConfig
	EnableAlter bool
}

func NewSynchronizer(src, tgt *database.Database) *Synchronizer {
	return &Synchronizer{SourceDB: src, TargetDB: tgt, MigrateCfg: DefaultMigratorConfig()}
}

func (s *Synchronizer) SetMigrateConfig(cfg MigratorConfig, enableAlter bool) {
	s.MigrateCfg = cfg
	s.EnableAlter = enableAlter
}

func (s *Synchronizer) SyncTable(tableName string) (*SchemaSyncResult, error) {
	result := &SchemaSyncResult{TableName: tableName}

	srcExtractor := NewExtractor(s.SourceDB)
	srcSchema, err := srcExtractor.GetTableSchema(tableName)
	if err != nil {
		result.Success = false
		result.Error = err.Error()
		return result, err
	}

	tgtTables, err := s.TargetDB.GetTables(nil)
	if err != nil {
		result.Success = false
		result.Error = err.Error()
		return result, err
	}

	tableExists := false
	for _, t := range tgtTables {
		if t == tableName {
			tableExists = true
			break
		}
	}

	if !tableExists {
		if err := s.createTable(srcSchema); err != nil {
			result.Success = false
			result.Error = err.Error()
			return result, err
		}
		result.CreatedTable = true
		result.Success = true
		for _, idx := range srcSchema.Indexes {
			if !idx.IsPrimary {
				result.CreatedIndexes = append(result.CreatedIndexes, idx.Name)
			}
		}
		return result, nil
	}

	if !s.EnableAlter {
		result.Success = true
		return result, nil
	}

	tgtExtractor := NewExtractor(s.TargetDB)
	tgtSchema, err := tgtExtractor.GetTableSchema(tableName)
	if err != nil {
		result.Success = false
		result.Error = fmt.Sprintf("extract target schema failed: %v", err)
		return result, err
	}

	migrator := NewMigrator(s.SourceDB, s.TargetDB, s.MigrateCfg)
	migResult, err := migrator.MigrateTable(srcSchema, tgtSchema)
	if err != nil {
		result.Success = false
		result.Error = err.Error()
		if migResult != nil {
			result.ExecutedSQLs = migResult.ExecutedSQLs
		}
		return result, err
	}

	result.Success = migResult.Success
	result.AlteredTable = migResult.Changed
	result.BackupPath = migResult.BackupPath
	result.AddedColumns = migResult.AddedColumns
	result.DroppedColumns = migResult.DroppedColumns
	result.AlteredColumns = migResult.AlteredColumns
	result.AddedIndexes = migResult.AddedIndexes
	result.DroppedIndexes = migResult.DroppedIndexes
	result.AlteredColumns = append(result.AlteredColumns, migResult.AlteredIndexes...)
	result.AddedForeignKeys = migResult.AddedFKs
	result.DroppedForeignKeys = migResult.DroppedFKs
	result.PKChanged = migResult.PKChanged
	result.ExecutedSQLs = migResult.ExecutedSQLs
	result.MigrateDuration = int64(migResult.Duration / time.Millisecond)

	return result, nil
}

func (s *Synchronizer) createTable(schema *TableSchema) error {
	ddl := s.generateCreateTableSQL(schema)
	_, err := s.TargetDB.DB.Exec(ddl)
	if err != nil {
		return fmt.Errorf("failed to create table %s: %w, DDL: %s", schema.TableName, err, ddl)
	}

	for _, idx := range schema.Indexes {
		if idx.IsPrimary {
			continue
		}
		idxSQL := s.generateIndexSQL(schema.TableName, idx)
		if _, err := s.TargetDB.DB.Exec(idxSQL); err != nil {
			fmt.Printf("Warning: failed to create index %s on %s: %v\n", idx.Name, schema.TableName, err)
		}
	}

	for _, fk := range schema.ForeignKeys {
		fkSQL := s.generateForeignKeySQL(schema.TableName, fk)
		if _, err := s.TargetDB.DB.Exec(fkSQL); err != nil {
			fmt.Printf("Warning: failed to create foreign key %s on %s: %v\n", fk.Name, schema.TableName, err)
		}
	}

	return nil
}

func (s *Synchronizer) generateCreateTableSQL(schema *TableSchema) string {
	var sb strings.Builder
	tgtType := s.TargetDB.Type

	quoter := getQuoter(tgtType)

	fmt.Fprintf(&sb, "CREATE TABLE %s%s%s (\n", quoter, schema.TableName, quoter)

	var colDefs []string
	var pkCols []string

	for _, col := range schema.Columns {
		colType := mapDataType(col.Type, s.SourceDB.Type, tgtType)
		def := fmt.Sprintf("  %s%s%s %s", quoter, col.Name, quoter, colType)

		if col.IsPrimaryKey {
			pkCols = append(pkCols, fmt.Sprintf("%s%s%s", quoter, col.Name, quoter))
		}

		if !col.Nullable {
			def += " NOT NULL"
		}

		if col.DefaultValue != "" && !col.IsPrimaryKey {
			if tgtType == "postgres" {
				def += fmt.Sprintf(" DEFAULT %s", s.fixDefaultValue(col.DefaultValue, s.SourceDB.Type))
			} else {
				def += fmt.Sprintf(" DEFAULT %s", col.DefaultValue)
			}
		}

		if col.Extra != "" && strings.Contains(strings.ToLower(col.Extra), "auto_increment") {
			if tgtType == "postgres" {
				if strings.Contains(strings.ToLower(colType), "bigint") {
					def = fmt.Sprintf("  %s%s%s BIGSERIAL", quoter, col.Name, quoter)
				} else {
					def = fmt.Sprintf("  %s%s%s SERIAL", quoter, col.Name, quoter)
				}
			} else if tgtType == "sqlite" {
				def += " PRIMARY KEY AUTOINCREMENT"
			} else if tgtType == "mysql" {
				def += " AUTO_INCREMENT"
			}
		}

		colDefs = append(colDefs, def)
	}

	sb.WriteString(strings.Join(colDefs, ",\n"))

	if len(pkCols) > 0 {
		fmt.Fprintf(&sb, ",\n  PRIMARY KEY (%s)", strings.Join(pkCols, ", "))
	}

	for _, idx := range schema.Indexes {
		if idx.IsPrimary {
			continue
		}
		if idx.IsUnique {
			quotedCols := make([]string, len(idx.Columns))
			for i, c := range idx.Columns {
				quotedCols[i] = fmt.Sprintf("%s%s%s", quoter, c, quoter)
			}
			fmt.Fprintf(&sb, ",\n  UNIQUE (%s)", strings.Join(quotedCols, ", "))
		}
	}

	sb.WriteString("\n)")

	if tgtType == "mysql" {
		sb.WriteString(" ENGINE=InnoDB DEFAULT CHARSET=utf8mb4")
	}

	sb.WriteString(";")
	return sb.String()
}

func (s *Synchronizer) generateIndexSQL(tableName string, idx Index) string {
	tgtType := s.TargetDB.Type
	quoter := getQuoter(tgtType)

	quotedCols := make([]string, len(idx.Columns))
	for i, c := range idx.Columns {
		quotedCols[i] = fmt.Sprintf("%s%s%s", quoter, c, quoter)
	}

	var sb strings.Builder
	sb.WriteString("CREATE ")
	if idx.IsUnique {
		sb.WriteString("UNIQUE ")
	}
	fmt.Fprintf(&sb, "INDEX %s%s%s ON %s%s%s (%s);",
		quoter, idx.Name, quoter,
		quoter, tableName, quoter,
		strings.Join(quotedCols, ", "))
	return sb.String()
}

func (s *Synchronizer) generateForeignKeySQL(tableName string, fk ForeignKey) string {
	tgtType := s.TargetDB.Type
	quoter := getQuoter(tgtType)

	quotedCols := make([]string, len(fk.Columns))
	for i, c := range fk.Columns {
		quotedCols[i] = fmt.Sprintf("%s%s%s", quoter, c, quoter)
	}

	quotedRefCols := make([]string, len(fk.RefColumns))
	for i, c := range fk.RefColumns {
		quotedRefCols[i] = fmt.Sprintf("%s%s%s", quoter, c, quoter)
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "ALTER TABLE %s%s%s ADD CONSTRAINT %s%s%s FOREIGN KEY (%s) REFERENCES %s%s%s (%s)",
		quoter, tableName, quoter,
		quoter, fk.Name, quoter,
		strings.Join(quotedCols, ", "),
		quoter, fk.RefTable, quoter,
		strings.Join(quotedRefCols, ", "))
	sb.WriteString(";")
	return sb.String()
}

func getQuoter(dbType string) string {
	switch dbType {
	case "mysql":
		return "`"
	case "postgres", "sqlite":
		return "\""
	default:
		return "\""
	}
}

func mapDataType(srcType, srcDB, tgtDB string) string {
	srcTypeLower := strings.ToLower(srcType)
	srcBaseType := strings.TrimSpace(strings.Split(srcTypeLower, "(")[0])

	size := ""
	if strings.Contains(srcTypeLower, "(") {
		start := strings.Index(srcTypeLower, "(")
		end := strings.LastIndex(srcTypeLower, ")")
		if end > start {
			size = srcTypeLower[start+1 : end]
		}
	}

	hasUnsigned := strings.Contains(srcTypeLower, "unsigned")

	if tgtDB == srcDB {
		return srcType
	}

	if tgtDB == "sqlite" {
		switch {
		case strings.Contains(srcBaseType, "int"):
			return "INTEGER"
		case strings.Contains(srcBaseType, "float") || strings.Contains(srcBaseType, "double") || strings.Contains(srcBaseType, "real"):
			return "REAL"
		case strings.Contains(srcBaseType, "blob") || strings.Contains(srcBaseType, "binary"):
			return "BLOB"
		case strings.Contains(srcBaseType, "bool"):
			return "INTEGER"
		case strings.Contains(srcBaseType, "date") || strings.Contains(srcBaseType, "time"):
			return "TEXT"
		default:
			return "TEXT"
		}
	}

	if srcDB == "sqlite" {
		switch {
		case strings.Contains(srcBaseType, "int"):
			if tgtDB == "postgres" {
				return "INTEGER"
			}
			return "INT"
		case strings.Contains(srcBaseType, "real") || strings.Contains(srcBaseType, "float") || strings.Contains(srcBaseType, "double"):
			if tgtDB == "postgres" {
				return "DOUBLE PRECISION"
			}
			return "DOUBLE"
		case strings.Contains(srcBaseType, "blob"):
			if tgtDB == "postgres" {
				return "BYTEA"
			}
			return "BLOB"
		default:
			if size != "" {
				if tgtDB == "postgres" {
					return fmt.Sprintf("VARCHAR(%s)", size)
				}
				return fmt.Sprintf("VARCHAR(%s)", size)
			}
			if tgtDB == "postgres" {
				return "TEXT"
			}
			return "TEXT"
		}
	}

	if srcDB == "mysql" && tgtDB == "postgres" {
		switch {
		case srcBaseType == "tinyint":
			if size == "1" {
				return "BOOLEAN"
			}
			return "SMALLINT"
		case srcBaseType == "smallint":
			return "SMALLINT"
		case srcBaseType == "mediumint":
			return "INTEGER"
		case srcBaseType == "int" || srcBaseType == "integer":
			return "INTEGER"
		case srcBaseType == "bigint":
			return "BIGINT"
		case srcBaseType == "float":
			return "REAL"
		case srcBaseType == "double":
			return "DOUBLE PRECISION"
		case srcBaseType == "decimal" || srcBaseType == "numeric":
			if size != "" {
				return fmt.Sprintf("DECIMAL(%s)", size)
			}
			return "DECIMAL(10,2)"
		case srcBaseType == "char":
			if size != "" {
				return fmt.Sprintf("CHAR(%s)", size)
			}
			return "CHAR(1)"
		case srcBaseType == "varchar":
			if size != "" {
				return fmt.Sprintf("VARCHAR(%s)", size)
			}
			return "VARCHAR(255)"
		case srcBaseType == "text" || srcBaseType == "tinytext" || srcBaseType == "mediumtext" || srcBaseType == "longtext":
			return "TEXT"
		case srcBaseType == "blob" || srcBaseType == "tinyblob" || srcBaseType == "mediumblob" || srcBaseType == "longblob" || srcBaseType == "binary" || srcBaseType == "varbinary":
			return "BYTEA"
		case srcBaseType == "date":
			return "DATE"
		case srcBaseType == "datetime" || srcBaseType == "timestamp":
			return "TIMESTAMP"
		case srcBaseType == "time":
			return "TIME"
		case srcBaseType == "year":
			return "INTEGER"
		case srcBaseType == "json":
			return "JSONB"
		case srcBaseType == "enum" || srcBaseType == "set":
			return "TEXT"
		case srcBaseType == "bool" || srcBaseType == "boolean":
			return "BOOLEAN"
		default:
			if hasUnsigned {
				return srcType
			}
			return srcType
		}
	}

	if srcDB == "postgres" && tgtDB == "mysql" {
		switch {
		case srcBaseType == "boolean" || srcBaseType == "bool":
			return "TINYINT(1)"
		case srcBaseType == "smallint":
			return "SMALLINT"
		case srcBaseType == "integer" || srcBaseType == "int":
			return "INT"
		case srcBaseType == "bigint":
			return "BIGINT"
		case srcBaseType == "numeric" || srcBaseType == "decimal":
			if size != "" {
				return fmt.Sprintf("DECIMAL(%s)", size)
			}
			return "DECIMAL(10,2)"
		case srcBaseType == "real":
			return "FLOAT"
		case srcBaseType == "double" || srcBaseType == "double precision":
			return "DOUBLE"
		case srcBaseType == "character" || srcBaseType == "char":
			if size != "" {
				return fmt.Sprintf("CHAR(%s)", size)
			}
			return "CHAR(1)"
		case srcBaseType == "character varying" || srcBaseType == "varchar":
			if size != "" {
				return fmt.Sprintf("VARCHAR(%s)", size)
			}
			return "VARCHAR(255)"
		case srcBaseType == "text":
			return "TEXT"
		case srcBaseType == "bytea":
			return "LONGBLOB"
		case srcBaseType == "date":
			return "DATE"
		case srcBaseType == "timestamp" || srcBaseType == "timestamp without time zone" || srcBaseType == "timestamp with time zone":
			return "DATETIME"
		case srcBaseType == "time" || srcBaseType == "time without time zone" || srcBaseType == "time with time zone":
			return "TIME"
		case srcBaseType == "json" || srcBaseType == "jsonb":
			return "JSON"
		case srcBaseType == "uuid":
			return "VARCHAR(36)"
		default:
			return srcType
		}
	}

	return srcType
}

func (s *Synchronizer) fixDefaultValue(val, srcDB string) string {
	return fixDefaultValueCommon(val)
}

// fixDefaultValueCommon 修复默认值的通用函数。
// Postgres 的 information_schema.columns.column_default 返回的是完整表达式
// （如 'active'::text、'{}'::jsonb、CURRENT_TIMESTAMP），需要原样使用；
// MySQL/SQLite 返回的是裸值（如 active、now()），需要根据类型补充引号。
func fixDefaultValueCommon(val string) string {
	val = strings.TrimSpace(val)
	if val == "" {
		return val
	}

	// Postgres 返回的默认值表达式特征：
	// 1. 类型转换 ::
	// 2. 已经是字面量形式（'xxx'、TRUE、FALSE、CURRENT_TIMESTAMP、NULL 等）
	if strings.Contains(val, "::") {
		return val
	}
	lower := strings.ToLower(val)
	switch lower {
	case "current_timestamp", "now()":
		return "CURRENT_TIMESTAMP"
	case "current_date":
		return "CURRENT_DATE"
	case "current_time":
		return "CURRENT_TIME"
	case "true":
		return "TRUE"
	case "false":
		return "FALSE"
	case "null":
		return "NULL"
	}

	// 已经是带引号的字面量，原样返回
	if strings.HasPrefix(val, "'") && strings.HasSuffix(val, "'") {
		return val
	}
	// 函数调用，原样返回
	if strings.Contains(lower, "(") {
		return val
	}
	// 纯数字或布尔，原样返回
	if lower == "true" || lower == "false" || lower == "null" {
		return lower
	}

	// 字母开头的裸字符串，加上单引号
	if strings.ContainsAny(lower, "abcdefghijklmnopqrstuvwxyz") {
		return fmt.Sprintf("'%s'", val)
	}
	return val
}
