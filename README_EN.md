# open-dts

[![中文](https://img.shields.io/badge/README-中文-red)](README.md)

**Open Database Transmission Service** — An open-source data migration tool written in Go, supporting schema sync, data sync, consistency verification, and auto-repair across multiple database engines.

## Features

- ✅ **Config-Driven** — JSON config file defines source and target databases
- ✅ **Multi-Database** — MySQL, PostgreSQL, SQLite
- ✅ **Cross-Engine Migration** — Different types supported (e.g. MySQL → PostgreSQL)
- ✅ **Schema Synchronization** — Tables, indexes, primary keys, foreign keys
- ✅ **Postgres Enum Sync** — `CREATE TYPE ... AS ENUM` custom types automatically replicated
- ✅ **Data Synchronization** — Batch-import with UPSERT / conflict handling
- ✅ **Consistency Verification** — Post-sync row-level consistency check
- ✅ **Auto Repair** — Insert missing / update inconsistent / delete extra rows
- ✅ **Task Management** — SQLite-backed progress + config snapshots at project root
- ✅ **Resume on Failure** — `dts -resume <taskID>` picks up where it stopped
- ✅ **Migration Report** — Console summary + JSON file per run
- ✅ **Flexible Config** — include / exclude tables, batch size, workers, etc.

## Directory Layout

```
open-dts/
├── main.go                        # Entry point
├── go.mod / go.sum                # Go modules
├── syncTask.sqlite.db             # SQLite task store (auto-created at runtime in project root)
├── internal/
│   ├── config/                    # Config struct + loader
│   ├── database/                  # DB connection + table listing
│   ├── dump/                      # SQL export / import
│   ├── schema/                    # Schema sync, migration, enum sync
│   │   ├── extractor.go           # Reads source schema (ARRAY, enums)
│   │   ├── synchronizer.go        # Aligns target schema (default-value fixes)
│   │   ├── migrator.go            # ALTER TABLE executor
│   │   └── typesync.go            # Postgres enum type replication
│   ├── sync/                      # Batch data sync + UPSERT
│   ├── verify/                    # Consistency check + diff analysis
│   ├── repair/                    # Auto-repair inconsistent rows
│   ├── report/                    # Console + JSON report writer
│   └── task/                      # SQLite task management
│       ├── task.go                # Task struct + NewTask / OpenTaskForResume
│       ├── store.go               # SQLite persistence layer (WAL mode, task_id isolation)
│       └── store_test.go          # Unit tests (13/13 PASS)
├── configs/                       # Sample configs
│   ├── postgres_to_postgres.json
│   ├── mysql_to_postgres.json
│   ├── postgres_to_mysql.json
│   ├── mysql_to_mysql.json
│   └── sqlite_to_sqlite.json
└── syncConfig.json.example        # Local config template (with `name` alias example)
```

## Quick Start

### 1. Build

```bash
cd open-dts
go mod tidy
go build -o dts .            # macOS / Linux
go build -o dts.exe .        # Windows
```

### 2. Prepare Config

Copy `syncConfig.json.example` or one of `configs/*.json`, edit with your DB credentials:

```json
{
  "name": "Prod → Test full sync",
  "source": {
    "type": "postgres",
    "host": "localhost",
    "port": 5432,
    "user": "postgres",
    "password": "your_password",
    "database": "aidrama",
    "ssl_mode": "disable"
  },
  "target": {
    "type": "postgres",
    "host": "localhost",
    "port": 5432,
    "user": "postgres",
    "password": "your_password",
    "database": "ai3",
    "ssl_mode": "disable"
  },
  "batch_size": 1000,
  "workers": 4,
  "auto_repair": true
}
```

> `name` is optional — a human-readable alias shown in logs / reports / SQLite. Falls back to `type://host:port/db` when omitted.

### 3. Run

```bash
# Start a new task (auto-creates syncTask.sqlite.db at project root)
dts -config syncConfig.json

# Resume an interrupted task (loads config from SQLite, skips successful tables)
dts -resume dts_20261215_183749_175478
```

## CLI Flags

| Flag | Description |
|------|-------------|
| `-config <path>` | Start a new sync task from this JSON config |
| `-resume <taskID>` | Resume an existing task. Config is read from SQLite, not the current config file |

The two modes are **mutually exclusive**.

## Config Reference

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `name` | string | no | Human-readable alias for logs / reports. Default: auto-generated `type://host:port/db` |
| `source` | object | yes | Source database |
| `source.type` | string | yes | `mysql` / `postgres` / `sqlite` |
| `source.host` | string | no | Host (not needed for SQLite) |
| `source.port` | int | no | MySQL default 3306, Postgres default 5432 |
| `source.user` | string | no | Username (not needed for SQLite) |
| `source.password` | string | no | Password (not needed for SQLite) |
| `source.database` | string | no | DB name (not needed for SQLite) |
| `source.ssl_mode` | string | no | Default `disable` |
| `source.file` | string | no | SQLite file path (required for SQLite) |
| `target` | object | yes | Target database — same fields as source |
| `include_tables` | array | no | Explicit table list. Empty = sync all |
| `exclude_tables` | array | no | Tables to exclude |
| `batch_size` | int | no | Rows per batch, default 1000 |
| `workers` | int | no | Concurrent workers, default 4 |
| `skip_schema_sync` | bool | no | Default false |
| `skip_data_sync` | bool | no | Default false |
| `skip_verify` | bool | no | Default false |
| `auto_repair` | bool | no | Auto-fix inconsistent rows, default true |
| `report_file` | string | no | JSON report path. Default: `tasks/<taskID>/migration_report.json` |
| `schema_migrate.enable_alter_existing` | bool | no | ALTER existing tables, default true |
| `schema_migrate.skip_drop_column` | bool | no | Default true |
| `schema_migrate.skip_drop_index` | bool | no | Default true |
| `schema_migrate.skip_drop_foreign_key` | bool | no | Default true |
| `schema_migrate.dry_run` | bool | no | Print DDL only, no execute. Default false |
| `schema_migrate.backup_dir` | string | no | Default: `tasks/<taskID>/schema/` |

## Task Management — `syncTask.sqlite.db`

A single global SQLite file at the project root (**auto-created on first run**). WAL mode. All task progress, config snapshots, and logs live here, keyed by `task_id`.

### Schema

**`task`** — one row per task

| Column | Type | Description |
|--------|------|-------------|
| `task_id` | TEXT PK | `dts_YYYYMMDD_HHMMSS_NNNNNN` |
| `task_dir` | TEXT | `tasks/<taskID>/` |
| `status` | TEXT | `running` / `success` / `partial` / `failed` |
| `config_json` | TEXT | **Full config JSON snapshot** — deserialized by `-resume` |
| `config_hash` | TEXT | SHA256 of `config_json`, for change detection |
| `config_path` | TEXT | Original config file path |
| `total_tables` | INTEGER | Number of tables in this task |
| `start_time` / `end_time` | TEXT | RFC3339 timestamps |
| `error_log` | TEXT | Task-level error log |

**`task_table`** — one row per task × table

| Column | Type | Description |
|--------|------|-------------|
| `task_id` + `table_name` | UNIQUE | Composite key |
| `status` | TEXT | `pending` / `running` / `success` / `failed` |
| `config_hash` | TEXT | Config hash at execution time |
| `total_rows` | INTEGER | Source-side row count |
| `success_rows` | INTEGER | Successfully imported |
| `failed_rows` | INTEGER | Failed |
| `start_time` / `end_time` | TEXT | RFC3339 |
| `error_log` | TEXT | Per-table error log |

### Resume Workflow

```
dts -config syncConfig.json          # New task → inserts task + task_table (all pending)
  ↓
Each table → StartTable → FinishTable writes back status
  ↓
Interrupt (power off / Ctrl-C) → SQLite keeps pending / running rows
  ↓
dts -resume dts_20261215_183749_175478
  ├─ Deserializes config from SQLite's config_json (immune to external file changes)
  ├─ Skips tables with status = success
  └─ Re-runs only pending / running / failed
```

## Execution Flow

```
1. Load config
2. Connect source + target
3. List tables → filter by include_tables / exclude_tables → write to SQLite
4. Postgres enum sync (PG→PG only)
   ├─ Extract custom types from pg_type / pg_enum
   ├─ CREATE TYPE ... AS ENUM if missing on target
   └─ ALTER TYPE ... ADD VALUE ... if partially present
5. Per-table loop
   ├─ [1] Sync schema (indexes, PKs, FKs, ARRAY, enum references)
   ├─ [2] Batch export to SQL file + import (UPSERT)
   ├─ [3] Verify consistency (missing / extra / inconsistent)
   └─ [4] Auto-repair if enabled
       Each table → FinishTable writes back to SQLite
6. Generate reports
   ├─ Console summary
   ├─ tasks/<taskID>/migration_report.json
   └─ task-level MarkTaskDone in SQLite
```

## Postgres Enum Sync Strategy

| Scenario | Handling |
|----------|----------|
| Type missing on target | `DROP TYPE IF EXISTS` + `CREATE TYPE ... AS ENUM (...)` |
| Target has it but fewer values | `ALTER TYPE ... ADD VALUE 'xxx' AFTER 'yyy'` appends in source order |
| Target has extra values | **Preserved, never deleted** (PG has no `DROP VALUE`, avoid breaking target data) |
| Both sides identical | Skip |

Enum sync runs **before** table processing so `CREATE TABLE` statements that reference custom enum types succeed.

## Type Mapping

| MySQL | PostgreSQL | SQLite |
|-------|-----------|--------|
| TINYINT(1) | BOOLEAN | INTEGER |
| TINYINT / SMALLINT | SMALLINT | INTEGER |
| INT / INTEGER | INTEGER | INTEGER |
| BIGINT | BIGINT | INTEGER |
| FLOAT | REAL | REAL |
| DOUBLE | DOUBLE PRECISION | REAL |
| DECIMAL(M,N) | DECIMAL(M,N) | REAL |
| CHAR(N) | CHAR(N) | TEXT |
| VARCHAR(N) | VARCHAR(N) | TEXT |
| TEXT / MEDIUMTEXT / LONGTEXT | TEXT | TEXT |
| BLOB / LONGBLOB / BINARY | BYTEA | BLOB |
| DATE | DATE | TEXT |
| DATETIME / TIMESTAMP | TIMESTAMP | TEXT |
| JSON | JSONB | TEXT |
| ENUM / SET | **Custom enum sync** | TEXT |

## Console Output Example

```
========================================
       Go Data Migration Tool (DTS)
========================================
Task: aidrama local sync (aidrama → ai3)
Source: aidrama
Target: ai3
  ✓ aidrama connected
  ✓ ai3 connected
========================================

> Step 1/5: Connect databases...
> Initialize migration task...
  ✓ Task ID: dts_20261215_183749_175478
  ✓ Task dir: tasks/dts_20261215_183749_175478
  ✓ SQLite: syncTask.sqlite.db
  ✓ Config hash: 223f92daf1c3f10b...

> Step 3/5: Sync Postgres enum types...
  ✓ Enum sync done: created 3

> Processing table [1/109]: users
  - Schema sync... OK
  - Data sync... OK (3 rows imported, 1.5ms)
  - Verify... OK (fully consistent)

...

========================================
 Done! Task ID: dts_20261215_183749_175478
 Task dir: tasks/dts_20261215_183749_175478
 SQLite: syncTask.sqlite.db
========================================
```

## Notes

1. **Permissions** — Source needs SELECT; target needs CREATE / ALTER / INSERT / UPDATE / DELETE / DROP.
2. **SQLite task store** — `syncTask.sqlite.db` at project root grows with each run. SQLite files are small (~84 KB for a 109-table task); archive or delete old ones as needed.
3. **Config isolation** — `-resume` reads config from SQLite **not** the current config file. This guarantees resume works even after the config file has been edited or deleted.
4. **Postgres enums** — Once `ALTER TYPE ADD VALUE` succeeds, the value cannot be removed. Extra values on the target are always preserved.
5. **Cross-engine migration** — Type conversions may have precision loss (e.g. MySQL FLOAT → PG REAL).
6. **Foreign keys** — Consider disabling FK constraints on the target before starting, or syncing tables in dependency order.
7. **ARRAY types** — Postgres `ARRAY` is auto-converted to the correct `element[]` syntax.

## Troubleshooting

| Issue | Solution |
|-------|----------|
| `failed to ping database` | Check host, port, credentials, network reachability |
| `unsupported database type` | Must be `mysql`, `postgres`, or `sqlite` |
| `table already exists` | Drop it manually, or set `skip_schema_sync: true` |
| `cannot update without primary key` | Add a primary key to the source table |
| Postgres `syntax error near 'ARRAY'` | Fixed — upgrade to latest version |
| Postgres `DEFAULT ''xxx'::text'` syntax error | Fixed — upgrade to latest version |
| `pq: there is no unique or exclusion constraint matching the ON CONFLICT` | Fixed — upgrade to latest version |
| Resume still runs tables marked success | Check `status` column in `syncTask.sqlite.db` → `task_table` |
| View historical tasks | Open `syncTask.sqlite.db` with any SQLite client, query `task` and `task_table` |

## License

MIT License
