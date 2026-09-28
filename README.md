# open-dts

### Open Database Transmission Service | 开源数据迁移系统

# Go 数据迁移工具 (DTS)

一个功能完整的 Go 语言数据迁移工具，支持多种数据库之间的结构同步、数据同步、一致性验证和自动修复。

## 功能特性

- ✅ **配置化驱动**：通过 JSON 配置文件提交来源与目标数据库配置
- ✅ **多数据库支持**：支持 MySQL、PostgreSQL、SQLite 三种数据库
- ✅ **跨库迁移**：支持不同类型数据库之间的数据迁移（如 MySQL → PostgreSQL）
- ✅ **表结构同步**：自动同步所有数据表的表结构、索引、主键、外键
- ✅ **数据同步**：按批次高效同步全量数据，支持 UPSERT（冲突处理）
- ✅ **一致性验证**：同步后验证源与目标数据的一致性
- ✅ **自动修复**：对不一致的数据自动进行修正（插入缺失、更新错误、删除冗余）
- ✅ **迁移报告**：输出详细的控制台报告和 JSON 格式报告文件
- ✅ **灵活配置**：支持指定包含/排除表、批量大小、并发数量等参数

## 目录结构

```
dts/
├── main.go                        # 程序主入口
├── go.mod / go.sum                # Go 模块文件
├── dts.exe                        # 编译后的可执行文件（Windows）
├── internal/
│   ├── config/                    # 配置模块
│   │   ├── config.go              # 配置结构体定义
│   │   └── loader.go              # 配置加载与校验
│   ├── database/                  # 数据库连接模块
│   │   └── database.go            # 数据库连接与表列表获取
│   ├── schema/                    # 表结构同步模块
│   │   ├── types.go               # 表结构类型定义
│   │   ├── extractor.go           # 源表结构提取（MySQL/PG/SQLite）
│   │   └── synchronizer.go        # 表结构同步与数据类型映射
│   ├── sync/                      # 数据同步模块
│   │   └── sync.go                # 批量数据同步与 UPSERT
│   ├── verify/                    # 一致性验证模块
│   │   └── verify.go              # 数据校验与差异分析
│   ├── repair/                    # 数据修正模块
│   │   └── repair.go              # 自动修复数据不一致问题
│   └── report/                    # 报告生成模块
│       └── report.go              # 控制台与 JSON 报告
└── examples/                      # 示例配置文件
    ├── mysql_to_mysql.json        # MySQL → MySQL 示例
    ├── postgres_to_postgres.json  # PostgreSQL → PostgreSQL 示例
    ├── mysql_to_postgres.json     # MySQL → PostgreSQL 跨库示例
    ├── postgres_to_mysql.json     # PostgreSQL → MySQL 跨库示例
    └── sqlite_to_sqlite.json      # SQLite → SQLite 示例
```

## 快速开始

### 1. 编译构建

```bash
# 进入项目目录
cd dts

# 下载依赖
go mod tidy

# 编译
go build -o dts.exe .
```

### 2. 准备配置文件

复制 `examples/` 下的示例配置，修改为你自己的数据库连接信息：

```json
{
  "source": {
    "type": "mysql",
    "host": "localhost",
    "port": 3306,
    "user": "root",
    "password": "your_password",
    "database": "source_db",
    "ssl_mode": "disable"
  },
  "target": {
    "type": "postgres",
    "host": "localhost",
    "port": 5432,
    "user": "postgres",
    "password": "your_password",
    "database": "target_db",
    "ssl_mode": "disable"
  },
  "include_tables": [],
  "exclude_tables": [],
  "batch_size": 1000,
  "workers": 4,
  "skip_schema_sync": false,
  "skip_data_sync": false,
  "skip_verify": false,
  "auto_repair": true,
  "report_file": "migration_report.json"
}
```

### 3. 运行迁移

```bash
dts.exe -config examples/mysql_to_postgres.json
```

## 配置文件说明

| 字段 | 类型 | 必填 | 说明 |
|------|------|------|------|
| `source` | object | 是 | 源数据库配置 |
| `source.type` | string | 是 | 数据库类型：`mysql` / `postgres` / `sqlite` |
| `source.host` | string | 否 | 主机地址（SQLite 不需要） |
| `source.port` | int | 否 | 端口号，MySQL 默认 3306，PG 默认 5432 |
| `source.user` | string | 否 | 用户名（SQLite 不需要） |
| `source.password` | string | 否 | 密码（SQLite 不需要） |
| `source.database` | string | 否 | 数据库名（SQLite 不需要） |
| `source.ssl_mode` | string | 否 | SSL 模式，默认 `disable` |
| `source.file` | string | 否 | SQLite 数据库文件路径（SQLite 时必填） |
| `target` | object | 是 | 目标数据库配置，字段同 source |
| `include_tables` | array | 否 | 要同步的表明细，留空同步所有 |
| `exclude_tables` | array | 否 | 要排除的表明细 |
| `batch_size` | int | 否 | 每批同步行数，默认 1000 |
| `workers` | int | 否 | 并发工作数，默认 4 |
| `skip_schema_sync` | bool | 否 | 跳过结构同步，默认 false |
| `skip_data_sync` | bool | 否 | 跳过数据同步，默认 false |
| `skip_verify` | bool | 否 | 跳过一致性验证，默认 false |
| `auto_repair` | bool | 否 | 验证不一致时自动修复，默认 true |
| `report_file` | string | 否 | 报告输出路径，默认 `migration_report.json` |

## 支持的数据库类型映射

| MySQL | PostgreSQL | SQLite |
|-------|-----------|--------|
| TINYINT(1) | BOOLEAN | INTEGER |
| TINYINT | SMALLINT | INTEGER |
| SMALLINT | SMALLINT | INTEGER |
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
| ENUM / SET | TEXT | TEXT |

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
   └─ 确定最终同步的表清单

4. 逐表处理 (foreach table in tables)
   ├─ [步骤1] 同步表结构（索引、主键、外键）
   ├─ [步骤2] 批量同步数据（UPSERT 模式）
   ├─ [步骤3] 验证数据一致性
   │   ├─ 检测缺失行
   │   ├─ 检测多余行
   │   └─ 检测字段不一致
   └─ [步骤4] 自动修复数据（如有配置）
       ├─ 插入缺失的行
       ├─ 更新字段不一致的行
       └─ 删除目标端多余的行

5. 生成报告
   ├─ 控制台输出：汇总统计 + 各表详情
   └─ JSON 文件：完整结构化报告
```

## 输出报告示例

### 控制台输出

```
================================================================================
                        数据迁移同步报告
================================================================================
开始时间:     2026-07-02 11:30:00
结束时间:     2026-07-02 11:30:45
执行耗时:     45.2s
源数据库:     mysql:source_db
目标数据库:   postgres:target_db

总表数:       10
成功表数:     10
失败表数:     0
总体状态:     ✅ 成功

--------------------------------------------------------------------------------
                             汇总统计
--------------------------------------------------------------------------------
新创建的表:     10
同步成功行数:   125430
同步失败行数:   0

验证通过行数:   125430
验证失败行数:   0

缺失行数:       0
多余行数:       0
不一致行数:     0

修复插入行数:   0
修复更新行数:   0
修复删除行数:   0
```

### JSON 报告文件

```json
{
  "start_time": "2026-07-02T11:30:00+08:00",
  "end_time": "2026-07-02T11:30:45.123+08:00",
  "duration": "45.123s",
  "source_database": "mysql:source_db",
  "target_database": "postgres:target_db",
  "total_tables": 10,
  "success_tables": 10,
  "failed_tables": 0,
  "overall_status": "success",
  "table_reports": [
    {
      "table_name": "users",
      "schema_sync": {
        "table_name": "users",
        "success": true,
        "created_table": true
      },
      "data_sync": {
        "table_name": "users",
        "success": true,
        "total_rows": 15000,
        "synced_rows": 15000,
        "failed_rows": 0,
        "batch_count": 15
      },
      "verify": {
        "source_row_count": 15000,
        "target_row_count": 15000,
        "missing_rows": [],
        "extra_rows": [],
        "inconsistent_rows": []
      },
      "final_status": "success"
    }
  ],
  "summary": {
    "total_rows_synced": 125430,
    "total_schema_created": 10
  }
}
```

## 注意事项

1. **权限要求**：源数据库账户需要 SELECT 权限；目标数据库需要 CREATE、ALTER、INSERT、UPDATE、DELETE、DROP 等 DDL/DML 权限。
2. **数据量**：超过 10 万行的大表会自动切换到 Checksum 对比模式，避免内存占用过高。
3. **事务处理**：数据同步按批次提交事务，遇到断电等异常情况可重跑，UPSERT 机制保证幂等。
4. **跨库注意**：跨数据库类型迁移时，数据类型按映射表转换，可能存在精度损失（如 MySQL FLOAT → PG REAL）。
5. **外键约束**：建议先在目标端禁用外键约束完成同步后再启用，或确保表按依赖顺序同步。
6. **SQLite**：SQLite 为文件数据库，仅需配置 `file` 字段指定文件路径。

## 故障排查

| 问题 | 解决方案 |
|------|----------|
| `failed to ping database` | 检查主机地址、端口、用户名、密码，确保网络连通 |
| `unsupported database type` | 检查 type 字段，必须是 mysql/postgres/sqlite |
| `table already exists` | 目标端已存在同名表，如需重新同步请手动删除或设置 skip_schema_sync=true |
| `cannot update without primary key` | 表没有主键无法执行 UPDATE 修复，建议源表添加主键 |
| `verify发现大量不一致` | 检查字符集、时区设置，源与目标端保持一致 |

## 许可协议

MIT License
