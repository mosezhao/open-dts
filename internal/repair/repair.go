package repair

import (
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/dts/data-migration-tool/internal/database"
	"github.com/dts/data-migration-tool/internal/verify"
)

type RepairResult struct {
	TableName        string
	Success          bool
	Error            string
	InsertedRows     int
	UpdatedRows      int
	DeletedRows      int
	FailedOperations int
	Duration         time.Duration
}

type Repairer struct {
	SourceDB *database.Database
	TargetDB *database.Database
}

func NewRepairer(src, tgt *database.Database) *Repairer {
	return &Repairer{
		SourceDB: src,
		TargetDB: tgt,
	}
}

func (r *Repairer) RepairTable(tableName string, vResult *verify.VerifyResult, pkCols []string) (*RepairResult, error) {
	startTime := time.Now()
	result := &RepairResult{TableName: tableName}

	if len(pkCols) == 0 {
		pkCols = r.findPrimaryKey(r.TargetDB, tableName)
	}

	tx, err := r.TargetDB.DB.Begin()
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

	for _, missingRow := range vResult.MissingRows {
		if err := r.insertRow(tx, tableName, missingRow); err != nil {
			result.FailedOperations++
			if result.Error == "" {
				result.Error = fmt.Sprintf("insert error: %v", err)
			}
			continue
		}
		result.InsertedRows++
	}

	for _, diff := range vResult.InconsistentRows {
		if err := r.updateRow(tx, tableName, diff.SourceRow, pkCols); err != nil {
			result.FailedOperations++
			if result.Error == "" {
				result.Error = fmt.Sprintf("update error: %v", err)
			}
			continue
		}
		result.UpdatedRows++
	}

	for _, extraRow := range vResult.ExtraRows {
		if err := r.deleteRow(tx, tableName, extraRow, pkCols); err != nil {
			result.FailedOperations++
			if result.Error == "" {
				result.Error = fmt.Sprintf("delete error: %v", err)
			}
			continue
		}
		result.DeletedRows++
	}

	if err := tx.Commit(); err != nil {
		result.Success = false
		if result.Error == "" {
			result.Error = fmt.Sprintf("failed to commit: %v", err)
		}
		return result, err
	}

	result.Duration = time.Since(startTime)
	result.Success = result.FailedOperations == 0
	return result, nil
}

func (r *Repairer) insertRow(tx *sql.Tx, tableName string, row map[string]interface{}) error {
	cols := make([]string, 0, len(row))
	vals := make([]interface{}, 0, len(row))
	for col, val := range row {
		cols = append(cols, col)
		vals = append(vals, val)
	}

	tgtQuoter := getQuoter(r.TargetDB.Type)
	quotedCols := make([]string, len(cols))
	for i, c := range cols {
		quotedCols[i] = fmt.Sprintf("%s%s%s", tgtQuoter, c, tgtQuoter)
	}

	placeholders := make([]string, len(cols))
	for i := range cols {
		if r.TargetDB.Type == "postgres" {
			placeholders[i] = fmt.Sprintf("$%d", i+1)
		} else {
			placeholders[i] = "?"
		}
	}

	sqlStr := fmt.Sprintf(
		"INSERT INTO %s%s%s (%s) VALUES (%s)",
		tgtQuoter, tableName, tgtQuoter,
		strings.Join(quotedCols, ", "),
		strings.Join(placeholders, ", "),
	)

	if r.TargetDB.Type == "sqlite" {
		sqlStr = strings.Replace(sqlStr, "INSERT INTO", "INSERT OR REPLACE INTO", 1)
	}

	_, err := tx.Exec(sqlStr, vals...)
	return err
}

func (r *Repairer) updateRow(tx *sql.Tx, tableName string, row map[string]interface{}, pkCols []string) error {
	if len(pkCols) == 0 {
		return fmt.Errorf("cannot update without primary key")
	}

	tgtQuoter := getQuoter(r.TargetDB.Type)

	pkSet := make(map[string]bool)
	for _, pk := range pkCols {
		pkSet[pk] = true
	}

	var updateCols []string
	var updateVals []interface{}
	for col, val := range row {
		if pkSet[col] {
			continue
		}
		updateCols = append(updateCols, fmt.Sprintf("%s%s%s = %s",
			tgtQuoter, col, tgtQuoter,
			getPlaceholder(r.TargetDB.Type, len(updateVals)+1)))
		updateVals = append(updateVals, val)
	}

	if len(updateCols) == 0 {
		return nil
	}

	var whereClauses []string
	var whereVals []interface{}
	for _, pk := range pkCols {
		val, ok := row[pk]
		if !ok {
			return fmt.Errorf("missing primary key column: %s", pk)
		}
		whereClauses = append(whereClauses, fmt.Sprintf("%s%s%s = %s",
			tgtQuoter, pk, tgtQuoter,
			getPlaceholder(r.TargetDB.Type, len(updateVals)+len(whereVals)+1)))
		whereVals = append(whereVals, val)
	}

	allVals := append(updateVals, whereVals...)
	sqlStr := fmt.Sprintf(
		"UPDATE %s%s%s SET %s WHERE %s",
		tgtQuoter, tableName, tgtQuoter,
		strings.Join(updateCols, ", "),
		strings.Join(whereClauses, " AND "),
	)

	_, err := tx.Exec(sqlStr, allVals...)
	return err
}

func (r *Repairer) deleteRow(tx *sql.Tx, tableName string, row map[string]interface{}, pkCols []string) error {
	tgtQuoter := getQuoter(r.TargetDB.Type)

	var whereClauses []string
	var whereVals []interface{}

	if len(pkCols) > 0 {
		for _, pk := range pkCols {
			val, ok := row[pk]
			if !ok {
				continue
			}
			whereClauses = append(whereClauses, fmt.Sprintf("%s%s%s = %s",
				tgtQuoter, pk, tgtQuoter,
				getPlaceholder(r.TargetDB.Type, len(whereVals)+1)))
			whereVals = append(whereVals, val)
		}
	}

	if len(whereClauses) == 0 {
		for col, val := range row {
			if val == nil {
				continue
			}
			whereClauses = append(whereClauses, fmt.Sprintf("%s%s%s = %s",
				tgtQuoter, col, tgtQuoter,
				getPlaceholder(r.TargetDB.Type, len(whereVals)+1)))
			whereVals = append(whereVals, val)
			if len(whereClauses) >= 5 {
				break
			}
		}
	}

	if len(whereClauses) == 0 {
		return fmt.Errorf("cannot determine where clause for delete")
	}

	sqlStr := fmt.Sprintf(
		"DELETE FROM %s%s%s WHERE %s",
		tgtQuoter, tableName, tgtQuoter,
		strings.Join(whereClauses, " AND "),
	)

	_, err := tx.Exec(sqlStr, whereVals...)
	return err
}

func getPlaceholder(dbType string, n int) string {
	if dbType == "postgres" {
		return fmt.Sprintf("$%d", n)
	}
	return "?"
}

func (r *Repairer) findPrimaryKey(db *database.Database, tableName string) []string {
	var pks []string
	quoter := getQuoter(db.Type)

	switch db.Type {
	case "mysql":
		rows, err := db.DB.Query(`
			SELECT COLUMN_NAME
			FROM INFORMATION_SCHEMA.KEY_COLUMN_USAGE
			WHERE TABLE_SCHEMA = DATABASE() 
			  AND TABLE_NAME = ? 
			  AND CONSTRAINT_NAME = 'PRIMARY'
			ORDER BY ORDINAL_POSITION
		`, tableName)
		if err != nil {
			return pks
		}
		defer rows.Close()
		for rows.Next() {
			var colName interface{}
			if err := rows.Scan(&colName); err == nil {
				pks = append(pks, bytesOrStringR(colName))
			}
		}
	case "postgres":
		rows, err := db.DB.Query(`
			SELECT kcu.column_name
			FROM information_schema.table_constraints tc
			JOIN information_schema.key_column_usage kcu
				ON tc.constraint_name = kcu.constraint_name
				AND tc.table_schema = kcu.table_schema
			WHERE tc.table_schema = 'public' 
				AND tc.table_name = $1 
				AND tc.constraint_type = 'PRIMARY KEY'
			ORDER BY kcu.ordinal_position
		`, tableName)
		if err != nil {
			return pks
		}
		defer rows.Close()
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err == nil {
				pks = append(pks, name)
			}
		}
	case "sqlite":
		rows, err := db.DB.Query(fmt.Sprintf("PRAGMA table_info(%s%s%s)", quoter, tableName, quoter))
		if err != nil {
			return pks
		}
		defer rows.Close()
		for rows.Next() {
			var cid, name, typ, notnull, dflt, pk interface{}
			if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err == nil {
				if fmt.Sprintf("%v", pk) != "0" {
					pks = append(pks, fmt.Sprintf("%v", name))
				}
			}
		}
	}

	return pks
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

func bytesOrStringR(v interface{}) string {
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
