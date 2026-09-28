package sync

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/dts/data-migration-tool/internal/database"
	"github.com/dts/data-migration-tool/internal/dump"
)

type DataSyncResult struct {
	TableName       string
	Success         bool
	Error           string
	TotalRows       int64
	SyncedRows      int64
	FailedRows      int64
	Duration        time.Duration
	BatchCount      int
	SkipAutoIncCols bool
}

type DataSynchronizer struct {
	SourceDB  *database.Database
	TargetDB  *database.Database
	BatchSize int
}

func NewDataSynchronizer(src, tgt *database.Database, batchSize int) *DataSynchronizer {
	if batchSize <= 0 {
		batchSize = 1000
	}
	return &DataSynchronizer{
		SourceDB:  src,
		TargetDB:  tgt,
		BatchSize: batchSize,
	}
}

func (ds *DataSynchronizer) SyncTable(tableName string, pkCols []string) (*DataSyncResult, error) {
	startTime := time.Now()
	result := &DataSyncResult{TableName: tableName}

	cols, colTypes, err := ds.getTableColumns(ds.SourceDB, tableName)
	if err != nil {
		result.Success = false
		result.Error = err.Error()
		return result, err
	}

	quoter := getQuoter(ds.SourceDB.Type)
	quotedCols := make([]string, len(cols))
	for i, c := range cols {
		quotedCols[i] = fmt.Sprintf("%s%s%s", quoter, c, quoter)
	}
	selectSQL := fmt.Sprintf("SELECT %s FROM %s%s%s", strings.Join(quotedCols, ", "), quoter, tableName, quoter)

	totalRows, err := ds.getRowCount(ds.SourceDB, tableName)
	if err == nil {
		result.TotalRows = totalRows
	}

	tx, err := ds.TargetDB.DB.Begin()
	if err != nil {
		result.Success = false
		result.Error = fmt.Sprintf("failed to begin transaction: %v", err)
		return result, err
	}
	defer func() {
		if !result.Success {
			tx.Rollback()
		}
	}()

	tgtQuoter := getQuoter(ds.TargetDB.Type)
	tgtQuotedCols := make([]string, len(cols))
	for i, c := range cols {
		tgtQuotedCols[i] = fmt.Sprintf("%s%s%s", tgtQuoter, c, tgtQuoter)
	}
	placeholders := make([]string, len(cols))
	for i := range cols {
		if ds.TargetDB.Type == "postgres" {
			placeholders[i] = fmt.Sprintf("$%d", i+1)
		} else {
			placeholders[i] = "?"
		}
	}

	insertSQL := fmt.Sprintf(
		"INSERT INTO %s%s%s (%s) VALUES (%s)",
		tgtQuoter, tableName, tgtQuoter,
		strings.Join(tgtQuotedCols, ", "),
		strings.Join(placeholders, ", "),
	)

	if ds.TargetDB.Type == "mysql" {
		updateClauses := make([]string, len(cols))
		for i, c := range tgtQuotedCols {
			updateClauses[i] = fmt.Sprintf("%s = VALUES(%s)", c, c)
		}
		insertSQL += fmt.Sprintf(" ON DUPLICATE KEY UPDATE %s", strings.Join(updateClauses, ", "))
	} else if ds.TargetDB.Type == "postgres" {
		if len(pkCols) > 0 {
			quotedPKs := make([]string, len(pkCols))
			for i, pk := range pkCols {
				quotedPKs[i] = fmt.Sprintf("%s%s%s", tgtQuoter, pk, tgtQuoter)
			}
			updateClauses := make([]string, 0, len(cols))
			for _, c := range tgtQuotedCols {
				isPK := false
				for _, pk := range quotedPKs {
					if c == pk {
						isPK = true
						break
					}
				}
				if !isPK {
					updateClauses = append(updateClauses, fmt.Sprintf("%s = EXCLUDED.%s", c, c))
				}
			}
			if len(updateClauses) > 0 {
				insertSQL += fmt.Sprintf(" ON CONFLICT (%s) DO UPDATE SET %s",
					strings.Join(quotedPKs, ", "),
					strings.Join(updateClauses, ", "))
			} else {
				insertSQL += fmt.Sprintf(" ON CONFLICT (%s) DO NOTHING", strings.Join(quotedPKs, ", "))
			}
		}
	} else if ds.TargetDB.Type == "sqlite" {
		insertSQL = strings.Replace(insertSQL, "INSERT INTO", "INSERT OR REPLACE INTO", 1)
	}

	rows, err := ds.SourceDB.DB.Query(selectSQL)
	if err != nil {
		result.Success = false
		result.Error = fmt.Sprintf("failed to query source: %v", err)
		return result, err
	}
	defer rows.Close()

	insertStmt, err := tx.Prepare(insertSQL)
	if err != nil {
		result.Success = false
		result.Error = fmt.Sprintf("failed to prepare insert: %v", err)
		return result, err
	}
	defer insertStmt.Close()

	batchRows := 0
	values := make([]interface{}, len(cols))
	valuePtrs := make([]interface{}, len(cols))
	for i := range values {
		valuePtrs[i] = &values[i]
	}

	for rows.Next() {
		if err := rows.Scan(valuePtrs...); err != nil {
			result.FailedRows++
			continue
		}

		convertedValues := make([]interface{}, len(cols))
		for i, v := range values {
			convertedValues[i] = convertValue(v, colTypes[i], ds.SourceDB.Type, ds.TargetDB.Type)
		}

		if _, err := insertStmt.Exec(convertedValues...); err != nil {
			result.FailedRows++
			if result.Error == "" {
				result.Error = fmt.Sprintf("insert error on row %d: %v", result.SyncedRows+result.FailedRows, err)
			}
			continue
		}

		result.SyncedRows++
		batchRows++

		if batchRows >= ds.BatchSize {
			if err := tx.Commit(); err != nil {
				result.Success = false
				result.Error = fmt.Sprintf("failed to commit batch: %v", err)
				return result, err
			}
			result.BatchCount++
			batchRows = 0

			tx, err = ds.TargetDB.DB.Begin()
			if err != nil {
				result.Success = false
				result.Error = fmt.Sprintf("failed to begin new transaction: %v", err)
				return result, err
			}

			insertStmt, err = tx.Prepare(insertSQL)
			if err != nil {
				result.Success = false
				result.Error = fmt.Sprintf("failed to prepare insert: %v", err)
				return result, err
			}
		}
	}

	if err := rows.Err(); err != nil {
		result.Success = false
		if result.Error == "" {
			result.Error = fmt.Sprintf("row iteration error: %v", err)
		}
		return result, err
	}

	if err := tx.Commit(); err != nil {
		result.Success = false
		result.Error = fmt.Sprintf("failed to commit final batch: %v", err)
		return result, err
	}
	result.BatchCount++

	result.Duration = time.Since(startTime)
	result.Success = true

	return result, nil
}

func (ds *DataSynchronizer) getTableColumns(db *database.Database, tableName string) ([]string, []string, error) {
	var cols []string
	var colTypes []string
	quoter := getQuoter(db.Type)

	switch db.Type {
	case "mysql":
		rows, err := db.DB.Query(`
			SELECT COLUMN_NAME, COLUMN_TYPE
			FROM INFORMATION_SCHEMA.COLUMNS
			WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = ?
			ORDER BY ORDINAL_POSITION
		`, tableName)
		if err != nil {
			return nil, nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var name, typ interface{}
			if err := rows.Scan(&name, &typ); err == nil {
				cols = append(cols, bytesOrString(name))
				colTypes = append(colTypes, bytesOrString(typ))
			}
		}
	case "postgres":
		rows, err := db.DB.Query(`
			SELECT column_name, data_type 
			FROM information_schema.columns 
			WHERE table_schema = 'public' AND table_name = $1
			ORDER BY ordinal_position
		`, tableName)
		if err != nil {
			return nil, nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var name, typ string
			if err := rows.Scan(&name, &typ); err == nil {
				cols = append(cols, name)
				colTypes = append(colTypes, typ)
			}
		}
	case "sqlite":
		rows, err := db.DB.Query(fmt.Sprintf("PRAGMA table_info(%s%s%s)", quoter, tableName, quoter))
		if err != nil {
			return nil, nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var cid, name, typ, notnull, dflt, pk interface{}
			if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err == nil {
				cols = append(cols, fmt.Sprintf("%v", name))
				colTypes = append(colTypes, fmt.Sprintf("%v", typ))
			}
		}
	}

	return cols, colTypes, nil
}

func (ds *DataSynchronizer) getRowCount(db *database.Database, tableName string) (int64, error) {
	quoter := getQuoter(db.Type)
	var count int64
	err := db.DB.QueryRow(fmt.Sprintf("SELECT COUNT(*) FROM %s%s%s", quoter, tableName, quoter)).Scan(&count)
	return count, err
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

func convertValue(val interface{}, colType string, srcDB, tgtDB string) interface{} {
	if val == nil {
		return nil
	}

	colTypeLower := strings.ToLower(colType)

	switch v := val.(type) {
	case []byte:
		if tgtDB == "postgres" && (strings.Contains(colTypeLower, "bytea") || strings.Contains(colTypeLower, "blob")) {
			return []byte(v)
		}
		if strings.Contains(colTypeLower, "json") {
			return string(v)
		}
		if strings.Contains(colTypeLower, "int") || strings.Contains(colTypeLower, "decimal") ||
			strings.Contains(colTypeLower, "numeric") || strings.Contains(colTypeLower, "float") ||
			strings.Contains(colTypeLower, "double") || strings.Contains(colTypeLower, "bool") {
			return string(v)
		}
		if strings.Contains(colTypeLower, "date") || strings.Contains(colTypeLower, "time") {
			return string(v)
		}
		return string(v)
	case time.Time:
		if strings.Contains(colTypeLower, "date") && !strings.Contains(colTypeLower, "time") {
			return v.Format("2006-01-02")
		}
		return v
	case sql.RawBytes:
		return string(v)
	case sql.NullString:
		if !v.Valid {
			return nil
		}
		return v.String
	case sql.NullInt64:
		if !v.Valid {
			return nil
		}
		return v.Int64
	case sql.NullInt32:
		if !v.Valid {
			return nil
		}
		return v.Int32
	case sql.NullFloat64:
		if !v.Valid {
			return nil
		}
		return v.Float64
	case sql.NullBool:
		if !v.Valid {
			return nil
		}
		if tgtDB == "mysql" {
			if v.Bool {
				return int64(1)
			}
			return int64(0)
		}
		return v.Bool
	case sql.NullTime:
		if !v.Valid {
			return nil
		}
		if strings.Contains(colTypeLower, "date") && !strings.Contains(colTypeLower, "time") {
			return v.Time.Format("2006-01-02")
		}
		return v.Time
	}

	return val
}

func bytesOrString(v interface{}) string {
	if v == nil {
		return ""
	}
	switch val := v.(type) {
	case []byte:
		return string(val)
	case string:
		return val
	default:
		return fmt.Sprintf("%v", v)
	}
}

type DumpSyncResult struct {
	DumpResult   *dump.DumpResult
	ImportResult *dump.ImportResult
}

func (ds *DataSynchronizer) SyncTableViaDump(tableName string, pkCols []string, taskSQLDir string) (*DataSyncResult, *DumpSyncResult, error) {
	startTime := time.Now()
	result := &DataSyncResult{TableName: tableName}
	dsResult := &DumpSyncResult{}

	outPrefix := filepath.Join(taskSQLDir, tableName)

	srcDumper := dump.NewDumpImporter(ds.SourceDB.Type)
	if ds.BatchSize > 0 {
		srcDumper.ChunkSize = ds.BatchSize
	}
	dumpResult, err := srcDumper.DumpTableWithPK(ds.SourceDB, tableName, outPrefix, pkCols)
	if err != nil {
		result.Success = false
		result.Error = fmt.Sprintf("dump failed: %v", err)
		return result, dsResult, err
	}
	dsResult.DumpResult = dumpResult
	result.TotalRows = dumpResult.TotalRows

	if len(dumpResult.Files) == 0 {
		result.Success = true
		result.SyncedRows = 0
		result.Duration = time.Since(startTime)
		return result, dsResult, nil
	}

	tgtImporter := dump.NewDumpImporter(ds.TargetDB.Type)
	importResult, err := tgtImporter.ImportFiles(ds.TargetDB, dumpResult.Files, pkCols)
	if err != nil {
		result.Success = false
		result.Error = fmt.Sprintf("import failed: %v", err)
		result.FailedRows = importResult.TotalRows
		return result, dsResult, err
	}
	dsResult.ImportResult = importResult
	result.SyncedRows = importResult.Inserted
	result.FailedRows = importResult.Skipped
	result.BatchCount = importResult.FileCount

	result.Success = true
	result.Duration = time.Since(startTime)
	return result, dsResult, nil
}
