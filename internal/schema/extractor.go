package schema

import (
	"fmt"
	"strings"

	"github.com/mosezhao/open-dts/internal/database"
)

type Extractor interface {
	GetTableSchema(tableName string) (*TableSchema, error)
}

func NewExtractor(db *database.Database) Extractor {
	switch db.Type {
	case "mysql":
		return &MySQLExtractor{DB: db}
	case "postgres":
		return &PostgresExtractor{DB: db}
	case "sqlite":
		return &SQLiteExtractor{DB: db}
	default:
		return nil
	}
}

type MySQLExtractor struct {
	DB *database.Database
}

func (e *MySQLExtractor) GetTableSchema(tableName string) (*TableSchema, error) {
	schema := &TableSchema{TableName: tableName}

	colRows, err := e.DB.DB.Query(`
		SELECT 
			COLUMN_NAME, COLUMN_TYPE, IS_NULLABLE, COLUMN_KEY, 
			COLUMN_DEFAULT, EXTRA, COLUMN_COMMENT,
			CHARACTER_MAXIMUM_LENGTH, NUMERIC_PRECISION, NUMERIC_SCALE
		FROM INFORMATION_SCHEMA.COLUMNS
		WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = ?
		ORDER BY ORDINAL_POSITION
	`, tableName)
	if err != nil {
		return nil, fmt.Errorf("failed to get columns for %s: %w", tableName, err)
	}
	defer colRows.Close()

	for colRows.Next() {
		var col Column
		var colName, colType, isNullable, colKey interface{}
		var colDefault, extra, comment interface{}
		var maxLen, numPrec, numScale interface{}
		if err := colRows.Scan(&colName, &colType, &isNullable, &colKey,
			&colDefault, &extra, &comment, &maxLen, &numPrec, &numScale); err != nil {
			return nil, err
		}
		col.Name = safeString(colName)
		col.Type = safeString(colType)
		if safeString(isNullable) == "YES" {
			col.Nullable = true
		}
		keyStr := safeString(colKey)
		if keyStr == "PRI" {
			col.IsPrimaryKey = true
			schema.PrimaryKey = append(schema.PrimaryKey, col.Name)
		}
		if keyStr == "UNI" {
			col.IsUnique = true
		}
		if colDefault != nil {
			col.DefaultValue = safeString(colDefault)
		}
		if extra != nil {
			col.Extra = safeString(extra)
		}
		if comment != nil {
			col.Comment = safeString(comment)
		}
		if maxLen != nil {
			switch v := maxLen.(type) {
			case int64:
				col.Length = int(v)
			}
		}
		if numPrec != nil {
			switch v := numPrec.(type) {
			case int64:
				col.Precision = int(v)
			}
		}
		if numScale != nil {
			switch v := numScale.(type) {
			case int64:
				col.Scale = int(v)
			}
		}
		schema.Columns = append(schema.Columns, col)
	}
	if err := colRows.Err(); err != nil {
		return nil, err
	}

	idxRows, err := e.DB.DB.Query(`
		SELECT INDEX_NAME, COLUMN_NAME, NON_UNIQUE, SEQ_IN_INDEX
		FROM INFORMATION_SCHEMA.STATISTICS
		WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = ?
		ORDER BY INDEX_NAME, SEQ_IN_INDEX
	`, tableName)
	if err != nil {
		return nil, fmt.Errorf("failed to get indexes for %s: %w", tableName, err)
	}
	defer idxRows.Close()

	idxMap := make(map[string]*Index)
	for idxRows.Next() {
		var idxName, colName, nonUnique interface{}
		var seqInIndex int
		if err := idxRows.Scan(&idxName, &colName, &nonUnique, &seqInIndex); err != nil {
			return nil, err
		}
		idxNameStr := safeString(idxName)
		idx, ok := idxMap[idxNameStr]
		if !ok {
			idx = &Index{
				Name:      idxNameStr,
				IsUnique:  safeString(nonUnique) == "0",
				IsPrimary: idxNameStr == "PRIMARY",
			}
			idxMap[idxNameStr] = idx
		}
		idx.Columns = append(idx.Columns, safeString(colName))
	}
	for _, idx := range idxMap {
		schema.Indexes = append(schema.Indexes, *idx)
	}

	fkRows, err := e.DB.DB.Query(`
		SELECT CONSTRAINT_NAME, COLUMN_NAME, REFERENCED_TABLE_NAME, REFERENCED_COLUMN_NAME
		FROM INFORMATION_SCHEMA.KEY_COLUMN_USAGE
		WHERE TABLE_SCHEMA = DATABASE() 
		AND TABLE_NAME = ? 
		AND REFERENCED_TABLE_NAME IS NOT NULL
		ORDER BY CONSTRAINT_NAME, ORDINAL_POSITION
	`, tableName)
	if err == nil {
		defer fkRows.Close()
		fkMap := make(map[string]*ForeignKey)
		for fkRows.Next() {
			var name, col, refTable, refCol string
			if err := fkRows.Scan(&name, &col, &refTable, &refCol); err != nil {
				break
			}
			fk, ok := fkMap[name]
			if !ok {
				fk = &ForeignKey{
					Name:     name,
					RefTable: refTable,
				}
				fkMap[name] = fk
			}
			fk.Columns = append(fk.Columns, col)
			fk.RefColumns = append(fk.RefColumns, refCol)
		}
		for _, fk := range fkMap {
			schema.ForeignKeys = append(schema.ForeignKeys, *fk)
		}
	}

	return schema, nil
}

func safeString(v interface{}) string {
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

type PostgresExtractor struct {
	DB *database.Database
}

func (e *PostgresExtractor) GetTableSchema(tableName string) (*TableSchema, error) {
	schema := &TableSchema{TableName: tableName}

	colRows, err := e.DB.DB.Query(`
		SELECT 
			c.column_name, 
			c.data_type,
			c.udt_name,
			c.is_nullable,
			c.column_default,
			c.ordinal_position,
			c.character_maximum_length,
			c.numeric_precision,
			c.numeric_scale
		FROM information_schema.columns c
		WHERE c.table_schema = 'public' AND c.table_name = $1
		ORDER BY c.ordinal_position
	`, tableName)
	if err != nil {
		return nil, fmt.Errorf("failed to get columns for %s: %w", tableName, err)
	}
	defer colRows.Close()

	for colRows.Next() {
		var col Column
		var nullable, defStr interface{}
		var maxLen, prec, scale interface{}
		var udtName string
		var rawType string
		if err := colRows.Scan(&col.Name, &rawType, &udtName, &nullable, &defStr, &col.Length, &maxLen, &prec, &scale); err != nil {
			return nil, err
		}
		// data_type 为 ARRAY 时，udt_name 以 _ 开头表示底层元素类型（如 _text → text[]）
		if strings.EqualFold(rawType, "ARRAY") && strings.HasPrefix(udtName, "_") {
			col.Type = udtName[1:] + "[]"
		} else if strings.EqualFold(rawType, "USER-DEFINED") && udtName != "" {
			// 自定义类型（枚举、复合类型等），udt_name 是实际类型名
			col.Type = udtName
		} else {
			col.Type = rawType
		}
		if nullable == "YES" {
			col.Nullable = true
		}
		if defStr != nil {
			col.DefaultValue = fmt.Sprintf("%v", defStr)
		}
		if maxLen != nil {
			switch v := maxLen.(type) {
			case int64:
				col.Length = int(v)
			}
		}
		if prec != nil {
			switch v := prec.(type) {
			case int64:
				col.Precision = int(v)
			}
		}
		if scale != nil {
			switch v := scale.(type) {
			case int64:
				col.Scale = int(v)
			}
		}
		schema.Columns = append(schema.Columns, col)
	}
	if err := colRows.Err(); err != nil {
		return nil, err
	}

	pkRows, err := e.DB.DB.Query(`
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
	if err == nil {
		defer pkRows.Close()
		for pkRows.Next() {
			var colName string
			if err := pkRows.Scan(&colName); err == nil {
				schema.PrimaryKey = append(schema.PrimaryKey, colName)
				for i := range schema.Columns {
					if schema.Columns[i].Name == colName {
						schema.Columns[i].IsPrimaryKey = true
					}
				}
			}
		}
	}

	idxRows, err := e.DB.DB.Query(`
		SELECT i.relname as index_name, 
			array_agg(a.attname ORDER BY ix.indnatts) as columns,
			ix.indisunique, ix.indisprimary
		FROM pg_class t
		JOIN pg_index ix ON t.oid = ix.indrelid
		JOIN pg_class i ON i.oid = ix.indexrelid
		JOIN pg_am am ON i.relam = am.oid
		LEFT JOIN pg_attribute a ON a.attrelid = t.oid AND a.attnum = ANY(ix.indkey)
		LEFT JOIN pg_namespace n ON n.oid = t.relnamespace
		WHERE n.nspname = 'public' AND t.relname = $1
		GROUP BY i.relname, ix.indisunique, ix.indisprimary, ix.indnatts
	`, tableName)
	if err == nil {
		defer idxRows.Close()
		for idxRows.Next() {
			var idx Index
			var colsStr string
			if err := idxRows.Scan(&idx.Name, &colsStr, &idx.IsUnique, &idx.IsPrimary); err == nil {
				idx.Columns = parsePGArray(colsStr)
				schema.Indexes = append(schema.Indexes, idx)
			}
		}
	}

	fkRows, err := e.DB.DB.Query(`
		SELECT 
			tc.constraint_name,
			kcu.column_name,
			ccu.table_name AS foreign_table_name,
			ccu.column_name AS foreign_column_name
		FROM information_schema.table_constraints AS tc
		JOIN information_schema.key_column_usage AS kcu
			ON tc.constraint_name = kcu.constraint_name
			AND tc.table_schema = kcu.table_schema
		JOIN information_schema.constraint_column_usage AS ccu
			ON ccu.constraint_name = tc.constraint_name
			AND ccu.table_schema = tc.table_schema
		WHERE tc.constraint_type = 'FOREIGN KEY' 
			AND tc.table_schema = 'public'
			AND tc.table_name = $1
	`, tableName)
	if err == nil {
		defer fkRows.Close()
		fkMap := make(map[string]*ForeignKey)
		for fkRows.Next() {
			var name, col, refTable, refCol string
			if err := fkRows.Scan(&name, &col, &refTable, &refCol); err == nil {
				fk, ok := fkMap[name]
				if !ok {
					fk = &ForeignKey{
						Name:     name,
						RefTable: refTable,
					}
					fkMap[name] = fk
				}
				fk.Columns = append(fk.Columns, col)
				fk.RefColumns = append(fk.RefColumns, refCol)
			}
		}
		for _, fk := range fkMap {
			schema.ForeignKeys = append(schema.ForeignKeys, *fk)
		}
	}

	return schema, nil
}

func parsePGArray(s string) []string {
	var result []string
	if len(s) < 2 {
		return result
	}
	s = s[1 : len(s)-1]
	last := 0
	inQuote := false
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '"':
			inQuote = !inQuote
		case ',':
			if !inQuote {
				result = append(result, s[last:i])
				last = i + 1
			}
		}
	}
	if last < len(s) {
		result = append(result, s[last:])
	}
	for i, v := range result {
		if len(v) > 0 && v[0] == '"' {
			v = v[1:]
		}
		if len(v) > 0 && v[len(v)-1] == '"' {
			v = v[:len(v)-1]
		}
		result[i] = v
	}
	return result
}

type SQLiteExtractor struct {
	DB *database.Database
}

func (e *SQLiteExtractor) GetTableSchema(tableName string) (*TableSchema, error) {
	schema := &TableSchema{TableName: tableName}

	pkRows, err := e.DB.DB.Query(fmt.Sprintf("PRAGMA table_info('%s')", tableName))
	if err != nil {
		return nil, fmt.Errorf("failed to get columns for %s: %w", tableName, err)
	}
	defer pkRows.Close()

	for pkRows.Next() {
		var col Column
		var cid, notNull, pk interface{}
		var dfltVal interface{}
		if err := pkRows.Scan(&cid, &col.Name, &col.Type, &notNull, &dfltVal, &pk); err != nil {
			return nil, err
		}
		col.Nullable = fmt.Sprintf("%v", notNull) != "1"
		if pk != nil && fmt.Sprintf("%v", pk) != "0" {
			col.IsPrimaryKey = true
			schema.PrimaryKey = append(schema.PrimaryKey, col.Name)
		}
		if dfltVal != nil {
			col.DefaultValue = fmt.Sprintf("%v", dfltVal)
		}
		schema.Columns = append(schema.Columns, col)
	}
	if err := pkRows.Err(); err != nil {
		return nil, err
	}

	idxRows, err := e.DB.DB.Query(fmt.Sprintf("PRAGMA index_list('%s')", tableName))
	if err == nil {
		defer idxRows.Close()
		for idxRows.Next() {
			var seq, idxName, isUnique, isPartial, origin interface{}
			if err := idxRows.Scan(&seq, &idxName, &isUnique, &isPartial, &origin); err == nil {
				idx := Index{
					Name:     fmt.Sprintf("%v", idxName),
					IsUnique: fmt.Sprintf("%v", isUnique) == "1",
				}
				idxIsPk := fmt.Sprintf("%v", origin) == "pk"
				idx.IsPrimary = idxIsPk

				idxInfoRows, err := e.DB.DB.Query(fmt.Sprintf("PRAGMA index_info('%s')", idx.Name))
				if err == nil {
					for idxInfoRows.Next() {
						var seqNo, cid, name interface{}
						if err := idxInfoRows.Scan(&seqNo, &cid, &name); err == nil {
							if name != nil {
								idx.Columns = append(idx.Columns, fmt.Sprintf("%v", name))
							}
						}
					}
					idxInfoRows.Close()
				}
				schema.Indexes = append(schema.Indexes, idx)
			}
		}
	}

	fkRows, err := e.DB.DB.Query(fmt.Sprintf("PRAGMA foreign_key_list('%s')", tableName))
	if err == nil {
		defer fkRows.Close()
		fkMap := make(map[string]*ForeignKey)
		for fkRows.Next() {
			var id, seq, refTable, from, to, onDel, onUp, match interface{}
			if err := fkRows.Scan(&id, &seq, &refTable, &from, &to, &onDel, &onUp, &match); err == nil {
				fkName := fmt.Sprintf("fk_%s_%s", tableName, id)
				fk, ok := fkMap[fkName]
				if !ok {
					fk = &ForeignKey{
						Name:     fkName,
						RefTable: fmt.Sprintf("%v", refTable),
						OnDelete: fmt.Sprintf("%v", onDel),
						OnUpdate: fmt.Sprintf("%v", onUp),
					}
					fkMap[fkName] = fk
				}
				fk.Columns = append(fk.Columns, fmt.Sprintf("%v", from))
				fk.RefColumns = append(fk.RefColumns, fmt.Sprintf("%v", to))
			}
		}
		for _, fk := range fkMap {
			schema.ForeignKeys = append(schema.ForeignKeys, *fk)
		}
	}

	return schema, nil
}
