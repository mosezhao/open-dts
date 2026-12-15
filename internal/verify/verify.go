package verify

import (
	"crypto/md5"
	"database/sql"
	"errors"
	"fmt"
	"hash/crc32"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mosezhao/open-dts/internal/database"
)

const (
	chunkSize = 100000

	nullToken      = "\x00NUL\x00"
	emptyStringTok = "\x00EMP\x00"
	fieldSep       = "\x1F"
	pkSep          = "|||"

	sigColumnName = "__dts_sig__"
	concatColName = "__dts_concat__"
)

type RowDiff struct {
	RowKey     string
	SourceRow  map[string]interface{}
	TargetRow  map[string]interface{}
	DiffFields []string
	Status     string
}

type VerifyResult struct {
	TableName          string
	Success            bool
	Error              string
	SourceRowCount     int64
	TargetRowCount     int64
	MissingRows        []map[string]interface{}
	ExtraRows          []map[string]interface{}
	InconsistentRows   []RowDiff
	TotalChecksumsOK   int64
	TotalChecksumsFail int64
	ChunkMatch         int64
	ChunkDiff          int64
	Duration           time.Duration
}

type Verifier struct {
	SourceDB *database.Database
	TargetDB *database.Database
}

type rowSignature struct {
	pkKey  string
	pkVals []string
	sig    string
}

type chunkBoundary struct {
	startPK string
	endPK   string
	count   int
	sig     string
}

func NewVerifier(src, tgt *database.Database) *Verifier {
	return &Verifier{
		SourceDB: src,
		TargetDB: tgt,
	}
}

func (v *Verifier) VerifyTable(tableName string, pkCols []string) (*VerifyResult, error) {
	startTime := time.Now()
	result := &VerifyResult{TableName: tableName, Success: true}

	srcCols, err := v.getTableColumns(v.SourceDB, tableName)
	if err != nil {
		result.Success = false
		result.Error = fmt.Sprintf("failed to get source columns: %v", err)
		return result, err
	}

	tgtCols, err := v.getTableColumns(v.TargetDB, tableName)
	if err != nil {
		result.Success = false
		result.Error = fmt.Sprintf("failed to get target columns: %v", err)
		return result, err
	}

	commonCols := intersectColumns(srcCols, tgtCols)
	if len(commonCols) == 0 {
		result.Success = false
		result.Error = "no common columns between source and target"
		return result, errors.New(result.Error)
	}

	if len(pkCols) == 0 {
		pkCols = v.findPrimaryKey(v.SourceDB, tableName)
	}
	if len(pkCols) == 0 {
		pkCols = commonCols[:minInt(1, len(commonCols))]
	}

	result.SourceRowCount, err = v.getRowCount(v.SourceDB, tableName)
	if err != nil {
		result.Success = false
		result.Error = fmt.Sprintf("failed to count source rows: %v", err)
		return result, err
	}

	result.TargetRowCount, err = v.getRowCount(v.TargetDB, tableName)
	if err != nil {
		result.Success = false
		result.Error = fmt.Sprintf("failed to count target rows: %v", err)
		return result, err
	}

	srcSigs, tgtSigs, srcErr, tgtErr := v.fetchSignaturesParallel(tableName, commonCols, pkCols)
	if srcErr != nil {
		result.Success = false
		result.Error = fmt.Sprintf("failed to fetch source signatures: %v", srcErr)
		return result, srcErr
	}
	if tgtErr != nil {
		result.Success = false
		result.Error = fmt.Sprintf("failed to fetch target signatures: %v", tgtErr)
		return result, tgtErr
	}

	missingKeys, extraKeys, inconsistentKeys, chunkMatch, chunkDiff, rowsPassed, rowsDiff :=
		compareSignaturesByChunk(srcSigs, tgtSigs, chunkSize)
	result.ChunkMatch = chunkMatch
	result.ChunkDiff = chunkDiff
	result.TotalChecksumsOK = rowsPassed
	result.TotalChecksumsFail = rowsDiff

	if len(missingKeys) == 0 && len(extraKeys) == 0 && len(inconsistentKeys) == 0 {
		result.Success = true
		result.Duration = time.Since(startTime)
		return result, nil
	}

	srcDiffRows, err := v.fetchRowsByPKs(v.SourceDB, tableName, commonCols, pkCols, missingKeys, inconsistentKeys)
	if err != nil {
		result.Success = false
		result.Error = fmt.Sprintf("failed to fetch source diff rows: %v", err)
		return result, err
	}
	tgtDiffRows, err := v.fetchRowsByPKs(v.TargetDB, tableName, commonCols, pkCols, extraKeys, inconsistentKeys)
	if err != nil {
		result.Success = false
		result.Error = fmt.Sprintf("failed to fetch target diff rows: %v", err)
		return result, err
	}

	for _, k := range missingKeys {
		if row, ok := srcDiffRows[k]; ok {
			result.MissingRows = append(result.MissingRows, row)
		}
	}
	for _, k := range extraKeys {
		if row, ok := tgtDiffRows[k]; ok {
			result.ExtraRows = append(result.ExtraRows, row)
		}
	}
	for _, k := range inconsistentKeys {
		sr, sok := srcDiffRows[k]
		tr, tok := tgtDiffRows[k]
		if sok && tok {
			df := compareRows(sr, tr, commonCols)
			if len(df) > 0 {
				result.InconsistentRows = append(result.InconsistentRows, RowDiff{
					RowKey:     k,
					SourceRow:  sr,
					TargetRow:  tr,
					DiffFields: df,
					Status:     "inconsistent",
				})
			} else {
				result.TotalChecksumsFail--
				result.TotalChecksumsOK++
			}
		} else if sok {
			result.MissingRows = append(result.MissingRows, sr)
		} else if tok {
			result.ExtraRows = append(result.ExtraRows, tr)
		}
	}

	if len(result.MissingRows) > 0 || len(result.ExtraRows) > 0 || len(result.InconsistentRows) > 0 {
		result.Success = false
	}

	result.Duration = time.Since(startTime)
	return result, nil
}

func (v *Verifier) fetchSignaturesParallel(tableName string, commonCols, pkCols []string) (src, tgt []rowSignature, srcErr, tgtErr error) {
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		src, srcErr = v.fetchRowSignatures(v.SourceDB, tableName, commonCols, pkCols)
	}()
	go func() {
		defer wg.Done()
		tgt, tgtErr = v.fetchRowSignatures(v.TargetDB, tableName, commonCols, pkCols)
	}()
	wg.Wait()
	return
}

func (v *Verifier) fetchRowSignatures(db *database.Database, tableName string, cols, pkCols []string) ([]rowSignature, error) {
	sortedCols := sortedCopy(cols)
	quoter := getQuoter(db.Type)

	pkQuoted := make([]string, len(pkCols))
	for i, c := range pkCols {
		pkQuoted[i] = fmt.Sprintf("%s%s%s", quoter, c, quoter)
	}

	sqlText, goSide, err := buildRowSigSQL(db.Type, tableName, sortedCols, pkCols, quoter)
	if err != nil {
		return nil, err
	}
	_ = goSide

	rows, err := db.DB.Query(sqlText)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "no such function") ||
			strings.Contains(strings.ToLower(err.Error()), "md5") {
			return v.fetchRowSignaturesGoSide(db, tableName, sortedCols, pkCols)
		}
		return nil, err
	}
	defer rows.Close()

	colNames, _ := rows.Columns()
	colTypes, _ := rows.ColumnTypes()
	pkColCount := len(pkCols)
	hasConcatCol := len(colNames) > pkColCount+1 && strings.EqualFold(colNames[len(colNames)-2], concatColName)
	sigIdx := len(colNames) - 1
	concatIdx := -1
	if hasConcatCol {
		concatIdx = sigIdx - 1
		sigIdx = -1
	}

	var out []rowSignature
	dest := make([]interface{}, len(colNames))
	ptrs := make([]interface{}, len(colNames))
	for i := range dest {
		ptrs[i] = &dest[i]
	}

	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			continue
		}
		rs := rowSignature{pkVals: make([]string, pkColCount)}
		for i := 0; i < pkColCount; i++ {
			rs.pkVals[i] = bytesOrStringV(dest[i])
		}
		rs.pkKey = strings.Join(rs.pkVals, pkSep)

		if concatIdx >= 0 {
			concatStr := bytesOrStringV(dest[concatIdx])
			rs.sig = sigFromConcat(concatStr)
		} else {
			rs.sig = bytesOrStringV(dest[sigIdx])
		}
		out = append(out, rs)
	}
	_ = colTypes
	return out, rows.Err()
}

func (v *Verifier) fetchRowSignaturesGoSide(db *database.Database, tableName string, cols, pkCols []string) ([]rowSignature, error) {
	quoter := getQuoter(db.Type)
	allCols := append([]string{}, cols...)
	pkSet := make(map[string]bool)
	for _, p := range pkCols {
		pkSet[p] = true
	}
	for _, p := range pkCols {
		if !pkSet[p] {
			continue
		}
		found := false
		for _, c := range allCols {
			if c == p {
				found = true
				break
			}
		}
		if !found {
			allCols = append(allCols, p)
		}
	}
	sort.Strings(allCols)

	qcols := make([]string, len(allCols))
	for i, c := range allCols {
		qcols[i] = fmt.Sprintf("%s%s%s", quoter, c, quoter)
	}
	pkQuoted := make([]string, len(pkCols))
	for i, c := range pkCols {
		pkQuoted[i] = fmt.Sprintf("%s%s%s", quoter, c, quoter)
	}

	sqlText := fmt.Sprintf("SELECT %s FROM %s%s%s ORDER BY %s",
		strings.Join(qcols, ", "),
		quoter, tableName, quoter,
		strings.Join(pkQuoted, ", "))

	rows, err := db.DB.Query(sqlText)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	colNames, _ := rows.Columns()
	colTypes, _ := rows.ColumnTypes()
	_ = colTypes

	dest := make([]interface{}, len(colNames))
	ptrs := make([]interface{}, len(colNames))
	for i := range dest {
		ptrs[i] = &dest[i]
	}

	pkIndex := make([]int, len(pkCols))
	for i, p := range pkCols {
		pkIndex[i] = -1
		for j, c := range colNames {
			if strings.EqualFold(c, p) {
				pkIndex[i] = j
				break
			}
		}
	}
	sortedCols := sortedCopy(cols)

	var out []rowSignature
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			continue
		}
		rs := rowSignature{pkVals: make([]string, len(pkCols))}
		for i, idx := range pkIndex {
			if idx >= 0 {
				rs.pkVals[i] = bytesOrStringV(dest[idx])
			}
		}
		rs.pkKey = strings.Join(rs.pkVals, pkSep)
		rowMap := make(map[string]interface{})
		for j, c := range colNames {
			rowMap[strings.ToLower(c)] = dest[j]
		}
		concat := buildConcatGoSide(rowMap, sortedCols, colTypes)
		rs.sig = sigFromConcat(concat)
		out = append(out, rs)
	}
	return out, rows.Err()
}

func (v *Verifier) fetchRowsByPKs(db *database.Database, tableName string, cols, pkCols []string, keyLists ...[]string) (map[string]map[string]interface{}, error) {
	set := make(map[string]bool)
	for _, list := range keyLists {
		for _, k := range list {
			set[k] = true
		}
	}
	if len(set) == 0 {
		return map[string]map[string]interface{}{}, nil
	}
	quoter := getQuoter(db.Type)

	qcols := make([]string, len(cols))
	for i, c := range cols {
		qcols[i] = fmt.Sprintf("%s%s%s", quoter, c, quoter)
	}
	pkQuoted := make([]string, len(pkCols))
	for i, c := range pkCols {
		pkQuoted[i] = fmt.Sprintf("%s%s%s", quoter, c, quoter)
	}
	keys := make([]string, 0, len(set))
	for k := range set {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	result := make(map[string]map[string]interface{})
	batchSize := 5000
	pkCount := len(pkCols)

	for i := 0; i < len(keys); i += batchSize {
		end := i + batchSize
		if end > len(keys) {
			end = len(keys)
		}
		batchKeys := keys[i:end]

		var placeholders []string
		var args []interface{}
		placeholders, args = buildPKInClauses(db.Type, pkCols, batchKeys, batchKeys)

		where := ""
		if pkCount == 1 {
			ph := make([]string, len(batchKeys))
			args = args[:0]
			for ki, k := range batchKeys {
				ph[ki] = placeholderFor(db.Type, len(args)+1)
				args = append(args, k)
			}
			where = fmt.Sprintf("%s IN (%s)", pkQuoted[0], strings.Join(ph, ","))
		} else {
			whereParts := make([]string, 0, len(batchKeys))
			args = args[:0]
			for _, k := range batchKeys {
				parts := strings.Split(k, pkSep)
				ph := make([]string, pkCount)
				for pi := 0; pi < pkCount; pi++ {
					ph[pi] = fmt.Sprintf("%s=%s", pkQuoted[pi], placeholderFor(db.Type, len(args)+1))
					if pi < len(parts) {
						args = append(args, parts[pi])
					} else {
						args = append(args, "")
					}
				}
				whereParts = append(whereParts, "("+strings.Join(ph, " AND ")+")")
			}
			where = strings.Join(whereParts, " OR ")
		}

		sqlText := fmt.Sprintf("SELECT %s FROM %s%s%s WHERE %s ORDER BY %s",
			strings.Join(qcols, ", "),
			quoter, tableName, quoter,
			where,
			strings.Join(pkQuoted, ", "))
		_ = placeholders

		rows, err := db.DB.Query(sqlText, args...)
		if err != nil {
			return nil, err
		}
		colTypes, _ := rows.ColumnTypes()
		dest := make([]interface{}, len(cols))
		ptrs := make([]interface{}, len(cols))
		for i := range dest {
			ptrs[i] = &dest[i]
		}
		for rows.Next() {
			if err := rows.Scan(ptrs...); err != nil {
				continue
			}
			rowMap := make(map[string]interface{})
			for ci, c := range cols {
				rowMap[c] = convertForCompare(dest[ci], safeColType(colTypes, ci))
			}
			keyParts := make([]string, pkCount)
			for pi, p := range pkCols {
				if vv, ok := rowMap[p]; ok {
					keyParts[pi] = fmt.Sprintf("%v", vv)
				}
			}
			key := strings.Join(keyParts, pkSep)
			result[key] = rowMap
		}
		rows.Close()
	}
	return result, nil
}

func safeColType(cols []*sql.ColumnType, i int) *sql.ColumnType {
	if i < len(cols) {
		return cols[i]
	}
	return nil
}

func buildPKInClauses(dbType string, pkCols, keys, keys2 []string) ([]string, []interface{}) {
	return nil, nil
}

func placeholderFor(dbType string, n int) string {
	switch dbType {
	case "postgres":
		return fmt.Sprintf("$%d", n)
	case "sqlite":
		return "?"
	case "mysql":
		return "?"
	default:
		return "?"
	}
}

func compareSignaturesByChunk(src, tgt []rowSignature, perChunk int) (
	missingKeys, extraKeys, inconsistentKeys []string,
	chunkMatch, chunkDiff, rowsPassed, rowsDiff int64,
) {
	si, ti := 0, 0
	sN, tN := len(src), len(tgt)

	for si < sN || ti < tN {
		sEnd := si + perChunk
		if sEnd > sN {
			sEnd = sN
		}
		tEnd := ti + perChunk
		if tEnd > tN {
			tEnd = tN
		}

		if si == sN {
			for k := ti; k < tEnd; k++ {
				extraKeys = append(extraKeys, tgt[k].pkKey)
			}
			ti = tEnd
			chunkDiff++
			continue
		}
		if ti == tN {
			for k := si; k < sEnd; k++ {
				missingKeys = append(missingKeys, src[k].pkKey)
			}
			si = sEnd
			chunkDiff++
			continue
		}

		sBlock := src[si:sEnd]
		tBlock := tgt[ti:tEnd]

		sChunkSig := aggregateBlockSig(sBlock)
		tChunkSig := aggregateBlockSig(tBlock)

		if sChunkSig == tChunkSig && sBlock[len(sBlock)-1].pkKey == tBlock[len(tBlock)-1].pkKey && len(sBlock) == len(tBlock) {
			chunkMatch++
			rowsPassed += int64(len(sBlock))
			si = sEnd
			ti = tEnd
			continue
		}

		chunkDiff++
		sMap := make(map[string]string, len(sBlock))
		for _, r := range sBlock {
			sMap[r.pkKey] = r.sig
		}
		tMap := make(map[string]string, len(tBlock))
		for _, r := range tBlock {
			tMap[r.pkKey] = r.sig
		}
		for k, sv := range sMap {
			tv, ok := tMap[k]
			if !ok {
				missingKeys = append(missingKeys, k)
			} else if sv != tv {
				inconsistentKeys = append(inconsistentKeys, k)
				rowsDiff++
			} else {
				rowsPassed++
			}
		}
		for k := range tMap {
			if _, ok := sMap[k]; !ok {
				extraKeys = append(extraKeys, k)
			}
		}
		si = sEnd
		ti = tEnd
	}
	return
}

func aggregateBlockSig(block []rowSignature) string {
	if len(block) == 0 {
		return "0"
	}
	c := crc32.NewIEEE()
	for _, r := range block {
		c.Write([]byte(r.pkKey))
		c.Write([]byte{0})
		c.Write([]byte(r.sig))
		c.Write([]byte{1})
	}
	return fmt.Sprintf("%08x", c.Sum32())
}

func buildRowSigSQL(dbType, tableName string, sortedCols, pkCols []string, quoter string) (sqlText string, goSide bool, err error) {
	pkQuoted := make([]string, len(pkCols))
	for i, c := range pkCols {
		pkQuoted[i] = fmt.Sprintf("%s%s%s", quoter, c, quoter)
	}

	var concatExprs []string
	for _, c := range sortedCols {
		cQuoted := fmt.Sprintf("%s%s%s", quoter, c, quoter)
		switch dbType {
		case "mysql":
			litName := fmt.Sprintf("'%s'", escapeMysqlString(c))
			valExpr := fmt.Sprintf(
				`IF(CAST(%s AS CHAR) IS NULL, '%s', IF(CAST(%s AS CHAR) = '', '%s', CAST(%s AS CHAR)))`,
				cQuoted, strings.ReplaceAll(nullToken, "'", "''"),
				cQuoted, strings.ReplaceAll(emptyStringTok, "'", "''"),
				cQuoted)
			concatExprs = append(concatExprs, litName, "'='", valExpr, fmt.Sprintf("CHAR(%d)", fieldSepByte(fieldSep)))
		case "postgres":
			litName := fmt.Sprintf("'%s'", escapePgString(c))
			valExpr := fmt.Sprintf(
				`CASE WHEN %s::text IS NULL THEN '%s' WHEN %s::text = '' THEN '%s' ELSE %s::text END`,
				cQuoted, strings.ReplaceAll(nullToken, "'", "''"),
				cQuoted, strings.ReplaceAll(emptyStringTok, "'", "''"),
				cQuoted)
			concatExprs = append(concatExprs, litName, "'='", valExpr, fmt.Sprintf("CHR(%d)", fieldSepByte(fieldSep)))
		case "sqlite":
			litName := fmt.Sprintf("'%s'", escapePgString(c))
			valExpr := fmt.Sprintf(
				`CASE WHEN CAST(%s AS TEXT) IS NULL THEN '%s' WHEN CAST(%s AS TEXT) = '' THEN '%s' ELSE CAST(%s AS TEXT) END`,
				cQuoted, strings.ReplaceAll(nullToken, "'", "''"),
				cQuoted, strings.ReplaceAll(emptyStringTok, "'", "''"),
				cQuoted)
			concatExprs = append(concatExprs, litName, "'='", valExpr, fmt.Sprintf("CHAR(%d)", fieldSepByte(fieldSep)))
		}
	}

	concatInner := strings.Join(concatExprs, " || ")
	var sigExpr string
	switch dbType {
	case "mysql":
		sigExpr = fmt.Sprintf("RIGHT(MD5(CONCAT(%s)), 8) AS %s", strings.ReplaceAll(concatInner, " || ", ","), sigColumnName)
	case "postgres":
		sigExpr = fmt.Sprintf("RIGHT(MD5(CONCAT(%s)), 8) AS %s", concatInner, sigColumnName)
	case "sqlite":
		sigExpr = fmt.Sprintf("SUBSTR(MD5(CONCAT(%s)), 25, 8) AS %s", concatInner, sigColumnName)
	default:
		return "", true, fmt.Errorf("unsupported db: %s", dbType)
	}

	sqlText = fmt.Sprintf("SELECT %s, %s FROM %s%s%s ORDER BY %s",
		strings.Join(pkQuoted, ", "),
		sigExpr,
		quoter, tableName, quoter,
		strings.Join(pkQuoted, ", "))
	return sqlText, false, nil
}

func fieldSepByte(s string) int {
	if len(s) == 0 {
		return 31
	}
	return int(s[0])
}

func escapeMysqlString(s string) string {
	s = strings.ReplaceAll(s, "\\", "\\\\")
	s = strings.ReplaceAll(s, "'", "\\'")
	return s
}

func escapePgString(s string) string {
	return strings.ReplaceAll(s, "'", "''")
}

func buildConcatGoSide(row map[string]interface{}, sortedCols []string, colTypes []*sql.ColumnType) string {
	var sb strings.Builder
	for i, c := range sortedCols {
		raw, ok := row[strings.ToLower(c)]
		if !ok {
			raw = row[c]
		}
		sb.WriteString(c)
		sb.WriteByte('=')
		sb.WriteString(valueTokenForConcat(raw))
		if i < len(sortedCols)-1 {
			sb.WriteString(fieldSep)
		}
	}
	return sb.String()
}

func valueTokenForConcat(val interface{}) string {
	if val == nil {
		return nullToken
	}
	switch v := val.(type) {
	case sql.NullString:
		if !v.Valid {
			return nullToken
		}
		if v.String == "" {
			return emptyStringTok
		}
		return v.String
	case sql.NullInt64:
		if !v.Valid {
			return nullToken
		}
		return fmt.Sprintf("%d", v.Int64)
	case sql.NullInt32:
		if !v.Valid {
			return nullToken
		}
		return fmt.Sprintf("%d", v.Int32)
	case sql.NullFloat64:
		if !v.Valid {
			return nullToken
		}
		return fmt.Sprintf("%v", v.Float64)
	case sql.NullBool:
		if !v.Valid {
			return nullToken
		}
		if v.Bool {
			return "1"
		}
		return "0"
	case sql.NullTime:
		if !v.Valid {
			return nullToken
		}
		return v.Time.Format("2006-01-02 15:04:05.000000")
	case time.Time:
		if v.IsZero() {
			return emptyStringTok
		}
		return v.Format("2006-01-02 15:04:05.000000")
	case []byte:
		if len(v) == 0 {
			return emptyStringTok
		}
		return string(v)
	case sql.RawBytes:
		if len(v) == 0 {
			return emptyStringTok
		}
		return string(v)
	case string:
		if v == "" {
			return emptyStringTok
		}
		return v
	default:
		s := fmt.Sprintf("%v", v)
		if s == "" {
			return emptyStringTok
		}
		return s
	}
}

func sigFromConcat(concat string) string {
	h := md5.Sum([]byte(concat))
	hex := fmt.Sprintf("%x", h)
	return hex[len(hex)-8:]
}

func sortedCopy(src []string) []string {
	out := make([]string, len(src))
	copy(out, src)
	sort.Strings(out)
	return out
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func convertForCompare(val interface{}, ct *sql.ColumnType) interface{} {
	if val == nil {
		return nil
	}
	switch v := val.(type) {
	case []byte:
		return string(v)
	case time.Time:
		return v.Format("2006-01-02 15:04:05.000000")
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
		return v.Bool
	case sql.NullTime:
		if !v.Valid {
			return nil
		}
		return v.Time.Format("2006-01-02 15:04:05.000000")
	}
	return val
}

func compareRows(src, tgt map[string]interface{}, cols []string) []string {
	var diffs []string
	for _, col := range cols {
		sv := src[col]
		tv := tgt[col]
		if !valuesEqual(sv, tv) {
			diffs = append(diffs, col)
		}
	}
	return diffs
}

func valuesEqual(a, b interface{}) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	aStr := fmt.Sprintf("%v", a)
	bStr := fmt.Sprintf("%v", b)
	return aStr == bStr
}

func (v *Verifier) getTableColumns(db *database.Database, tableName string) ([]string, error) {
	var cols []string
	quoter := getQuoter(db.Type)

	switch db.Type {
	case "mysql":
		rows, err := db.DB.Query(`
			SELECT COLUMN_NAME
			FROM INFORMATION_SCHEMA.COLUMNS
			WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = ?
			ORDER BY ORDINAL_POSITION
		`, tableName)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var name interface{}
			if err := rows.Scan(&name); err == nil {
				cols = append(cols, bytesOrStringV(name))
			}
		}
	case "postgres":
		rows, err := db.DB.Query(`
			SELECT column_name 
			FROM information_schema.columns 
			WHERE table_schema = 'public' AND table_name = $1
			ORDER BY ordinal_position
		`, tableName)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err == nil {
				cols = append(cols, name)
			}
		}
	case "sqlite":
		rows, err := db.DB.Query(fmt.Sprintf("PRAGMA table_info(%s%s%s)", quoter, tableName, quoter))
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var cid, name, typ, notnull, dflt, pk interface{}
			if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err == nil {
				cols = append(cols, fmt.Sprintf("%v", name))
			}
		}
	}
	return cols, nil
}

func (v *Verifier) findPrimaryKey(db *database.Database, tableName string) []string {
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
				pks = append(pks, bytesOrStringV(colName))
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

func (v *Verifier) getRowCount(db *database.Database, tableName string) (int64, error) {
	quoter := getQuoter(db.Type)
	var count int64
	err := db.DB.QueryRow(fmt.Sprintf("SELECT COUNT(*) FROM %s%s%s", quoter, tableName, quoter)).Scan(&count)
	return count, err
}

func intersectColumns(a, b []string) []string {
	set := make(map[string]bool)
	for _, s := range b {
		set[s] = true
	}
	var result []string
	for _, s := range a {
		if set[s] {
			result = append(result, s)
		}
	}
	return result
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

func bytesOrStringV(v interface{}) string {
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
