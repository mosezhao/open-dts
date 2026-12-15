package main

import (
	"encoding/json"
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
	configPath := flag.String("config", "", "Path to migration configuration JSON file")
	resumeTaskID := flag.String("resume", "", "Resume an existing task by its task ID (uses saved config inside SQLite, not current -config file)")
	flag.Parse()

	if *configPath == "" && *resumeTaskID == "" {
		fmt.Println("错误: 必须指定 -config <配置文件> 或 -resume <任务ID>")
		fmt.Println()
		fmt.Println("使用方法:")
		fmt.Println("  dts -config <配置文件路径>          新建同步任务")
		fmt.Println("  dts -resume <任务ID>                 重跑未完成的任务（使用任务内保存的配置）")
		fmt.Println()
		fmt.Println("示例:")
		fmt.Println("  dts -config syncConfig.json")
		fmt.Println("  dts -resume dts_20261215_173654_835164")
		os.Exit(1)
	}

	var (
		cfg        *config.SyncConfig
		migTask    *task.Task
		tables     []string
		err        error
		isResume   bool
	)

	// ============ 新建任务 ============
	if *resumeTaskID == "" {
		cfg, err = config.LoadConfig(*configPath)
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
		migTask, err = task.NewTask("tasks")
		if err != nil {
			fmt.Printf("  创建任务目录失败: %v\n", err)
			os.Exit(1)
		}
		defer migTask.Close()

		fmt.Printf("  ✓ 任务号: %s\n", migTask.TaskID)
		fmt.Printf("  ✓ 任务目录: %s\n", migTask.TaskDir)
		fmt.Printf("  ✓ SQLite: %s\n", migTask.SQLiteFile)

		// 计算配置哈希并写入 SQLite
		cfgJSON, cfgHash, err := task.DumpConfigJSON(cfg)
		if err != nil {
			fmt.Printf("  ⚠️ 序列化配置失败: %v\n", err)
		} else {
			cfgFileHash, _ := task.ConfigHashFile(*configPath)
			fmt.Printf("  ✓ 配置哈希: %s\n", cfgHash[:16]+"...")
			fmt.Printf("  ✓ 配置文件哈希: %s\n", cfgFileHash[:16]+"...")
			if err := migTask.Store.SaveTaskConfig(migTask.TaskID, migTask.TaskDir, cfgJSON, cfgHash, *configPath, 0); err != nil {
				fmt.Printf("  ⚠️ 写入任务配置失败: %v\n", err)
			}
		}
		fmt.Println()

		fmt.Println("> 步骤 2/5: 获取数据表列表...")
		allTables, err := srcDB.GetTables(cfg.ExcludeTables)
		if err != nil {
			fmt.Printf("  获取数据表列表失败: %v\n", err)
			os.Exit(1)
		}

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

		// 把表清单写入 SQLite
		for _, t := range tables {
			migTask.Store.StartTable(migTask.TaskID, t, cfgHash)
		}
		migTask.Store.SaveTaskConfig(migTask.TaskID, migTask.TaskDir, cfgJSON, cfgHash, *configPath, len(tables))

		// 枚举同步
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

		runTables(srcDB, tgtDB, cfg, migTask, tables)
		return
	}

	// ============ Resume 任务 ============
	isResume = true
	migTask, err = task.OpenTaskForResume("tasks", *resumeTaskID)
	if err != nil {
		fmt.Printf("打开任务失败: %v\n", err)
		os.Exit(1)
	}
	defer migTask.Close()

	// 从 SQLite 读回配置（而非当前 config 文件）
	cfgJSON, cfgHash, err := migTask.Store.LoadTaskConfig(migTask.TaskID)
	if err != nil {
		fmt.Printf("  读取任务配置失败: %v\n", err)
		os.Exit(1)
	}
	cfg = &config.SyncConfig{}
	if err := json.Unmarshal([]byte(cfgJSON), cfg); err != nil {
		fmt.Printf("  反序列化配置失败: %v\n", err)
		os.Exit(1)
	}

	fmt.Println("========================================")
	fmt.Println("   DTS 任务重跑 (resume)")
	fmt.Println("========================================")
	fmt.Printf("任务号: %s\n", migTask.TaskID)
	fmt.Printf("任务目录: %s\n", migTask.TaskDir)
	fmt.Printf("配置来源: SQLite 保存的快照（哈希 %s...）\n", cfgHash[:16])
	if cfg.Name != "" {
		fmt.Printf("任务名: %s\n", cfg.TaskTitle())
	}
	fmt.Printf("源数据库: %s\n", cfg.Source.DisplayName())
	fmt.Printf("目标数据库: %s\n", cfg.Target.DisplayName())
	fmt.Println("========================================")
	fmt.Println()

	// 连数据库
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

	// 从 SQLite 读回所有表清单
	allRecorded, err := migTask.Store.ListTables(migTask.TaskID)
	if err != nil || len(allRecorded) == 0 {
		fmt.Println("> SQLite 无记录，回退：重新从源库拉取表清单")
		allRecorded, _ = srcDB.GetTables(cfg.ExcludeTables)
		for _, t := range allRecorded {
			migTask.Store.StartTable(migTask.TaskID, t, cfgHash)
		}
	}

	// 筛选要重跑的：跳过 success
	skipCount := 0
	for _, t := range allRecorded {
		status, _ := migTask.Store.GetTableStatus(migTask.TaskID, t)
		if status == "success" {
			skipCount++
			continue
		}
		tables = append(tables, t)
	}

	fmt.Printf("> 步骤 2/5: Resume 过滤执行表...\n")
	fmt.Printf("  ✓ SQLite 记录共 %d 张，已完成 %d 张，待执行 %d 张\n",
		len(allRecorded), skipCount, len(tables))
	if len(tables) == 0 {
		fmt.Println("  所有表均已成功，无需重跑")
		migTask.Store.MarkTaskDone(migTask.TaskID, "success", "")
		return
	}
	for _, t := range tables {
		fmt.Printf("    + %s\n", t)
	}
	fmt.Println()

	runTables(srcDB, tgtDB, cfg, migTask, tables)

	_ = isResume // 保留标记备用
}

// runTables 逐表执行同步 + 写 SQLite 进度
func runTables(srcDB, tgtDB *database.Database, cfg *config.SyncConfig, migTask *task.Task, tables []string) {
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

	cfgHash := ""
	if migTask.Store != nil {
		var err error
		_, cfgHash, err = migTask.Store.LoadTaskConfig(migTask.TaskID)
		if err != nil {
			cfgHash = "unknown"
		}
	}

	var totalErrLog string

	for i, table := range tables {
		fmt.Printf("\n> 正在处理表 [%d/%d]: %s\n", i+1, len(tables), table)

		// 标记开始
		if migTask.Store != nil {
			migTask.Store.StartTable(migTask.TaskID, table, cfgHash)
		}

		tr := report.TableReport{TableName: table}
		tableErr := ""

		if !cfg.SkipSchemaSync {
			fmt.Printf("  - 同步表结构... ")
			schemaResult, err := schemaSync.SyncTable(table)
			if err != nil {
				fmt.Printf("失败: %v\n", err)
				tableErr += fmt.Sprintf("schema: %v; ", err)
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

		var totalRows, successRows, failedRows int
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
				tableErr += fmt.Sprintf("data: %v; ", err)
				totalRows = 0
				successRows = 0
				failedRows = 0
			} else {
				fmt.Printf("成功 (共 %d 行, 导入 %d 行, 耗时 %v)\n",
					syncResult.TotalRows, syncResult.SyncedRows, syncResult.Duration)
				totalRows = int(syncResult.TotalRows)
				successRows = int(syncResult.SyncedRows)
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
				tableErr += fmt.Sprintf("verify: %v; ", err)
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
						tableErr += fmt.Sprintf("repair: %v; ", err)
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

		// 写回 SQLite 最终状态
		if migTask.Store != nil {
			status := "success"
			errLog := ""
			if tableErr != "" {
				status = "failed"
				errLog = tableErr
				totalErrLog += fmt.Sprintf("[%s] %s\n", table, tableErr)
			}
			migTask.Store.FinishTable(migTask.TaskID, table, status, totalRows, successRows, failedRows, errLog)
		}
	}

	// 任务级收尾
	fmt.Println()
	fmt.Println("> 步骤 4/5: 生成同步报告...")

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

	// 任务级 SQLite 状态
	if migTask.Store != nil {
		finalStatus := "success"
		if totalErrLog != "" {
			finalStatus = "partial"
		}
		migTask.Store.MarkTaskDone(migTask.TaskID, finalStatus, totalErrLog)
	}

	fmt.Println()
	fmt.Println("========================================")
	fmt.Printf(" 迁移完成！任务号: %s\n", migTask.TaskID)
	fmt.Printf(" 任务目录: %s\n", migTask.TaskDir)
	fmt.Printf(" SQLite: %s\n", migTask.SQLiteFile)
	if totalErrLog != "" {
		fmt.Println(" 有失败的表，可使用 -resume 继续")
	}
	fmt.Println("========================================")
}
