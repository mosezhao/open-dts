package dump

import (
	"bufio"
	"bytes"
	"database/sql"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/mosezhao/open-dts/internal/database"
)

const (
	DefaultChunkSize = 5000
	InsertBatchSize  = 1000
)

type DumpResult struct {
	TotalRows   int64
	FileCount   int
	ChunkCount  int
	Files       []string
	ChunkSizes  []int
	TableSchema string
	ChunkInfo   []ChunkInfo
}

type ChunkInfo struct {
	ChunkNo  int
	Rows     int
	File     string
	RangeMin string
	RangeMax string
	Duration time.Duration
}

type ImportResult struct {
	TotalRows  int64
	Inserted   int64
	Updated    int64
	Skipped    int64
	FileCount  int
	ChunkStats []ChunkImportStat
}

type ChunkImportStat struct {
	File     string
	ChunkNo  int
	Inserted int64
	Duration time.Duration
}

type DumpImporter struct {
	DBType    string
	ChunkSize int
}

func NewDumpImporter(dbType string) *DumpImporter {
	return &DumpImporter{
		DBType:    dbType,
		ChunkSize: DefaultChunkSize,
	}
}

func (d *DumpImporter) DumpTable(db *database.Database, tableName string, outPathPrefix string) (*DumpResult, error) {
	return d.DumpTableWithPK(db, tableName, outPathPrefix, nil)
}

func (d *DumpImporter) DumpTableWithPK(db *database.Database, tableName string, outPathPrefix string, pkCols []string) (*DumpResult, error) {
	startTime := time.Now()
	result := &DumpResult{}
	_ = startTime

	if d.ChunkSize <= 0 {
		d.ChunkSize = DefaultChunkSize
	}

	cols, colTypes, err := getTableColumnsInfo(db, tableName)
	if err != nil {
		return nil, fmt.Errorf("failed to get columns for %s: %w", tableName, err)
	}

	quoter := getQuoter(db.Type)
	quotedCols := make([]string, len(cols))
	for i, c := range cols {
		quotedCols[i] = fmt.Sprintf("%s%s%s", quoter, c, quoter)
	}
	colList := strings.Join(quotedCols, ", ")
	insertPrefix := fmt.Sprintf("INSERT INTO %s%s%s (%s) VALUES ", quoter, tableName, quoter, colList)

	var count int64
	countSQL := fmt.Sprintf("SELECT COUNT(*) FROM %s%s%s", quoter, tableName, quoter)
	_ = db.DB.QueryRow(countSQL).Scan(&count)

	scanDest := make([]interface{}, len(cols))
	scanPtrs := make([]interface{}, len(cols))
	for i := range scanDest {
		scanPtrs[i] = &scanDest[i]
	}

	useCursor := len(pkCols) > 0
	pkIdx := -1
	if useCursor {
		for i, c := range cols {
			if c == pkCols[0] {
				pkIdx = i
				break
			}
		}
		if pkIdx < 0 {
			useCursor = false
		}
	}

	orderClause := ""
	if useCursor {
		pkQuoted := fmt.Sprintf("%s%s%s", quoter, pkCols[0], quoter)
		orderClause = " ORDER BY " + pkQuoted
	} else {
		orderClause = " ORDER BY " + quotedCols[0]
	}

	baseSelectNoOrder := fmt.Sprintf("SELECT %s FROM %s%s%s", colList, quoter, tableName, quoter)
	baseSelect := baseSelectNoOrder + orderClause

	formatChunkFile := func(chunkNo int) string {
		return fmt.Sprintf("%s_chunk_%06d.sql", outPathPrefix, chunkNo)
	}

	var lastPKVal interface{}
	lastPKVal = nil

	chunkNo := 0
	var totalRows int64

	for {
		chunkStart := time.Now()
		chunkNo++
		filePath := formatChunkFile(chunkNo)

		var chunkRows *sql.Rows
		var qerr error

		if useCursor && chunkNo > 1 && lastPKVal != nil {
			pkQuoted := fmt.Sprintf("%s%s%s", quoter, pkCols[0], quoter)
			var fullSQL string
			var qargs []interface{}
			switch db.Type {
			case "postgres":
				fullSQL = fmt.Sprintf("%s WHERE %s > $1%s LIMIT $2",
					baseSelectNoOrder, pkQuoted, orderClause)
				qargs = []interface{}{lastPKVal, d.ChunkSize}
			default:
				fullSQL = fmt.Sprintf("%s WHERE %s > ?%s LIMIT ?",
					baseSelectNoOrder, pkQuoted, orderClause)
				qargs = []interface{}{lastPKVal, d.ChunkSize}
			}
			chunkRows, qerr = db.DB.Query(fullSQL, qargs...)
		} else {
			var fullSQL string
			if db.Type == "postgres" {
				fullSQL = fmt.Sprintf("%s LIMIT $1 OFFSET $2", baseSelect)
				chunkRows, qerr = db.DB.Query(fullSQL, d.ChunkSize, (chunkNo-1)*d.ChunkSize)
			} else {
				fullSQL = fmt.Sprintf("%s LIMIT ? OFFSET ?", baseSelect)
				chunkRows, qerr = db.DB.Query(fullSQL, d.ChunkSize, (chunkNo-1)*d.ChunkSize)
			}
		}
		if qerr != nil {
			return nil, fmt.Errorf("chunk %d query failed: %w", chunkNo, qerr)
		}

		var valuesBuf bytes.Buffer
		valuesBuf.Grow(64 * 1024)
		var insertsBuffer []string
		currentValuesInStmt := 0
		chunkRowCount := 0
		var chunkRangeMin, chunkRangeMax string

		writeInsertBatch := func() {
			if valuesBuf.Len() == 0 {
				return
			}
			var sb strings.Builder
			sb.Grow(len(insertPrefix) + valuesBuf.Len() + 4)
			sb.WriteString(insertPrefix)
			sb.Write(valuesBuf.Bytes())
			sb.WriteString(";\n")
			insertsBuffer = append(insertsBuffer, sb.String())
			valuesBuf.Reset()
			currentValuesInStmt = 0
		}

		for chunkRows.Next() {
			if err := chunkRows.Scan(scanPtrs...); err != nil {
				chunkRows.Close()
				return nil, fmt.Errorf("chunk %d scan failed: %w", chunkNo, err)
			}

			if chunkRowCount == 0 {
				if pkIdx >= 0 {
					chunkRangeMin = formatForRange(scanDest[pkIdx])
				}
			}
			chunkRangeMax = ""
			if pkIdx >= 0 {
				chunkRangeMax = formatForRange(scanDest[pkIdx])
				lastPKVal = convertToPKType(scanDest[pkIdx])
			}

			valuesParts := make([]string, len(cols))
			for i, v := range scanDest {
				valuesParts[i] = formatLiteral(v, colTypes[i], db.Type)
			}
			tuple := "(" + strings.Join(valuesParts, ", ") + ")"

			if currentValuesInStmt >= InsertBatchSize {
				writeInsertBatch()
			}
			if currentValuesInStmt > 0 {
				valuesBuf.WriteString(", ")
			}
			valuesBuf.WriteString(tuple)
			currentValuesInStmt++
			chunkRowCount++
		}
		rowsErr := chunkRows.Err()
		chunkRows.Close()
		if rowsErr != nil {
			return nil, fmt.Errorf("chunk %d rows err: %w", chunkNo, rowsErr)
		}

		if valuesBuf.Len() > 0 {
			writeInsertBatch()
		}

		if chunkRowCount == 0 {
			chunkNo--
			break
		}

		if err := writeChunkFile(filePath, insertsBuffer, db.Type); err != nil {
			return nil, fmt.Errorf("write chunk file %s: %w", filePath, err)
		}

		result.Files = append(result.Files, filePath)
		result.ChunkSizes = append(result.ChunkSizes, chunkRowCount)
		result.ChunkInfo = append(result.ChunkInfo, ChunkInfo{
			ChunkNo:  chunkNo,
			Rows:     chunkRowCount,
			File:     filePath,
			RangeMin: chunkRangeMin,
			RangeMax: chunkRangeMax,
			Duration: time.Since(chunkStart),
		})
		totalRows += int64(chunkRowCount)

		if chunkRowCount < d.ChunkSize {
			break
		}
		if chunkNo*d.ChunkSize > 1e9 {
			break
		}
	}

	result.TotalRows = totalRows
	result.ChunkCount = chunkNo
	result.FileCount = chunkNo

	return result, nil
}

func writeChunkFile(filePath string, insertStmts []string, dbType string) error {
	f, err := os.Create(filePath)
	if err != nil {
		return fmt.Errorf("create file: %w", err)
	}
	defer f.Close()

	bw := bufio.NewWriterSize(f, 4*1024*1024)
	if dbType == "mysql" {
		if _, err := bw.WriteString("SET FOREIGN_KEY_CHECKS=0;\n"); err != nil {
			return err
		}
	}
	if _, err := bw.WriteString("BEGIN;\n"); err != nil {
		return err
	}
	for _, stmt := range insertStmts {
		if _, err := bw.WriteString(stmt); err != nil {
			return err
		}
	}
	if _, err := bw.WriteString("COMMIT;\n"); err != nil {
		return err
	}
	if dbType == "mysql" {
		if _, err := bw.WriteString("SET FOREIGN_KEY_CHECKS=1;\n"); err != nil {
			return err
		}
	}
	return bw.Flush()
}

func formatForRange(v interface{}) string {
	if v == nil {
		return "NULL"
	}
	switch val := v.(type) {
	case []byte:
		return string(val)
	case string:
		return val
	case time.Time:
		return val.Format("2006-01-02 15:04:05.999999")
	case sql.NullTime:
		if val.Valid {
			return val.Time.Format("2006-01-02 15:04:05.999999")
		}
		return ""
	case sql.NullString:
		if val.Valid {
			return val.String
		}
		return ""
	case sql.NullInt64:
		if val.Valid {
			return strconv.FormatInt(val.Int64, 10)
		}
		return ""
	case sql.NullInt32:
		if val.Valid {
			return strconv.FormatInt(int64(val.Int32), 10)
		}
		return ""
	case int, int32, int64:
		return fmt.Sprintf("%v", val)
	case float32, float64:
		return fmt.Sprintf("%v", val)
	case sql.RawBytes:
		return string(val)
	default:
		return fmt.Sprintf("%v", v)
	}
}

func convertToPKType(v interface{}) interface{} {
	if v == nil {
		return nil
	}
	switch val := v.(type) {
	case []byte:
		s := string(val)
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			return n
		}
		return s
	case sql.NullString:
		if !val.Valid {
			return nil
		}
		if n, err := strconv.ParseInt(val.String, 10, 64); err == nil {
			return n
		}
		return val.String
	case sql.NullInt64:
		if !val.Valid {
			return nil
		}
		return val.Int64
	case sql.NullInt32:
		if !val.Valid {
			return nil
		}
		return int64(val.Int32)
	case sql.NullFloat64:
		if !val.Valid {
			return nil
		}
		return val.Float64
	case sql.NullTime:
		if !val.Valid {
			return nil
		}
		return val.Time
	default:
		return v
	}
}

func getPlaceholder(dbType string, n int) string {
	switch dbType {
	case "postgres":
		return "$" + strconv.Itoa(n)
	default:
		return "?"
	}
}

func formatLiteral(v interface{}, colType, srcDBType string) string {
	if v == nil {
		return "NULL"
	}
	escape := escapeStringLiteral
	if srcDBType == "postgres" {
		escape = escapeStringLiteralPostgres
	}
	switch val := v.(type) {
	case []byte:
		return escape(string(val))
	case string:
		return escape(val)
	case time.Time:
		if val.IsZero() {
			return "NULL"
		}
		return escapeStringLiteral(val.Format("2006-01-02 15:04:05.999999"))
	case sql.NullString:
		if !val.Valid {
			return "NULL"
		}
		return escapeStringLiteral(val.String)
	case sql.NullInt64:
		if !val.Valid {
			return "NULL"
		}
		return strconv.FormatInt(val.Int64, 10)
	case sql.NullInt32:
		if !val.Valid {
			return "NULL"
		}
		return strconv.FormatInt(int64(val.Int32), 10)
	case sql.NullFloat64:
		if !val.Valid {
			return "NULL"
		}
		return strconv.FormatFloat(val.Float64, 'f', -1, 64)
	case sql.NullBool:
		if !val.Valid {
			return "NULL"
		}
		if srcDBType == "mysql" {
			if val.Bool {
				return "1"
			}
			return "0"
		}
		if val.Bool {
			return "TRUE"
		}
		return "FALSE"
	case sql.NullTime:
		if !val.Valid {
			return "NULL"
		}
		if val.Time.IsZero() {
			return "NULL"
		}
		return escapeStringLiteral(val.Time.Format("2006-01-02 15:04:05.999999"))
	case int:
		return strconv.Itoa(val)
	case int32:
		return strconv.FormatInt(int64(val), 10)
	case int64:
		return strconv.FormatInt(val, 10)
	case float32:
		return strconv.FormatFloat(float64(val), 'f', -1, 32)
	case float64:
		return strconv.FormatFloat(val, 'f', -1, 64)
	case bool:
		if srcDBType == "mysql" {
			if val {
				return "1"
			}
			return "0"
		}
		if val {
			return "TRUE"
		}
		return "FALSE"
	case sql.RawBytes:
		return escapeStringLiteral(string(val))
	default:
		return escapeStringLiteral(fmt.Sprintf("%v", v))
	}
}

func escapeStringLiteral(s string) string {
	if len(s) == 0 {
		return "''"
	}
	var b strings.Builder
	b.Grow(len(s) + 8)
	b.WriteByte('\'')
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case '\'':
			b.WriteString("''")
		case '\\':
			b.WriteString("\\\\")
		case '\x00':
			b.WriteString("\\0")
		case '\n':
			b.WriteString("\\n")
		case '\r':
			b.WriteString("\\r")
		case '\x1a':
			b.WriteString("\\Z")
		default:
			b.WriteByte(c)
		}
	}
	b.WriteByte('\'')
	return b.String()
}

// escapeStringLiteralPostgres 专为 Postgres 设计的字符串字面量转义。
// Postgres 标准字符串里 \ 不是转义符，只有 ' 需要转成 ''；
// 换行符/反斜杠等可以直接嵌入。
func escapeStringLiteralPostgres(s string) string {
	if len(s) == 0 {
		return "''"
	}
	var b strings.Builder
	b.Grow(len(s) + 8)
	b.WriteByte('\'')
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\'' {
			b.WriteString("''")
		} else if c != 0 {
			b.WriteByte(c)
		}
	}
	b.WriteByte('\'')
	return b.String()
}

func (d *DumpImporter) ImportFiles(db *database.Database, files []string, pkCols []string) (*ImportResult, error) {
	result := &ImportResult{
		FileCount:  len(files),
		ChunkStats: make([]ChunkImportStat, 0, len(files)),
	}

	for idx, file := range files {
		start := time.Now()
		count, err := d.importSingleChunkFile(db, file, pkCols)
		stat := ChunkImportStat{
			File:     file,
			ChunkNo:  idx + 1,
			Inserted: count,
			Duration: time.Since(start),
		}
		result.ChunkStats = append(result.ChunkStats, stat)
		if err != nil {
			return result, fmt.Errorf("failed to import chunk file %s: %w", file, err)
		}
		result.TotalRows += count
		result.Inserted += count
	}
	return result, nil
}

func (d *DumpImporter) importSingleChunkFile(db *database.Database, filePath string, pkCols []string) (int64, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return 0, fmt.Errorf("open file: %w", err)
	}
	defer f.Close()

	data, err := io.ReadAll(f)
	if err != nil {
		return 0, fmt.Errorf("read file: %w", err)
	}

	stmts := splitSQLStatements(data)
	var totalInserted int64
	inTx := false
	var tx *sql.Tx

	commitIfTx := func() error {
		if inTx && tx != nil {
			if err := tx.Commit(); err != nil {
				return fmt.Errorf("commit chunk: %w", err)
			}
			inTx = false
			tx = nil
		}
		return nil
	}
	rollbackIfTx := func() {
		if inTx && tx != nil {
			_ = tx.Rollback()
			inTx = false
			tx = nil
		}
	}
	defer rollbackIfTx()

	for _, rawStmt := range stmts {
		stmt := strings.TrimSpace(rawStmt)
		if stmt == "" {
			continue
		}
		upper := strings.ToUpper(stmt)
		if strings.HasPrefix(upper, "SET") ||
			strings.HasPrefix(upper, "SHOW") ||
			strings.HasPrefix(upper, "--") ||
			strings.HasPrefix(upper, "/*") {
			_, err := db.DB.Exec(stmt)
			if err != nil {
				return totalInserted, fmt.Errorf("exec statement: %w\nSQL: %.300s", err, stmt)
			}
			continue
		}
		if strings.HasPrefix(upper, "BEGIN") || strings.HasPrefix(upper, "START TRANSACTION") {
			if inTx {
				continue
			}
			tx, err = db.DB.Begin()
			if err != nil {
				return totalInserted, fmt.Errorf("begin chunk tx: %w", err)
			}
			inTx = true
			continue
		}
		if strings.HasPrefix(upper, "COMMIT") {
			if err := commitIfTx(); err != nil {
				return totalInserted, err
			}
			continue
		}
		if strings.HasPrefix(upper, "ROLLBACK") {
			rollbackIfTx()
			continue
		}

		if strings.HasPrefix(upper, "INSERT") {
			n, _ := countInsertedRows(stmt)
			upsertStmt := convertInsertToUpsert(stmt, db.Type, pkCols)
			if inTx && tx != nil {
				if _, err := tx.Exec(upsertStmt); err != nil {
					return totalInserted, fmt.Errorf("insert in chunk: %w\nSQL: %.300s", err, upsertStmt)
				}
			} else {
				if _, err := db.DB.Exec(upsertStmt); err != nil {
					return totalInserted, fmt.Errorf("insert standalone: %w\nSQL: %.300s", err, upsertStmt)
				}
			}
			totalInserted += n
			continue
		}

		if inTx && tx != nil {
			if _, err := tx.Exec(stmt); err != nil {
				return totalInserted, fmt.Errorf("exec statement in tx: %w\nSQL: %.300s", err, stmt)
			}
		} else {
			if _, err := db.DB.Exec(stmt); err != nil {
				return totalInserted, fmt.Errorf("exec statement: %w\nSQL: %.300s", err, stmt)
			}
		}
	}

	if err := commitIfTx(); err != nil {
		return totalInserted, err
	}
	return totalInserted, nil
}

func splitSQLStatements(data []byte) []string {
	var result []string
	var cur bytes.Buffer
	inSingle := false
	inDouble := false
	inBacktick := false
	escape := false
	inLineComment := false
	inBlockComment := false

	flush := func() {
		s := strings.TrimRight(cur.String(), " \t\n\r")
		s = strings.TrimRight(s, ";")
		s = strings.TrimSpace(s)
		if s != "" {
			result = append(result, s)
		}
		cur.Reset()
	}

	for i := 0; i < len(data); i++ {
		c := data[i]

		if inLineComment {
			cur.WriteByte(c)
			if c == '\n' {
				inLineComment = false
			}
			continue
		}
		if inBlockComment {
			cur.WriteByte(c)
			if c == '/' && i > 0 && data[i-1] == '*' {
				inBlockComment = false
			}
			continue
		}

		if !inSingle && !inDouble && !inBacktick {
			if c == '-' && i+1 < len(data) && data[i+1] == '-' {
				inLineComment = true
				cur.WriteByte(c)
				continue
			}
			if c == '/' && i+1 < len(data) && data[i+1] == '*' {
				inBlockComment = true
				cur.WriteByte(c)
				continue
			}
		}

		if escape {
			cur.WriteByte(c)
			escape = false
			continue
		}
		if c == '\\' && !inDouble {
			cur.WriteByte(c)
			escape = true
			continue
		}

		switch c {
		case '\'':
			if !inDouble && !inBacktick {
				if inSingle {
					if i+1 < len(data) && data[i+1] == '\'' {
						cur.WriteByte(c)
						cur.WriteByte(c)
						i++
						continue
					}
					inSingle = false
				} else {
					inSingle = true
				}
			}
			cur.WriteByte(c)
		case '"':
			if !inSingle && !inBacktick {
				inDouble = !inDouble
			}
			cur.WriteByte(c)
		case '`':
			if !inSingle && !inDouble {
				inBacktick = !inBacktick
			}
			cur.WriteByte(c)
		case ';':
			if !inSingle && !inDouble && !inBacktick {
				cur.WriteByte(c)
				flush()
			} else {
				cur.WriteByte(c)
			}
		default:
			cur.WriteByte(c)
		}
	}
	flush()
	return result
}

func countInsertedRows(stmt string) (int64, error) {
	var count int64
	inQuote := false
	quoteChar := byte(0)
	escape := false
	for i := 0; i < len(stmt); i++ {
		c := stmt[i]
		if escape {
			escape = false
			continue
		}
		if c == '\\' {
			escape = true
			continue
		}
		if inQuote {
			if c == quoteChar {
				if i+1 < len(stmt) && stmt[i+1] == quoteChar {
					i++
					continue
				}
				inQuote = false
				quoteChar = 0
			}
			continue
		}
		switch c {
		case '\'', '"', '`':
			inQuote = true
			quoteChar = c
		case '(':
			count++
			depth := 1
			i++
			for i < len(stmt) && depth > 0 {
				cc := stmt[i]
				if escape {
					escape = false
					i++
					continue
				}
				if cc == '\\' {
					escape = true
					i++
					continue
				}
				if inQuote {
					if cc == quoteChar {
						if i+1 < len(stmt) && stmt[i+1] == quoteChar {
							i += 2
							continue
						}
						inQuote = false
						quoteChar = 0
					}
					i++
					continue
				}
				switch cc {
				case '\'', '"', '`':
					inQuote = true
					quoteChar = cc
				case '(':
					depth++
				case ')':
					depth--
				}
				i++
			}
			i--
		}
	}
	return count, nil
}

func parseInsertHeader(stmt string) (tableName string, cols []string, valuesStart int, ok bool) {
	s := stmt
	upper := strings.ToUpper(s)
	idx := strings.Index(upper, "INSERT")
	if idx < 0 {
		return
	}
	s = s[idx+len("INSERT"):]
	upper = upper[idx+len("INSERT"):]
	afterInsert := strings.TrimLeft(s, " \t\n\r")
	afterInsertUpper := strings.ToUpper(afterInsert)
	if strings.HasPrefix(afterInsertUpper, "OR ") {
		sp := strings.Index(afterInsertUpper, " ")
		rest := strings.Index(afterInsertUpper[sp+1:], " ")
		if rest < 0 {
			return
		}
		afterInsert = afterInsert[sp+1+rest+1:]
		afterInsertUpper = strings.ToUpper(afterInsert)
	}
	if strings.HasPrefix(afterInsertUpper, "IGNORE") {
		afterInsert = afterInsert[len("IGNORE"):]
		afterInsertUpper = afterInsertUpper[len("IGNORE"):]
	}
	afterInsert = strings.TrimLeft(afterInsert, " \t\n\r")
	afterInsertUpper = strings.ToUpper(afterInsert)
	if !strings.HasPrefix(afterInsertUpper, "INTO") {
		return
	}
	afterInsert = afterInsert[len("INTO"):]
	afterInsert = strings.TrimLeft(afterInsert, " \t\n\r")
	ok = true

	quoter := byte(0)
	if len(afterInsert) > 0 && (afterInsert[0] == '`' || afterInsert[0] == '"') {
		quoter = afterInsert[0]
		afterInsert = afterInsert[1:]
		end := strings.IndexByte(afterInsert, quoter)
		if end < 0 {
			ok = false
			return
		}
		tableName = afterInsert[:end]
		afterInsert = afterInsert[end+1:]
	} else {
		sp := strings.IndexAny(afterInsert, " \t\n\r(")
		if sp < 0 {
			ok = false
			return
		}
		tableName = afterInsert[:sp]
		afterInsert = afterInsert[sp:]
	}
	afterInsert = strings.TrimLeft(afterInsert, " \t\n\r")
	if len(afterInsert) == 0 || afterInsert[0] != '(' {
		ok = false
		return
	}
	afterInsert = afterInsert[1:]
	depth := 1
	start := 0
	for i := 0; i < len(afterInsert); i++ {
		c := afterInsert[i]
		switch c {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				colsStr := afterInsert[start:i]
				cols = splitTopLevelCols(colsStr)
				valuesStart = len(stmt) - (len(afterInsert) - i - 1)
				return
			}
		}
	}
	ok = false
	return
}

func splitTopLevelCols(s string) []string {
	var cols []string
	inQ := byte(0)
	depth := 0
	last := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inQ != 0 {
			if c == inQ {
				inQ = 0
			}
			continue
		}
		switch c {
		case '`', '"':
			inQ = c
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				cols = append(cols, strings.Trim(strings.TrimSpace(s[last:i]), "`\""))
				last = i + 1
			}
		}
	}
	tail := strings.Trim(strings.TrimSpace(s[last:]), "`\"")
	if tail != "" {
		cols = append(cols, tail)
	}
	return cols
}

func convertInsertToUpsert(stmt, dbType string, pkCols []string) string {
	if stmt == "" {
		return stmt
	}
	s := strings.TrimLeft(stmt, " \t\n\r")
	upper := strings.ToUpper(s)

	switch dbType {
	case "mysql":
		if strings.Contains(upper, " ON DUPLICATE KEY UPDATE") || strings.Contains(upper, "INSERT IGNORE") || strings.Contains(upper, "REPLACE INTO") {
			return stmt
		}
		_, cols, _, ok := parseInsertHeader(s)
		if ok && len(cols) > 0 {
			quoter := getQuoter(dbType)
			q := func(name string) string { return quoter + name + quoter }
			parts := make([]string, 0, len(cols))
			for _, c := range cols {
				parts = append(parts, fmt.Sprintf("%s = VALUES(%s)", q(c), q(c)))
			}
			return stmt + " ON DUPLICATE KEY UPDATE " + strings.Join(parts, ", ")
		}
		if strings.HasPrefix(upper, "INSERT INTO") {
			return "INSERT IGNORE" + stmt[len("INSERT"):]
		}
		return stmt
	case "postgres":
		if strings.Contains(upper, " ON CONFLICT") {
			return stmt
		}
		_, cols, _, ok := parseInsertHeader(s)
		if ok && len(cols) > 0 && len(pkCols) > 0 {
			quoter := getQuoter(dbType)
			q := func(name string) string { return quoter + name + quoter }
			upsertPK := pkCols
			pkQuoted := make([]string, len(upsertPK))
			for i, pk := range upsertPK {
				pkQuoted[i] = q(pk)
			}
			pkSet := make(map[string]bool, len(upsertPK))
			for _, pk := range upsertPK {
				pkSet[strings.ToLower(pk)] = true
			}
			nonPKs := make([]string, 0, len(cols))
			for _, c := range cols {
				if !pkSet[strings.ToLower(c)] {
					nonPKs = append(nonPKs, q(c))
				}
			}
			if len(nonPKs) > 0 {
				setParts := make([]string, len(nonPKs))
				for i, c := range nonPKs {
					setParts[i] = fmt.Sprintf("%s = EXCLUDED.%s", c, c)
				}
				return stmt + fmt.Sprintf(" ON CONFLICT (%s) DO UPDATE SET %s", strings.Join(pkQuoted, ", "), strings.Join(setParts, ", "))
			}
			return stmt + fmt.Sprintf(" ON CONFLICT (%s) DO NOTHING", strings.Join(pkQuoted, ", "))
		}
		// pkCols 为空时不追加 ON CONFLICT — 无法确定约束列，让数据库按原有机制处理
		return stmt
	case "sqlite":
		if strings.HasPrefix(upper, "INSERT OR") {
			return stmt
		}
		if len(pkCols) > 0 {
			if strings.HasPrefix(upper, "INSERT INTO") || strings.HasPrefix(upper, "INSERT\"") || strings.HasPrefix(upper, "INSERT`") {
				return "INSERT OR REPLACE" + stmt[len("INSERT"):]
			}
		}
		if strings.HasPrefix(upper, "INSERT INTO") || strings.HasPrefix(upper, "INSERT\"") || strings.HasPrefix(upper, "INSERT`") {
			return "INSERT OR IGNORE" + stmt[len("INSERT"):]
		}
		return stmt
	default:
		return stmt
	}
}

func getTableColumnsInfo(db *database.Database, tableName string) ([]string, []string, error) {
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
				cols = append(cols, b2s(name))
				colTypes = append(colTypes, b2s(typ))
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

func b2s(v interface{}) string {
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
