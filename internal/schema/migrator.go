package schema

import (
	"archive/zip"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/dts/data-migration-tool/internal/database"
)

type ColumnDiffType int

const (
	ColAdd ColumnDiffType = iota
	ColAlter
	ColDrop
)

type ColumnDiff struct {
	Type       ColumnDiffType
	ColumnName string
	Before     *Column
	After      *Column
}

type IndexDiffType int

const (
	IdxAdd IndexDiffType = iota
	IdxDrop
	IdxAlter
)

type IndexDiff struct {
	Type      IndexDiffType
	IndexName string
	Before    *Index
	After     *Index
}

type ForeignKeyDiffType int

const (
	FkAdd ForeignKeyDiffType = iota
	FkDrop
	FkAlter
)

type ForeignKeyDiff struct {
	Type   ForeignKeyDiffType
	FkName string
	Before *ForeignKey
	After  *ForeignKey
}

type TableDiff struct {
	TableName       string
	ColumnDiffs     []ColumnDiff
	IndexDiffs      []IndexDiff
	ForeignKeyDiffs []ForeignKeyDiff
	PKChanged       bool
	OldPK           []string
	NewPK           []string
	HasDiff         bool
}

type SchemaBackup struct {
	TableName  string
	BackupTime time.Time
	Before     *TableSchema
	After      *TableSchema
	BackupFile string
}

type SchemaMigrateResult struct {
	TableName      string
	Success        bool
	Error          string
	BackupPath     string
	AlteredColumns []string
	DroppedColumns []string
	AddedColumns   []string
	AlteredIndexes []string
	DroppedIndexes []string
	AddedIndexes   []string
	AlteredFKs     []string
	DroppedFKs     []string
	AddedFKs       []string
	ExecutedSQLs   []string
	PKChanged      bool
	Changed        bool
	Duration       time.Duration
}

type MigratorConfig struct {
	BackupDir          string
	SkipDropColumn     bool
	SkipDropIndex      bool
	SkipDropForeignKey bool
	DryRun             bool
}

func DefaultMigratorConfig() MigratorConfig {
	return MigratorConfig{
		BackupDir:          "",
		SkipDropColumn:     true,
		SkipDropIndex:      false,
		SkipDropForeignKey: false,
		DryRun:             false,
	}
}

type Migrator struct {
	SourceDB *database.Database
	TargetDB *database.Database
	Config   MigratorConfig
}

func NewMigrator(src, tgt *database.Database, cfg MigratorConfig) *Migrator {
	return &Migrator{SourceDB: src, TargetDB: tgt, Config: cfg}
}

func (m *Migrator) MigrateTable(srcSchema, tgtSchema *TableSchema) (*SchemaMigrateResult, error) {
	start := time.Now()
	result := &SchemaMigrateResult{TableName: srcSchema.TableName}

	diff := m.ComputeDiff(srcSchema, tgtSchema)
	if !diff.HasDiff {
		result.Success = true
		result.Changed = false
		result.Duration = time.Since(start)
		return result, nil
	}

	if m.Config.BackupDir != "" {
		backup, err := m.backupSchemaBefore(tgtSchema, m.Config.BackupDir)
		if err != nil {
			fmt.Printf("Warning: backup schema failed for %s: %v\n", srcSchema.TableName, err)
		} else {
			result.BackupPath = backup.BackupFile
			backup.Before = tgtSchema
			defer func() {
				if result.Success {
					backup.After = srcSchema
					_ = m.appendBackupAfter(backup)
				}
			}()
		}
	}

	sqlStatements := m.GenerateMigrationSQLs(diff)
	if len(sqlStatements) == 0 {
		result.Success = true
		result.Changed = false
		result.Duration = time.Since(start)
		return result, nil
	}

	for _, d := range diff.ColumnDiffs {
		switch d.Type {
		case ColAdd:
			result.AddedColumns = append(result.AddedColumns, d.ColumnName)
		case ColAlter:
			result.AlteredColumns = append(result.AlteredColumns, d.ColumnName)
		case ColDrop:
			result.DroppedColumns = append(result.DroppedColumns, d.ColumnName)
		}
	}
	for _, d := range diff.IndexDiffs {
		switch d.Type {
		case IdxAdd:
			result.AddedIndexes = append(result.AddedIndexes, d.IndexName)
		case IdxAlter:
			result.AlteredIndexes = append(result.AlteredIndexes, d.IndexName)
		case IdxDrop:
			result.DroppedIndexes = append(result.DroppedIndexes, d.IndexName)
		}
	}
	for _, d := range diff.ForeignKeyDiffs {
		switch d.Type {
		case FkAdd:
			result.AddedFKs = append(result.AddedFKs, d.FkName)
		case FkAlter:
			result.AlteredFKs = append(result.AlteredFKs, d.FkName)
		case FkDrop:
			result.DroppedFKs = append(result.DroppedFKs, d.FkName)
		}
	}
	result.PKChanged = diff.PKChanged

	if m.Config.DryRun {
		result.ExecutedSQLs = sqlStatements
		result.Success = true
		result.Changed = true
		result.Duration = time.Since(start)
		return result, nil
	}

	for _, sql := range sqlStatements {
		result.ExecutedSQLs = append(result.ExecutedSQLs, sql)
		if _, err := m.TargetDB.DB.Exec(sql); err != nil {
			result.Success = false
			result.Error = fmt.Sprintf("SQL execution failed: %v; SQL: %s", err, sql)
			result.Duration = time.Since(start)
			return result, fmt.Errorf("migrate %s: %w; SQL: %s", srcSchema.TableName, err, sql)
		}
	}

	result.Success = true
	result.Changed = true
	result.Duration = time.Since(start)
	return result, nil
}

func (m *Migrator) ComputeDiff(src, tgt *TableSchema) *TableDiff {
	diff := &TableDiff{TableName: src.TableName}

	srcColMap := make(map[string]Column)
	for _, c := range src.Columns {
		srcColMap[c.Name] = c
	}
	tgtColMap := make(map[string]Column)
	for _, c := range tgt.Columns {
		tgtColMap[c.Name] = c
	}

	sortedColNames := make([]string, 0, len(src.Columns)+len(tgt.Columns))
	seen := make(map[string]bool)
	for _, c := range src.Columns {
		if !seen[c.Name] {
			seen[c.Name] = true
			sortedColNames = append(sortedColNames, c.Name)
		}
	}
	for _, c := range tgt.Columns {
		if !seen[c.Name] {
			seen[c.Name] = true
			sortedColNames = append(sortedColNames, c.Name)
		}
	}
	sort.Strings(sortedColNames)

	for _, name := range sortedColNames {
		srcCol, srcOK := srcColMap[name]
		tgtCol, tgtOK := tgtColMap[name]
		switch {
		case srcOK && !tgtOK:
			sc := srcCol
			diff.ColumnDiffs = append(diff.ColumnDiffs, ColumnDiff{Type: ColAdd, ColumnName: name, After: &sc})
		case !srcOK && tgtOK:
			tc := tgtCol
			if !m.Config.SkipDropColumn {
				diff.ColumnDiffs = append(diff.ColumnDiffs, ColumnDiff{Type: ColDrop, ColumnName: name, Before: &tc})
			}
		case srcOK && tgtOK:
			if !columnsEqual(srcCol, tgtCol) {
				sc, tc := srcCol, tgtCol
				diff.ColumnDiffs = append(diff.ColumnDiffs, ColumnDiff{Type: ColAlter, ColumnName: name, Before: &tc, After: &sc})
			}
		}
	}

	srcIdxMap := make(map[string]Index)
	for _, idx := range src.Indexes {
		srcIdxMap[idx.Name] = idx
	}
	tgtIdxMap := make(map[string]Index)
	for _, idx := range tgt.Indexes {
		tgtIdxMap[idx.Name] = idx
	}

	idxNameSet := make(map[string]bool)
	for n := range srcIdxMap {
		idxNameSet[n] = true
	}
	for n := range tgtIdxMap {
		idxNameSet[n] = true
	}
	idxNames := make([]string, 0, len(idxNameSet))
	for n := range idxNameSet {
		idxNames = append(idxNames, n)
	}
	sort.Strings(idxNames)

	for _, name := range idxNames {
		srcIdx, srcOK := srcIdxMap[name]
		tgtIdx, tgtOK := tgtIdxMap[name]
		switch {
		case srcOK && !tgtOK:
			si := srcIdx
			diff.IndexDiffs = append(diff.IndexDiffs, IndexDiff{Type: IdxAdd, IndexName: name, After: &si})
		case !srcOK && tgtOK:
			if !m.Config.SkipDropIndex {
				ti := tgtIdx
				diff.IndexDiffs = append(diff.IndexDiffs, IndexDiff{Type: IdxDrop, IndexName: name, Before: &ti})
			}
		case srcOK && tgtOK:
			if !indexesEqual(srcIdx, tgtIdx) {
				si, ti := srcIdx, tgtIdx
				if !m.Config.SkipDropIndex {
					diff.IndexDiffs = append(diff.IndexDiffs, IndexDiff{Type: IdxDrop, IndexName: name, Before: &ti})
				}
				diff.IndexDiffs = append(diff.IndexDiffs, IndexDiff{Type: IdxAdd, IndexName: name, After: &si})
			}
		}
	}

	srcFkMap := make(map[string]ForeignKey)
	for _, fk := range src.ForeignKeys {
		srcFkMap[fk.Name] = fk
	}
	tgtFkMap := make(map[string]ForeignKey)
	for _, fk := range tgt.ForeignKeys {
		tgtFkMap[fk.Name] = fk
	}

	fkNameSet := make(map[string]bool)
	for n := range srcFkMap {
		fkNameSet[n] = true
	}
	for n := range tgtFkMap {
		fkNameSet[n] = true
	}
	fkNames := make([]string, 0, len(fkNameSet))
	for n := range fkNameSet {
		fkNames = append(fkNames, n)
	}
	sort.Strings(fkNames)

	for _, name := range fkNames {
		srcFk, srcOK := srcFkMap[name]
		tgtFk, tgtOK := tgtFkMap[name]
		switch {
		case srcOK && !tgtOK:
			sf := srcFk
			diff.ForeignKeyDiffs = append(diff.ForeignKeyDiffs, ForeignKeyDiff{Type: FkAdd, FkName: name, After: &sf})
		case !srcOK && tgtOK:
			if !m.Config.SkipDropForeignKey {
				tf := tgtFk
				diff.ForeignKeyDiffs = append(diff.ForeignKeyDiffs, ForeignKeyDiff{Type: FkDrop, FkName: name, Before: &tf})
			}
		case srcOK && tgtOK:
			if !foreignKeysEqual(srcFk, tgtFk) {
				sf, tf := srcFk, tgtFk
				if !m.Config.SkipDropForeignKey {
					diff.ForeignKeyDiffs = append(diff.ForeignKeyDiffs, ForeignKeyDiff{Type: FkDrop, FkName: name, Before: &tf})
				}
				diff.ForeignKeyDiffs = append(diff.ForeignKeyDiffs, ForeignKeyDiff{Type: FkAdd, FkName: name, After: &sf})
			}
		}
	}

	if !stringSliceEqual(src.PrimaryKey, tgt.PrimaryKey) {
		diff.PKChanged = true
		diff.OldPK = append([]string{}, tgt.PrimaryKey...)
		diff.NewPK = append([]string{}, src.PrimaryKey...)
	}

	diff.HasDiff = len(diff.ColumnDiffs) > 0 || len(diff.IndexDiffs) > 0 ||
		len(diff.ForeignKeyDiffs) > 0 || diff.PKChanged
	return diff
}

func (m *Migrator) GenerateMigrationSQLs(diff *TableDiff) []string {
	var sqls []string
	quoter := getQuoter(m.TargetDB.Type)
	tbl := diff.TableName
	tgtType := m.TargetDB.Type

	dropFks := make([]ForeignKeyDiff, 0)
	addFks := make([]ForeignKeyDiff, 0)
	dropIdxes := make([]IndexDiff, 0)
	addIdxes := make([]IndexDiff, 0)
	colAlters := make([]ColumnDiff, 0)
	colDrops := make([]ColumnDiff, 0)
	var pkAddDrop bool

	for _, d := range diff.ForeignKeyDiffs {
		if d.Type == FkDrop {
			dropFks = append(dropFks, d)
		} else if d.Type == FkAdd {
			addFks = append(addFks, d)
		}
	}
	for _, d := range diff.IndexDiffs {
		if d.Type == IdxDrop {
			dropIdxes = append(dropIdxes, d)
		} else if d.Type == IdxAdd {
			addIdxes = append(addIdxes, d)
		}
	}
	for _, d := range diff.ColumnDiffs {
		if d.Type == ColDrop {
			colDrops = append(colDrops, d)
		} else {
			colAlters = append(colAlters, d)
		}
	}

	for _, d := range dropFks {
		sqls = append(sqls, fmt.Sprintf("ALTER TABLE %s%s%s DROP FOREIGN KEY %s%s%s;",
			quoter, tbl, quoter, quoter, d.FkName, quoter))
	}

	if diff.PKChanged && len(diff.OldPK) > 0 {
		sqls = append(sqls, fmt.Sprintf("ALTER TABLE %s%s%s DROP PRIMARY KEY;",
			quoter, tbl, quoter))
		pkAddDrop = true
	}

	for _, d := range dropIdxes {
		if d.Before != nil && d.Before.IsPrimary {
			continue
		}
		if tgtType == "mysql" {
			sqls = append(sqls, fmt.Sprintf("ALTER TABLE %s%s%s DROP INDEX %s%s%s;",
				quoter, tbl, quoter, quoter, d.IndexName, quoter))
		} else {
			sqls = append(sqls, fmt.Sprintf("DROP INDEX %s%s%s;",
				quoter, d.IndexName, quoter))
		}
	}

	for _, d := range colDrops {
		sqls = append(sqls, fmt.Sprintf("ALTER TABLE %s%s%s DROP COLUMN %s%s%s;",
			quoter, tbl, quoter, quoter, d.ColumnName, quoter))
	}

	if len(colAlters) > 0 || diff.PKChanged {
		var alterParts []string
		for _, d := range colAlters {
			switch d.Type {
			case ColAdd:
				col := *d.After
				alterParts = append(alterParts, fmt.Sprintf("ADD COLUMN %s",
					m.columnDefinition(col, false)))
			case ColAlter:
				col := *d.After
				alterParts = append(alterParts, fmt.Sprintf("MODIFY COLUMN %s",
					m.columnDefinition(col, false)))
			}
		}
		if diff.PKChanged && len(diff.NewPK) > 0 && !pkAddDrop {
			pkAddDrop = true
		}
		if diff.PKChanged && len(diff.NewPK) > 0 {
			quotedPK := make([]string, len(diff.NewPK))
			for i, pk := range diff.NewPK {
				quotedPK[i] = fmt.Sprintf("%s%s%s", quoter, pk, quoter)
			}
			alterParts = append(alterParts, fmt.Sprintf("ADD PRIMARY KEY (%s)",
				strings.Join(quotedPK, ", ")))
		}
		if len(alterParts) > 0 {
			sql := fmt.Sprintf("ALTER TABLE %s%s%s\n  %s;",
				quoter, tbl, quoter, strings.Join(alterParts, ",\n  "))
			sqls = append(sqls, sql)
		} else if pkAddDrop && len(diff.NewPK) > 0 {
			quotedPK := make([]string, len(diff.NewPK))
			for i, pk := range diff.NewPK {
				quotedPK[i] = fmt.Sprintf("%s%s%s", quoter, pk, quoter)
			}
			sqls = append(sqls, fmt.Sprintf("ALTER TABLE %s%s%s ADD PRIMARY KEY (%s);",
				quoter, tbl, quoter, strings.Join(quotedPK, ", ")))
		}
	}

	for _, d := range addIdxes {
		if d.After != nil && d.After.IsPrimary {
			continue
		}
		idx := *d.After
		quotedCols := make([]string, len(idx.Columns))
		for i, c := range idx.Columns {
			quotedCols[i] = fmt.Sprintf("%s%s%s", quoter, c, quoter)
		}
		uniq := ""
		if idx.IsUnique {
			uniq = "UNIQUE "
		}
		sqls = append(sqls, fmt.Sprintf("CREATE %sINDEX %s%s%s ON %s%s%s (%s);",
			uniq, quoter, idx.Name, quoter, quoter, tbl, quoter,
			strings.Join(quotedCols, ", ")))
	}

	for _, d := range addFks {
		fk := *d.After
		quotedCols := make([]string, len(fk.Columns))
		for i, c := range fk.Columns {
			quotedCols[i] = fmt.Sprintf("%s%s%s", quoter, c, quoter)
		}
		quotedRefCols := make([]string, len(fk.RefColumns))
		for i, c := range fk.RefColumns {
			quotedRefCols[i] = fmt.Sprintf("%s%s%s", quoter, c, quoter)
		}
		sql := fmt.Sprintf("ALTER TABLE %s%s%s ADD CONSTRAINT %s%s%s FOREIGN KEY (%s) REFERENCES %s%s%s (%s)",
			quoter, tbl, quoter, quoter, fk.Name, quoter,
			strings.Join(quotedCols, ", "),
			quoter, fk.RefTable, quoter,
			strings.Join(quotedRefCols, ", "))
		if fk.OnDelete != "" {
			sql += fmt.Sprintf(" ON DELETE %s", fk.OnDelete)
		}
		if fk.OnUpdate != "" {
			sql += fmt.Sprintf(" ON UPDATE %s", fk.OnUpdate)
		}
		sql += ";"
		sqls = append(sqls, sql)
	}

	return sqls
}

func (m *Migrator) columnDefinition(col Column, forTable bool) string {
	tgtType := m.TargetDB.Type
	quoter := getQuoter(tgtType)
	colType := mapDataType(col.Type, m.SourceDB.Type, tgtType)
	def := fmt.Sprintf("%s%s%s %s", quoter, col.Name, quoter, colType)

	if !col.Nullable {
		def += " NOT NULL"
	}

	if col.DefaultValue != "" && !col.IsPrimaryKey {
		if tgtType == "postgres" {
			def += fmt.Sprintf(" DEFAULT %s", fixDefaultValueStatic(col.DefaultValue, m.SourceDB.Type))
		} else {
			def += fmt.Sprintf(" DEFAULT %s", col.DefaultValue)
		}
	}

	if col.Extra != "" && strings.Contains(strings.ToLower(col.Extra), "auto_increment") {
		switch tgtType {
		case "postgres":
			if strings.Contains(strings.ToLower(colType), "bigint") {
				def = fmt.Sprintf("%s%s%s BIGSERIAL", quoter, col.Name, quoter)
			} else {
				def = fmt.Sprintf("%s%s%s SERIAL", quoter, col.Name, quoter)
			}
		case "sqlite":
			if forTable {
				def += " PRIMARY KEY AUTOINCREMENT"
			}
		case "mysql":
			def += " AUTO_INCREMENT"
		}
	}

	if col.Comment != "" && tgtType == "mysql" {
		comment := strings.ReplaceAll(col.Comment, "'", "''")
		def += fmt.Sprintf(" COMMENT '%s'", comment)
	}
	return def
}

func fixDefaultValueStatic(val, srcDB string) string {
	val = strings.TrimSpace(val)
	if strings.HasPrefix(val, "'") && strings.HasSuffix(val, "'") {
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
	}
	if strings.Contains(lower, "(") {
		return val
	}
	if strings.ContainsAny(lower, "abcdefghijklmnopqrstuvwxyz") && lower != "null" {
		return fmt.Sprintf("'%s'", val)
	}
	return val
}

func columnsEqual(a, b Column) bool {
	if a.Name != b.Name {
		return false
	}
	if normalizeType(a.Type) != normalizeType(b.Type) {
		return false
	}
	if a.Nullable != b.Nullable {
		return false
	}
	if cleanDefault(a.DefaultValue) != cleanDefault(b.DefaultValue) {
		return false
	}
	if a.IsPrimaryKey != b.IsPrimaryKey {
		return false
	}
	if a.Unsigned != b.Unsigned {
		return false
	}
	return true
}

func normalizeType(t string) string {
	t = strings.ToLower(strings.TrimSpace(t))
	t = strings.ReplaceAll(t, " ", "")
	return t
}

func cleanDefault(d string) string {
	d = strings.TrimSpace(d)
	if strings.HasPrefix(d, "'") && strings.HasSuffix(d, "'") && len(d) >= 2 {
		d = d[1 : len(d)-1]
	}
	if strings.ToLower(d) == "null" {
		return ""
	}
	return d
}

func indexesEqual(a, b Index) bool {
	if a.Name != b.Name {
		return false
	}
	if a.IsUnique != b.IsUnique {
		return false
	}
	if a.IsPrimary != b.IsPrimary {
		return false
	}
	if len(a.Columns) != len(b.Columns) {
		return false
	}
	for i := range a.Columns {
		if a.Columns[i] != b.Columns[i] {
			return false
		}
	}
	return true
}

func foreignKeysEqual(a, b ForeignKey) bool {
	if a.Name != b.Name {
		return false
	}
	if a.RefTable != b.RefTable {
		return false
	}
	if len(a.Columns) != len(b.Columns) || len(a.RefColumns) != len(b.RefColumns) {
		return false
	}
	for i := range a.Columns {
		if a.Columns[i] != b.Columns[i] {
			return false
		}
	}
	for i := range a.RefColumns {
		if a.RefColumns[i] != b.RefColumns[i] {
			return false
		}
	}
	return true
}

func stringSliceEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func (m *Migrator) backupSchemaBefore(tgtSchema *TableSchema, backupDir string) (*SchemaBackup, error) {
	if err := os.MkdirAll(backupDir, 0755); err != nil {
		return nil, fmt.Errorf("create backup dir: %w", err)
	}
	ts := time.Now().Format("20060102_150405")
	baseName := fmt.Sprintf("schema_backup_%s_%s", tgtSchema.TableName, ts)
	jsonPath := filepath.Join(backupDir, baseName+".json")
	zipPath := filepath.Join(backupDir, baseName+".zip")

	backup := &SchemaBackup{
		TableName:  tgtSchema.TableName,
		BackupTime: time.Now(),
		Before:     tgtSchema,
		BackupFile: zipPath,
	}

	data, err := json.MarshalIndent(backup, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(jsonPath, data, 0644); err != nil {
		return nil, err
	}

	if err := compressToZip(jsonPath, zipPath); err != nil {
		_ = os.Remove(jsonPath)
		return nil, fmt.Errorf("compress backup: %w", err)
	}
	_ = os.Remove(jsonPath)
	return backup, nil
}

func (m *Migrator) appendBackupAfter(backup *SchemaBackup) error {
	if backup == nil || backup.BackupFile == "" {
		return nil
	}
	jsonPath := strings.TrimSuffix(backup.BackupFile, ".zip") + ".json"
	if err := extractFromZip(backup.BackupFile, jsonPath); err != nil {
		return err
	}
	data, err := os.ReadFile(jsonPath)
	if err != nil {
		return err
	}
	var sb SchemaBackup
	if err := json.Unmarshal(data, &sb); err != nil {
		_ = os.Remove(jsonPath)
		return err
	}
	sb.After = backup.After
	newData, err := json.MarshalIndent(sb, "", "  ")
	if err != nil {
		_ = os.Remove(jsonPath)
		return err
	}
	if err := os.WriteFile(jsonPath, newData, 0644); err != nil {
		_ = os.Remove(jsonPath)
		return err
	}
	zipPath := backup.BackupFile
	_ = os.Remove(zipPath)
	if err := compressToZip(jsonPath, zipPath); err != nil {
		_ = os.Remove(jsonPath)
		return err
	}
	_ = os.Remove(jsonPath)
	return nil
}

func compressToZip(srcFile, zipFile string) error {
	f, err := os.Create(zipFile)
	if err != nil {
		return err
	}
	defer f.Close()
	w := zip.NewWriter(f)
	defer w.Close()
	in, err := os.Open(srcFile)
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	header, err := zip.FileInfoHeader(info)
	if err != nil {
		return err
	}
	header.Name = filepath.Base(srcFile)
	header.Method = zip.Deflate
	fw, err := w.CreateHeader(header)
	if err != nil {
		return err
	}
	_, err = io.Copy(fw, in)
	return err
}

func extractFromZip(zipFile, dstFile string) error {
	r, err := zip.OpenReader(zipFile)
	if err != nil {
		return err
	}
	defer r.Close()
	if len(r.File) == 0 {
		return fmt.Errorf("empty zip: %s", zipFile)
	}
	f := r.File[0]
	rc, err := f.Open()
	if err != nil {
		return err
	}
	defer rc.Close()
	out, err := os.Create(dstFile)
	if err != nil {
		return err
	}
	defer out.Close()
	_, err = io.Copy(out, rc)
	return err
}
