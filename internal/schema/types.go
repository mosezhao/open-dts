package schema

type Column struct {
	Name         string
	Type         string
	Nullable     bool
	DefaultValue string
	IsPrimaryKey bool
	IsUnique     bool
	Comment      string
	Extra        string
	Length       int
	Precision    int
	Scale        int
	Unsigned     bool
}

type Index struct {
	Name      string
	Columns   []string
	IsUnique  bool
	IsPrimary bool
}

type ForeignKey struct {
	Name       string
	Columns    []string
	RefTable   string
	RefColumns []string
	OnDelete   string
	OnUpdate   string
}

type TableSchema struct {
	TableName   string
	Columns     []Column
	Indexes     []Index
	ForeignKeys []ForeignKey
	PrimaryKey  []string
	Comment     string
}

type SchemaSyncResult struct {
	TableName          string
	Success            bool
	Error              string
	CreatedTable       bool
	AlteredColumns     []string
	CreatedIndexes     []string
	AlteredTable       bool
	BackupPath         string
	AddedColumns       []string
	DroppedColumns     []string
	AddedIndexes       []string
	DroppedIndexes     []string
	AddedForeignKeys   []string
	DroppedForeignKeys []string
	PKChanged          bool
	ExecutedSQLs       []string
	MigrateDuration    int64
}
