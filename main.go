package main

import (
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/mosezhao/open-dts/internal/config"
	"github.com/mosezhao/open-dts/internal/database"
	"github.com/mosezhao/open-dts/internal/repair"
	"github.com/mosezhao/open-dts/internal/report"
	"github.com/mosezhao/open-dts/internal/schema"
	"github.com/mosezhao/open-dts/internal/sync"
	"github.com/mosezhao/open-dts/internal/task"
	"github.com/mosezhao/open-dts/internal/verify"
)

func main() {
	configPath := flag.String("config", "", "Path to migration configuration JSON file (required)")
	flag.Parse()

	if *configPath == "" {
		fmt.Println("错误: 必须指定 -config 参数")
		fmt.Println()
		fmt.Println("使用方法:")
		fmt.Println("  dts -config <配置文件路径>")
		fmt.Println()
		fmt.Println("示例:")
		fmt.Println("  dts -config examples/mysql_to_mysql.json")
		os.Exit(1)
	}

	cfg, err := config.LoadConfig(*configPath)
	if err != nil {
		fmt.Printf("加载配置文件失败: %v\n", err)
		os.Exit(1)
	}

	fmt.Println("========================================")
	fmt.Println("       Go 数据迁移工具 (DTS)")
	fmt.Println("========================================")
	if cfg.Name != "" {
		fmt.Printf("任务名: %s\n", cfg.TaskTitle())
	}
	fmt.Printf("源数据库: %s\n", cfg.Source.DisplayName())
	fmt.Printf("目标数据库: %s\n", cfg.Target.DisplayName())
	fmt.Printf("批量大小: %d, 并发数: %d\n", cfg.BatchSize, cfg.Workers)
	if cfg.AutoRepair {
		fmt.Println("自动修复: 启用")
	}
	fmt.Println("========================================")
	fmt.Println()

	fmt.Println("> 步骤 1/5: 连接数据库...")
	srcDB, err := database.NewDatabase(&cfg.Source)
	if err != nil {
		fmt.Printf("  连接 %s 失败: %v\n", cfg.Source.DisplayName(), err)
		os.Exit(1)
	}
	defer srcDB.Close()
	fmt.Printf("  ✓ %s 连接成功\n", cfg.Source.DisplayName())

	tgtDB, err := database.NewDatabase(&cfg.Target)
	if err != nil {
		fmt.Printf("  连接 %s 失败: %v\n", cfg.Target.DisplayName(), err)
		os.Exit(1)
	}
	defer tgtDB.Close()
	fmt.Printf("  ✓ %s 连接成功\n", cfg.Target.DisplayName())
	fmt.Println()

	fmt.Println("> 初始化迁移任务...")
	migTask, err := task.NewTask("tasks")
	if err != nil {
		fmt.Printf("  创建任务目录失败: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("  ✓ 任务号: %s\n", migTask.TaskID)
	fmt.Printf("  ✓ 任务目录: %s\n", migTask.TaskDir)
	fmt.Printf("  ✓ SQL导出目录: %s\n", migTask.SQLDumpDir)
	fmt.Printf("  ✓ 结构导出目录: %s\n", migTask.SchemaDir)
	fmt.Printf("  ✓ 报告文件: %s\n", migTask.ReportFile)
	fmt.Println()

	fmt.Println("> 步骤 2/5: 获取数据表列表...")
	allTables, err := srcDB.GetTables(cfg.ExcludeTables)
	if err != nil {
		fmt.Printf("  获取数据表列表失败: %v\n", err)
		os.Exit(1)
	}

	var tables []string
	if len(cfg.IncludeTables) > 0 {
		includeMap := make(map[string]bool)
		for _, t := range cfg.IncludeTables {
			includeMap[t] = true
		}
		for _, t := range allTables {
			if includeMap[t] {
				tables = append(tables, t)
			}
		}
	} else {
		tables = allTables
	}

	if len(tables) == 0 {
		fmt.Println("  警告: 没有需要同步的数据表")
		return
	}
	fmt.Printf("  ✓ 找到 %d 张需要同步的数据表\n", len(tables))
	for _, t := range tables {
		fmt.Printf("    - %s\n", t)
	}
	fmt.Println()

	// 步骤 2.5：Postgres 枚举类型同步（必须在逐表建表之前完成）
	if !cfg.SkipSchemaSync && cfg.Source.Type == "postgres" && cfg.Target.Type == "postgres" {
		fmt.Println("> 步骤 3/5: 同步 Postgres 枚举类型...")
		enumResult := schema.SyncEnumTypes(srcDB, tgtDB)
		if enumResult.Error != "" {
			fmt.Printf("  枚举同步警告: %v\n", enumResult.Error)
		} else if len(enumResult.Created) > 0 || len(enumResult.Altered) > 0 {
			parts := []string{}
			if len(enumResult.Created) > 0 {
				parts = append(parts, fmt.Sprintf("新建 %d", len(enumResult.Created)))
			}
			if len(enumResult.Altered) > 0 {
				parts = append(parts, fmt.Sprintf("扩展 %d", len(enumResult.Altered)))
			}
			fmt.Printf("  ✓ 枚举同步成功: %s\n", strings.Join(parts, ", "))
		} else {
			fmt.Printf("  ✓ 枚举同步成功: %d 个类型均已一致\n", enumResult.EnumCount)
		}
		for _, sql := range enumResult.ExecutedSQL {
			fmt.Printf("    DDL: %s\n", sql)
		}
		fmt.Println()
	}

	reporter := report.NewReporter(cfg.Source.Type, cfg.Target.Type, cfg.Source.Database, cfg.Target.Database)

	schemaSync := schema.NewSynchronizer(srcDB, tgtDB)
	migCfg := schema.DefaultMigratorConfig()
	if cfg.SchemaMigrate.BackupDir != "" {
		migCfg.BackupDir = cfg.SchemaMigrate.BackupDir
	} else {
		migCfg.BackupDir = migTask.SchemaDir
	}
	migCfg.SkipDropColumn = cfg.SchemaMigrate.SkipDropColumn
	migCfg.SkipDropIndex = cfg.SchemaMigrate.SkipDropIndex
	migCfg.SkipDropForeignKey = cfg.SchemaMigrate.SkipDropForeignKey
	migCfg.DryRun = cfg.SchemaMigrate.DryRun
	schemaSync.SetMigrateConfig(migCfg, cfg.SchemaMigrate.EnableAlterExisting)

	dataSync := sync.NewDataSynchronizer(srcDB, tgtDB, cfg.BatchSize)
	verifier := verify.NewVerifier(srcDB, tgtDB)
	repairer := repair.NewRepairer(srcDB, tgtDB)
	schemaExtractor := schema.NewExtractor(srcDB)

	for i, table := range tables {
		fmt.Printf("\n> 正在处理表 [%d/%d]: %s\n", i+1, len(tables), table)
		tr := report.TableReport{TableName: table}

		if !cfg.SkipSchemaSync {
			fmt.Printf("  - 同步表结构... ")
			schemaResult, err := schemaSync.SyncTable(table)
			if err != nil {
				fmt.Printf("失败: %v\n", err)
			} else if schemaResult.CreatedTable {
				if len(schemaResult.CreatedIndexes) > 0 {
					fmt.Printf("成功 (已创建新表, 新增索引 %d 个)\n", len(schemaResult.CreatedIndexes))
				} else {
					fmt.Println("成功 (已创建新表)")
				}
			} else if schemaResult.AlteredTable {
				var parts []string
				if n := len(schemaResult.AddedColumns); n > 0 {
					parts = append(parts, fmt.Sprintf("新增列 %d", n))
				}
				if n := len(schemaResult.AlteredColumns); n > 0 {
					parts = append(parts, fmt.Sprintf("修改列 %d", n))
				}
				if n := len(schemaResult.DroppedColumns); n > 0 {
					parts = append(parts, fmt.Sprintf("删除列 %d", n))
				}
				if n := len(schemaResult.AddedIndexes); n > 0 {
					parts = append(parts, fmt.Sprintf("新增索引 %d", n))
				}
				if n := len(schemaResult.DroppedIndexes); n > 0 {
					parts = append(parts, fmt.Sprintf("删除索引 %d", n))
				}
				if n := len(schemaResult.AddedForeignKeys); n > 0 {
					parts = append(parts, fmt.Sprintf("新增外键 %d", n))
				}
				if n := len(schemaResult.DroppedForeignKeys); n > 0 {
					parts = append(parts, fmt.Sprintf("删除外键 %d", n))
				}
				if schemaResult.PKChanged {
					parts = append(parts, "主键变更")
				}
				if len(parts) > 0 {
					fmt.Printf("成功 (结构已更新: %s)\n", strings.Join(parts, ", "))
				} else {
					fmt.Println("成功 (结构无差异)")
				}
			} else if cfg.SchemaMigrate.EnableAlterExisting {
				fmt.Println("成功 (已存在,结构一致)")
			} else {
				fmt.Println("成功 (已存在,未启用变更)")
			}
			tr.SchemaSync = schemaResult
		}

		if !cfg.SkipDataSync {
			fmt.Printf("  - 同步表数据 (导出SQL文件 + 导入模式)... ")
			var pkCols []string
			if schemaExtractor != nil {
				if ts, err := schemaExtractor.GetTableSchema(table); err == nil {
					pkCols = ts.PrimaryKey
				}
			}
			syncResult, _, err := dataSync.SyncTableViaDump(table, pkCols, migTask.SQLDumpDir)
			if err != nil {
				fmt.Printf("失败: %v\n", err)
			} else {
				fmt.Printf("成功 (共 %d 行, 导入 %d 行, 耗时 %v)\n",
					syncResult.TotalRows, syncResult.SyncedRows, syncResult.Duration)
			}
			tr.DataSync = syncResult
		}

		if !cfg.SkipVerify {
			fmt.Printf("  - 验证数据一致性... ")
			var pkCols []string
			if schemaExtractor != nil {
				if ts, err := schemaExtractor.GetTableSchema(table); err == nil {
					pkCols = ts.PrimaryKey
				}
			}
			vResult, err := verifier.VerifyTable(table, pkCols)
			if err != nil {
				fmt.Printf("失败: %v\n", err)
			} else {
				missing := len(vResult.MissingRows)
				extra := len(vResult.ExtraRows)
				inconsistent := len(vResult.InconsistentRows)
				if missing == 0 && extra == 0 && inconsistent == 0 {
					fmt.Printf("成功 (完全一致, 耗时 %v)\n", vResult.Duration)
				} else {
					fmt.Printf("发现差异 (缺失 %d, 多余 %d, 不一致 %d, 耗时 %v)\n",
						missing, extra, inconsistent, vResult.Duration)
				}
			}
			tr.Verify = vResult

			if cfg.AutoRepair && vResult != nil {
				hasIssues := len(vResult.MissingRows) > 0 || len(vResult.ExtraRows) > 0 || len(vResult.InconsistentRows) > 0
				if hasIssues {
					fmt.Printf("  - 自动修复数据问题... ")
					var pkCols []string
					if schemaExtractor != nil {
						if ts, err := schemaExtractor.GetTableSchema(table); err == nil {
							pkCols = ts.PrimaryKey
						}
					}
					repairResult, err := repairer.RepairTable(table, vResult, pkCols)
					if err != nil {
						fmt.Printf("失败: %v\n", err)
					} else {
						fmt.Printf("完成 (插入 %d, 更新 %d, 删除 %d, 耗时 %v)\n",
							repairResult.InsertedRows, repairResult.UpdatedRows, repairResult.DeletedRows, repairResult.Duration)
					}
					tr.Repair = repairResult

					if repairResult != nil && repairResult.FailedOperations == 0 {
						fmt.Printf("  - 修复后重新验证... ")
						vResult2, err := verifier.VerifyTable(table, pkCols)
						if err != nil {
							fmt.Printf("验证失败: %v\n", err)
						} else {
							missing := len(vResult2.MissingRows)
							extra := len(vResult2.ExtraRows)
							inconsistent := len(vResult2.InconsistentRows)
							if missing == 0 && extra == 0 && inconsistent == 0 {
								fmt.Println("成功")
							} else {
								fmt.Printf("仍有问题 (缺失 %d, 多余 %d, 不一致 %d)\n", missing, extra, inconsistent)
							}
							tr.Verify = vResult2
						}
					}
				}
			}
		}

		reporter.AddTableReport(tr)
	}

	fmt.Println()
	fmt.Println("> 步骤 3/5: 生成同步报告...")

	reporter.TaskID = migTask.TaskID
	reporter.TaskDir = migTask.TaskDir

	reporter.PrintConsole()

	if err := reporter.SaveToFile(migTask.ReportFile); err != nil {
		fmt.Printf("  任务目录下保存报告失败: %v\n", err)
	} else {
		fmt.Printf("  ✓ 任务目录报告已保存到: %s\n", migTask.ReportFile)
	}

	if cfg.ReportFile != "" && cfg.ReportFile != migTask.ReportFile {
		if err := reporter.SaveToFile(cfg.ReportFile); err != nil {
			fmt.Printf("  指定路径保存报告失败: %v\n", err)
		} else {
			fmt.Printf("  ✓ 指定路径报告已保存到: %s\n", cfg.ReportFile)
		}
	}

	fmt.Println()
	fmt.Println("========================================")
	fmt.Printf(" 迁移完成！任务号: %s\n", migTask.TaskID)
	fmt.Printf(" 任务目录: %s\n", migTask.TaskDir)
	fmt.Println("========================================")
}
