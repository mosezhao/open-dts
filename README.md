# open-dts

[English](README_EN.md) · 中文

Open Database Transmission Service · 开源数据迁移系统

一个功能完整的 Go 语言数据迁移工具，支持多种数据库之间的结构同步、数据同步、一致性验证和自动修复。

## 功能特性

- ✅ **配置化驱动**：通过 JSON 配置文件提交来源与目标数据库配置
- ✅ **多数据库支持**：支持 MySQL、PostgreSQL、SQLite 三种数据库
- ✅ **跨库迁移**：支持不同类型数据库之间的数据迁移（如 MySQL → PostgreSQL）
- ✅ **表结构同步**：自动同步所有数据表的表结构、索引、主键、外键
- ✅ **Postgres 枚举同步**：源库自定义类型（`CREATE TYPE ... AS ENUM`）自动同步到目标库
- ✅ **数据同步**：按批次高效同步全量数据，支持 UPSERT（冲突处理）、主键缺失降级处理
- ✅ **一致性验证**：同步后验证源与目标数据的一致性
- ✅ **自动修复**：对不一致的数据自动进行修正（插入缺失、更新错误、删除冗余）
- ✅ **任务管理**：SQLite 持久化任务进度与配置快照，支持断电 / 中断后续跑
- ✅ **断点续跑**：`dts -resume <taskID>` 从 SQLite 读配置，跳过已成功的表，只重跑未完成的
- ✅ **迁移报告**：输出详细的控制台报告和 JSON 格式报告文件
- ✅ **灵活配置**：支持指定包含 / 排除表、批量大小等参数

## 目录结构

```
open-dts/
├── main.go                        # 程序主入口
├── go.mod / go.sum                # Go 模块文件
├── cmd/gendb/main.go              # SQLite 演示数据生成器
├── internal/
│   ├── config/                    # 配置结构与加载校验
│   ├── database/                  # 数据库连接与表列表获取
│   ├── dump/                      # 表数据导出 SQL 文件与目标端导入
│   ├── schema/                    # 表结构提取、同步、迁移与 PG 枚举同步
│   ├── sync/                      # 批量数据同步与 UPSERT
│   ├── verify/                    # 数据校验与差异分析
│   ├── repair/                    # 自动修复数据不一致
│   ├── report/                    # 控制台与 JSON 报告
│   └── task/                      # SQLite 任务管理、配置快照与断点续跑
├── configs/                       # 各数据库组合的配置示例
├── test/
│   ├── sqlite_test_config.json    # 开箱即用的 SQLite 演示配置
│   ├── test-source-sqlite.db      # 演示源库，由 gendb 生成，不提交 Git
│   └── test-target-sqlite.db      # 演示目标库，由 gendb 生成，不提交 Git
├── tasks/<taskID>/                # 每次运行生成的表结构、SQL 与报告
├── syncTask.sqlite.db             # 全局任务库，运行时自动创建，不提交 Git
└── syncConfig.json.example        # 本地配置模板（含 name 别名示例）
```

## 快速开始

### 1. 编译构建

需要 Go 1.26 或更高版本。SQLite 驱动使用 CGO，本机还需可用的 C 编译器，并保持 `CGO_ENABLED=1`。

```bash
cd open-dts
go mod download
go build -o dts .            # macOS / Linux
go build -o dts.exe .        # Windows
```

### 2. 准备配置文件

复制 `syncConfig.json.example` 或 `configs/` 下的示例，修改为你自己的数据库连接信息：

```json
{
  "name": "MySQL 示例同步 (source_db → target_db)",
  "source": {
    "name": "源库 (source_db)",
    "type": "mysql",
    "host": "localhost",
    "port": 3306,
    "user": "root",
    "password": "your_password",
    "database": "source_db",
    "ssl_mode": "disable"
  },
  "target": {
    "name": "目标库 (target_db)",
    "type": "mysql",
    "host": "localhost",
    "port": 3306,
    "user": "root",
    "password": "your_password",
    "database": "target_db",
    "ssl_mode": "disable"
  },
  "exclude_tables": [],
  "batch_size": 1000,
  "workers": 4,
  "skip_schema_sync": false,
  "skip_data_sync": false,
  "skip_verify": false,
  "auto_repair": false
}

```

> `name` 字段可选，用于日志和报告显示人类可读的任务别名，缺省时显示“数据同步”。
> `source.name` / `target.name` 是数据库别名；未填写时按 `type://host:port/database` 生成显示名。

### 3. 运行迁移

```bash
# 新建任务（会自动在根目录生成 syncTask.sqlite.db）
./dts -config syncConfig.json

# 断点续跑（从 SQLite 读配置，跳过已成功的表）
./dts -resume dts_20261215_183749_175478
```

### 4. SQLite 演示（无需外部数据库）

演示配置已提交，但体积较大的 `.db` 文件不提交 Git。请先在项目根目录生成演示库，再执行迁移：

```bash
# 1. 生成源库与目标库（会覆盖已有的同名演示库）
go run ./cmd/gendb -out test

# 2. 执行 small_data 10 万行 + large_data 100 万行迁移
go run . -config test/sqlite_test_config.json
```

| 文件 | 内容 |
|------|------|
| `test/test-source-sqlite.db` | 约 245 MB；`small_data` 10 万行，`large_data` 100 万行 |
| `test/test-target-sqlite.db` | 与源库结构相同的空库 |

演示配置默认执行表结构和数据同步，`skip_verify` 为 `true`、`auto_repair` 为 `false`。如需观察验证与修复流程，可修改 `test/sqlite_test_config.json`。

> 注意：`gendb` 会删除并重建两个演示数据库。需要保留演示目标库中的数据时，请先备份。

## 命令行参数

| 参数 | 说明 |
|------|------|
| `-config <path>` | 新建同步任务，指定 JSON 配置文件路径 |
| `-resume <taskID>` | 重跑未完成的任务。配置从 SQLite 读入，不依赖当前 config 文件 |

两种模式互斥：**二选一**。

## 配置文件说明

| 字段 | 类型 | 必填 | 说明 |
|------|------|------|------|
| `name` | string | 否 | 任务别名，日志 / 报告显示用，默认“数据同步” |
| `source` | object | 是 | 源数据库配置 |
| `source.type` | string | 是 | `mysql` / `postgres` / `sqlite` |
| `source.name` | string | 否 | 源库显示别名；目标库也支持同名字段 |
| `source.host` | string | 否 | 主机地址（SQLite 不需要） |
| `source.port` | int | 否 | MySQL 默认 3306，PG 默认 5432 |
| `source.user` | string | 否 | 用户名（SQLite 不需要） |
| `source.password` | string | 否 | 密码（SQLite 不需要） |
| `source.database` | string | 否 | 数据库名（SQLite 不需要） |
| `source.ssl_mode` | string | 否 | 默认 `disable` |
| `source.file` | string | 否 | SQLite 数据库文件路径（SQLite 时必填） |
| `target` | object | 是 | 目标数据库配置，字段同 source |
| `include_tables` | array | 否 | 仅同步指定表；留空同步所有，不能与 `exclude_tables` 同时使用 |
| `exclude_tables` | array | 否 | 排除指定表，不能与 `include_tables` 同时使用 |
| `batch_size` | int | 否 | 每批同步行数，默认 1000 |
| `workers` | int | 否 | 预留并发参数，默认 4；当前版本逐表串行执行，该值不控制同步并发 |
| `skip_schema_sync` | bool | 否 | 跳过结构同步，默认 false |
| `skip_data_sync` | bool | 否 | 跳过数据同步，默认 false |
| `skip_verify` | bool | 否 | 跳过一致性验证，默认 false |
| `auto_repair` | bool | 否 | 验证不一致时自动修复，默认 false |
| `report_file` | string | 否 | 额外报告输出路径，默认 `migration_report.json`；任务目录下始终另存一份 |
| `schema_migrate.enable_alter_existing` | bool | 否 | 对已存在表执行 ALTER TABLE，默认 false |
| `schema_migrate.skip_drop_column` | bool | 否 | 跳过删除列，默认 false |
| `schema_migrate.skip_drop_index` | bool | 否 | 跳过删除索引，默认 false |
| `schema_migrate.skip_drop_foreign_key` | bool | 否 | 跳过删除外键，默认 false |
| `schema_migrate.dry_run` | bool | 否 | 只打印 DDL 不执行，默认 false |
| `schema_migrate.backup_dir` | string | 否 | 备份目录，默认任务目录下 `schema/` |

## 任务管理：SQLite `syncTask.sqlite.db`

程序根目录下的全局 SQLite 文件（**首次运行自动创建**），WAL 模式，所有任务的配置快照、进度、日志统一存放，靠 `task_id` 字段隔离。

### 表结构

**`task`**（每任务一行）

| 列 | 类型 | 说明 |
|----|------|------|
| `task_id` | TEXT PK | 任务号，格式 `dts_YYYYMMDD_HHMMSS_NNNNNN` |
| `task_dir` | TEXT | 任务目录路径 `tasks/<taskID>/` |
| `status` | TEXT | `running` / `success` / `partial` / `failed` |
| `config_json` | TEXT | **完整配置 JSON 快照**（断点续跑时反序列化用） |
| `config_hash` | TEXT | SHA256，用于比对配置是否变动 |
| `config_path` | TEXT | 原配置文件路径 |
| `total_tables` | INTEGER | 涉及表数量 |
| `start_time` / `end_time` | TEXT | RFC3339 时间戳 |
| `error_log` | TEXT | 任务级错误日志 |

**`task_table`**（每任务×每表一行）

| 列 | 类型 | 说明 |
|----|------|------|
| `task_id` + `table_name` | UNIQUE | 联合主键 |
| `status` | TEXT | `pending` / `running` / `success` / `failed` |
| `config_hash` | TEXT | 执行当时的配置哈希 |
| `total_rows` | INTEGER | 源端涉及行数 |
| `success_rows` | INTEGER | 成功导入行数 |
| `failed_rows` | INTEGER | 失败行数 |
| `start_time` / `end_time` | TEXT | RFC3339 时间戳 |
| `error_log` | TEXT | 表级错误日志 |

### 断点续跑工作流

```
dts -config syncConfig.json          # 新建任务 → SQLite 写入 task + task_table 执行记录
  ↓
逐表执行 → 每张表 StartTable → FinishTable 写回状态
  ↓
中途断电 / Ctrl-C → SQLite 中 pending / running 的表可重跑
  ↓
dts -resume dts_20261215_183749_175478
  ├─ 从 SQLite 的 config_json 反序列化配置（不受外部文件变动影响）
  ├─ 跳过 status = success 的表
  └─ 只重跑 pending / running / failed
```

## 执行流程

```
1. 加载配置
   ├─ 读取 JSON 配置文件
   └─ 校验配置正确性

2. 连接数据库
   ├─ 连接源数据库
   └─ 连接目标数据库

3. 获取表列表
   ├─ 根据 include_tables / exclude_tables 过滤
   └─ 确定最终同步的表清单 → 写入 SQLite task_table 执行记录

4. Postgres 枚举同步（仅 PG→PG）
   ├─ 从 pg_type / pg_enum 提取自定义类型
   ├─ 目标库不存在 → CREATE TYPE ... AS ENUM
   └─ 目标库有但值不全 → ALTER TYPE ... ADD VALUE ...

5. 逐表处理 (foreach table in tables)
   ├─ [步骤1] 同步表结构（索引、主键、外键、ARRAY、枚举引用正确处理）
   ├─ [步骤2] 批量导出 SQL 文件 + 导入（UPSERT 模式）
   ├─ [步骤3] 验证数据一致性（缺失 / 多余 / 字段不一致）
   └─ [步骤4] 自动修复数据（如有配置）
       每张表结束后 → FinishTable 写回 SQLite

6. 生成报告
   ├─ 控制台输出：汇总统计 + 各表详情
   ├─ JSON 文件：任务目录下 migration_report.json
   └─ SQLite：MarkTaskDone 更新任务级状态
```

## Postgres 枚举同步策略

| 场景 | 处理 |
|------|------|
| 目标库完全没有该枚举 | `DROP TYPE IF EXISTS` + `CREATE TYPE ... AS ENUM (...)` |
| 目标库有但值不全（只增） | `ALTER TYPE ... ADD VALUE 'xxx' AFTER 'yyy'` 按源顺序追加 |
| 目标库有额外值 | **保留不删**（PG 不支持 DROP VALUE，防止破坏目标已有数据） |
| 两边一致 | 跳过不执行 |

枚举同步在逐表处理 **之前** 完成——这样 `tasks` / `workflows` 等引用自定义枚举的表在 CREATE TABLE 时类型已存在。

## 支持的数据库类型映射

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
| ENUM / SET | **自动同步自定义枚举** | TEXT |

## 输出报告示例

### 控制台输出

```
========================================
       Go 数据迁移工具 (DTS)
========================================
任务名: aidrama 本地同步 (aidrama → ai3)
源数据库: aidrama (生产导出源)
目标数据库: ai3 (迁移目标)
  ✓ aidrama (生产导出源) 连接成功
  ✓ ai3 (迁移目标) 连接成功
========================================

> 步骤 1/5: 连接数据库...
> 初始化迁移任务...
  ✓ 任务号: dts_20261215_183749_175478
  ✓ 任务目录: tasks/dts_20261215_183749_175478
  ✓ SQLite: syncTask.sqlite.db
  ✓ 配置哈希: 223f92daf1c3f10b...

> 步骤 3/5: 同步 Postgres 枚举类型...
  ✓ 枚举同步成功: 新建 3
    DDL: DROP TYPE IF EXISTS "task_event_type"; CREATE TYPE ...
    DDL: DROP TYPE IF EXISTS "task_status"; CREATE TYPE ...
    DDL: DROP TYPE IF EXISTS "workflow_status"; CREATE TYPE ...

> 正在处理表 [1/109]: users
  - 同步表结构... 成功 (已存在,结构一致)
  - 同步表数据... 成功 (共 3 行, 导入 3 行, 耗时 1.5ms)
  - 验证数据一致性... 成功 (完全一致, 耗时 500µs)

...

========================================
 迁移完成！任务号: dts_20261215_183749_175478
 任务目录: tasks/dts_20261215_183749_175478
 SQLite: syncTask.sqlite.db
========================================
```

### JSON 报告文件

```json
{
  "start_time": "2026-12-15T18:37:49+08:00",
  "end_time":   "2026-12-15T18:37:53+08:00",
  "duration":   "4.30s",
  "task_id":    "dts_20261215_183749_175478",
  "task_dir":   "tasks/dts_20261215_183749_175478",
  "source_database": "postgres:aidrama",
  "target_database": "postgres:ai3",
  "total_tables": 109,
  "success_tables": 109,
  "failed_tables": 0,
  "overall_status": "success"
}
```

## 注意事项

1. **权限要求**：源数据库账户需要 SELECT 权限；目标数据库需要 CREATE、ALTER、INSERT、UPDATE、DELETE、DROP 等 DDL/DML 权限。MySQL / PostgreSQL 的目标数据库本身需预先创建。
2. **先备份目标库**：结构同步和数据修复会修改目标库。重要数据请先备份；变更已有表时可先启用 `schema_migrate.dry_run` 检查 DDL。
3. **SQLite 任务库**：根目录 `syncTask.sqlite.db` 会随每次运行读写、增长。建议定期归档旧任务。
4. **凭据保护**：`task.config_json` 保存完整配置快照，其中包含数据库密码等敏感信息。请限制任务库文件权限，不要提交到 Git 或对外分发。
5. **配置隔离**：`-resume` 从 SQLite 读配置，**不依赖**当前工作目录下的 config 文件。这保证了断点续跑不受外部配置改动影响。
6. **续跑位置**：请在原项目根目录执行 `-resume`，并保留对应的 `tasks/<taskID>/` 目录。SQLite 文件路径和任务目录均相对于启动时的工作目录。
7. **Postgres 枚举**：自定义枚举值一旦 `ADD VALUE` 就无法回退。目标库若已有额外值会被原样保留，不会被源覆盖删除。
8. **跨库注意**：跨数据库类型迁移时，数据类型按映射表转换，可能存在精度损失（如 MySQL FLOAT → PG REAL）。
9. **外键约束**：建议先在目标端禁用外键约束完成同步后再启用，或确保表按依赖顺序同步。
10. **事务处理**：数据同步按批次提交事务，遇到中断可重跑；UPSERT 机制保证幂等。
11. **ARRAY 类型**：Postgres `ARRAY` 类型自动识别并正确生成 `element[]` 语法。

## 验证与测试

```bash
# 运行全部 Go 单元测试
go test ./...

# 运行静态检查
go vet ./...
```

## 故障排查

| 问题 | 解决方案 |
|------|----------|
| `failed to ping database` | 检查主机地址、端口、用户名、密码，确保网络连通 |
| `unsupported database type` | 检查 type 字段，必须是 mysql / postgres / sqlite |
| `table already exists` | 目标端已存在同名表，如需重新同步请手动删除或设置 `skip_schema_sync: true` |
| `cannot update without primary key` | 表没有主键无法执行 UPDATE 修复，建议源表添加主键 |
| Postgres `syntax error near 'ARRAY'` | 已修复（内部自动从 `udt_name` 转成 `element[]`），请更新到最新版本 |
| Postgres `DEFAULT ''xxx'::text'` 语法错 | 已修复（完整 `'xxx'::type` 表达式原样保留），请更新到最新版本 |
| `pq: there is no unique or exclusion constraint matching the ON CONFLICT` | 已修复（无主键但有唯一约束的表会自动跳过 ON CONFLICT） |
| resume 后仍然跑了已成功的表 | 检查 `syncTask.sqlite.db` 中对应表的 `status` 字段，`success` 才会被跳过 |
| 想查看历史任务执行情况 | 直接用 SQLite 打开根目录的 `syncTask.sqlite.db`，查询 `task` / `task_table` 表 |

## 许可协议

MIT License
