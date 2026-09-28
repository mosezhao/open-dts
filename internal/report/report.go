package report

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/dts/data-migration-tool/internal/repair"
	"github.com/dts/data-migration-tool/internal/schema"
	"github.com/dts/data-migration-tool/internal/sync"
	"github.com/dts/data-migration-tool/internal/verify"
)

type TableReport struct {
	TableName   string                   `json:"table_name"`
	SchemaSync  *schema.SchemaSyncResult `json:"schema_sync,omitempty"`
	DataSync    *sync.DataSyncResult     `json:"data_sync,omitempty"`
	Verify      *verify.VerifyResult     `json:"verify,omitempty"`
	Repair      *repair.RepairResult     `json:"repair,omitempty"`
	FinalStatus string                   `json:"final_status"`
}

type MigrationReport struct {
	TaskID        string        `json:"task_id,omitempty"`
	TaskDir       string        `json:"task_dir,omitempty"`
	StartTime     time.Time     `json:"start_time"`
	EndTime       time.Time     `json:"end_time"`
	Duration      string        `json:"duration"`
	SourceDB      string        `json:"source_database"`
	TargetDB      string        `json:"target_database"`
	TotalTables   int           `json:"total_tables"`
	SuccessTables int           `json:"success_tables"`
	FailedTables  int           `json:"failed_tables"`
	OverallStatus string        `json:"overall_status"`
	TableReports  []TableReport `json:"table_reports"`
	Summary       Summary       `json:"summary"`
}

type Summary struct {
	TotalRowsSynced       int64 `json:"total_rows_synced"`
	TotalRowsFailed       int64 `json:"total_rows_failed"`
	TotalRowsInserted     int   `json:"total_rows_inserted"`
	TotalRowsUpdated      int   `json:"total_rows_updated"`
	TotalRowsDeleted      int   `json:"total_rows_deleted"`
	TotalMissingRows      int   `json:"total_missing_rows"`
	TotalExtraRows        int   `json:"total_extra_rows"`
	TotalInconsistentRows int   `json:"total_inconsistent_rows"`
	TotalSchemaCreated    int   `json:"total_schema_created"`
	TotalSchemaAltered    int   `json:"total_schema_altered"`
	TotalColumnsAdded     int   `json:"total_columns_added"`
	TotalColumnsAltered   int   `json:"total_columns_altered"`
	TotalColumnsDropped   int   `json:"total_columns_dropped"`
	TotalIndexesAdded     int   `json:"total_indexes_added"`
	TotalIndexesDropped   int   `json:"total_indexes_dropped"`
	TotalFKAdded          int   `json:"total_foreign_keys_added"`
	TotalFKDropped        int   `json:"total_foreign_keys_dropped"`
	TotalPKChanged        int   `json:"total_pk_changed"`
	TotalVerifyOK         int64 `json:"total_verify_ok"`
	TotalVerifyFail       int64 `json:"total_verify_fail"`
}

type Reporter struct {
	TaskID  string
	TaskDir string
	report  *MigrationReport
}

func NewReporter(srcType, tgtType, srcDBName, tgtDBName string) *Reporter {
	return &Reporter{
		report: &MigrationReport{
			StartTime:     time.Now(),
			SourceDB:      fmt.Sprintf("%s:%s", srcType, srcDBName),
			TargetDB:      fmt.Sprintf("%s:%s", tgtType, tgtDBName),
			TableReports:  make([]TableReport, 0),
			OverallStatus: "in_progress",
		},
	}
}

func (r *Reporter) AddTableReport(tr TableReport) {
	r.report.TableReports = append(r.report.TableReports, tr)
}

func (r *Reporter) Finalize() *MigrationReport {
	r.report.TaskID = r.TaskID
	r.report.TaskDir = r.TaskDir
	r.report.EndTime = time.Now()
	r.report.Duration = r.report.EndTime.Sub(r.report.StartTime).String()
	r.report.TotalTables = len(r.report.TableReports)

	var success, failed int
	var summary Summary

	for i := range r.report.TableReports {
		tr := &r.report.TableReports[i]

		if tr.DataSync != nil {
			summary.TotalRowsSynced += tr.DataSync.SyncedRows
			summary.TotalRowsFailed += tr.DataSync.FailedRows
		}

		if tr.SchemaSync != nil {
			if tr.SchemaSync.CreatedTable {
				summary.TotalSchemaCreated++
			}
			if tr.SchemaSync.AlteredTable {
				summary.TotalSchemaAltered++
			}
			summary.TotalColumnsAdded += len(tr.SchemaSync.AddedColumns)
			summary.TotalColumnsAltered += len(tr.SchemaSync.AlteredColumns)
			summary.TotalColumnsDropped += len(tr.SchemaSync.DroppedColumns)
			summary.TotalIndexesAdded += len(tr.SchemaSync.AddedIndexes)
			summary.TotalIndexesDropped += len(tr.SchemaSync.DroppedIndexes)
			if tr.SchemaSync.CreatedTable {
				summary.TotalIndexesAdded += len(tr.SchemaSync.CreatedIndexes)
			}
			summary.TotalFKAdded += len(tr.SchemaSync.AddedForeignKeys)
			summary.TotalFKDropped += len(tr.SchemaSync.DroppedForeignKeys)
			if tr.SchemaSync.PKChanged {
				summary.TotalPKChanged++
			}
		}

		if tr.Verify != nil {
			summary.TotalMissingRows += len(tr.Verify.MissingRows)
			summary.TotalExtraRows += len(tr.Verify.ExtraRows)
			summary.TotalInconsistentRows += len(tr.Verify.InconsistentRows)
			summary.TotalVerifyOK += tr.Verify.TotalChecksumsOK
			summary.TotalVerifyFail += tr.Verify.TotalChecksumsFail
		}

		if tr.Repair != nil {
			summary.TotalRowsInserted += tr.Repair.InsertedRows
			summary.TotalRowsUpdated += tr.Repair.UpdatedRows
			summary.TotalRowsDeleted += tr.Repair.DeletedRows
		}

		isOK := true

		if tr.SchemaSync != nil && !tr.SchemaSync.Success {
			isOK = false
		}

		verifyOK := true
		if tr.Verify != nil {
			if !tr.Verify.Success {
				verifyOK = false
			}
			if len(tr.Verify.MissingRows) > 0 || len(tr.Verify.ExtraRows) > 0 || len(tr.Verify.InconsistentRows) > 0 {
				verifyOK = false
			}
			if tr.Verify.TotalChecksumsFail > 0 {
				verifyOK = false
			}
		}

		dataPathOK := false
		if tr.DataSync != nil && tr.DataSync.Success {
			dataPathOK = true
		} else if tr.Repair != nil && tr.Repair.Success && verifyOK {
			dataPathOK = true
		} else if tr.DataSync == nil && tr.Repair == nil {
			dataPathOK = true
		}

		if tr.Repair != nil && !tr.Repair.Success {
			isOK = false
		}

		if !dataPathOK {
			isOK = false
		}
		if !verifyOK && tr.Verify != nil {
			isOK = false
		}

		if isOK {
			tr.FinalStatus = "success"
			success++
		} else {
			tr.FinalStatus = "failed"
			failed++
		}
	}

	r.report.SuccessTables = success
	r.report.FailedTables = failed
	r.report.Summary = summary

	if failed == 0 {
		r.report.OverallStatus = "success"
	} else {
		r.report.OverallStatus = "partial_success"
		if success == 0 {
			r.report.OverallStatus = "failed"
		}
	}

	return r.report
}

func (r *Reporter) SaveToFile(filePath string) error {
	report := r.Finalize()

	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal report: %w", err)
	}

	if err := os.WriteFile(filePath, data, 0644); err != nil {
		return fmt.Errorf("failed to write report file: %w", err)
	}

	return nil
}

func (r *Reporter) PrintConsole() {
	report := r.report
	if report.EndTime.IsZero() {
		report = r.Finalize()
	}

	fmt.Println()
	fmt.Println(strings.Repeat("=", 80))
	fmt.Println("                       数据迁移同步报告")
	fmt.Println(strings.Repeat("=", 80))
	fmt.Printf("开始时间:     %s\n", report.StartTime.Format("2006-01-02 15:04:05"))
	fmt.Printf("结束时间:     %s\n", report.EndTime.Format("2006-01-02 15:04:05"))
	fmt.Printf("执行耗时:     %s\n", report.Duration)
	fmt.Printf("源数据库:     %s\n", report.SourceDB)
	fmt.Printf("目标数据库:   %s\n", report.TargetDB)
	fmt.Println()
	fmt.Printf("总表数:       %d\n", report.TotalTables)
	fmt.Printf("成功表数:     %d\n", report.SuccessTables)
	fmt.Printf("失败表数:     %d\n", report.FailedTables)
	fmt.Printf("总体状态:     %s\n", statusText(report.OverallStatus))
	fmt.Println()
	fmt.Println(strings.Repeat("-", 80))
	fmt.Println("                             汇总统计")
	fmt.Println(strings.Repeat("-", 80))
	fmt.Printf("新创建的表:     %d\n", report.Summary.TotalSchemaCreated)
	fmt.Printf("结构已更新的表: %d\n", report.Summary.TotalSchemaAltered)
	if report.Summary.TotalSchemaAltered > 0 {
		fmt.Printf("  - 新增列:     %d\n", report.Summary.TotalColumnsAdded)
		fmt.Printf("  - 修改列:     %d\n", report.Summary.TotalColumnsAltered)
		fmt.Printf("  - 删除列:     %d\n", report.Summary.TotalColumnsDropped)
		fmt.Printf("  - 新增索引:   %d\n", report.Summary.TotalIndexesAdded)
		fmt.Printf("  - 删除索引:   %d\n", report.Summary.TotalIndexesDropped)
		fmt.Printf("  - 新增外键:   %d\n", report.Summary.TotalFKAdded)
		fmt.Printf("  - 删除外键:   %d\n", report.Summary.TotalFKDropped)
		fmt.Printf("  - 主键变更:   %d 张表\n", report.Summary.TotalPKChanged)
	}
	fmt.Printf("同步成功行数:   %d\n", report.Summary.TotalRowsSynced)
	fmt.Printf("同步失败行数:   %d\n", report.Summary.TotalRowsFailed)
	fmt.Println()
	fmt.Printf("验证通过行数:   %d\n", report.Summary.TotalVerifyOK)
	fmt.Printf("验证失败行数:   %d\n", report.Summary.TotalVerifyFail)
	fmt.Println()
	fmt.Printf("缺失行数:       %d\n", report.Summary.TotalMissingRows)
	fmt.Printf("多余行数:       %d\n", report.Summary.TotalExtraRows)
	fmt.Printf("不一致行数:     %d\n", report.Summary.TotalInconsistentRows)
	fmt.Println()
	fmt.Printf("修复插入行数:   %d\n", report.Summary.TotalRowsInserted)
	fmt.Printf("修复更新行数:   %d\n", report.Summary.TotalRowsUpdated)
	fmt.Printf("修复删除行数:   %d\n", report.Summary.TotalRowsDeleted)
	fmt.Println()
	fmt.Println(strings.Repeat("-", 80))
	fmt.Println("                             各表详情")
	fmt.Println(strings.Repeat("-", 80))

	for _, tr := range report.TableReports {
		fmt.Println()
		fmt.Printf("表名: %-40s 状态: %s\n", tr.TableName, statusText(tr.FinalStatus))
		if tr.SchemaSync != nil {
			switch {
			case tr.SchemaSync.CreatedTable:
				idxN := len(tr.SchemaSync.CreatedIndexes)
				if idxN > 0 {
					fmt.Printf("  结构: 创建新表 (新增索引 %d)\n", idxN)
				} else {
					fmt.Printf("  结构: 创建新表\n")
				}
			case tr.SchemaSync.AlteredTable:
				var parts []string
				if n := len(tr.SchemaSync.AddedColumns); n > 0 {
					parts = append(parts, fmt.Sprintf("新增列 %d", n))
				}
				if n := len(tr.SchemaSync.AlteredColumns); n > 0 {
					parts = append(parts, fmt.Sprintf("修改列 %d", n))
				}
				if n := len(tr.SchemaSync.DroppedColumns); n > 0 {
					parts = append(parts, fmt.Sprintf("删除列 %d", n))
				}
				if n := len(tr.SchemaSync.AddedIndexes); n > 0 {
					parts = append(parts, fmt.Sprintf("新增索引 %d", n))
				}
				if n := len(tr.SchemaSync.DroppedIndexes); n > 0 {
					parts = append(parts, fmt.Sprintf("删除索引 %d", n))
				}
				if n := len(tr.SchemaSync.AddedForeignKeys); n > 0 {
					parts = append(parts, fmt.Sprintf("新增外键 %d", n))
				}
				if n := len(tr.SchemaSync.DroppedForeignKeys); n > 0 {
					parts = append(parts, fmt.Sprintf("删除外键 %d", n))
				}
				if tr.SchemaSync.PKChanged {
					parts = append(parts, "主键变更")
				}
				if len(parts) > 0 {
					fmt.Printf("  结构: 已更新 (%s)\n", strings.Join(parts, ", "))
				} else {
					fmt.Printf("  结构: 已更新\n")
				}
				if tr.SchemaSync.BackupPath != "" {
					fmt.Printf("  结构备份: %s\n", tr.SchemaSync.BackupPath)
				}
			default:
				fmt.Printf("  结构: 已存在 (无变更)\n")
			}
		}
		if tr.DataSync != nil {
			fmt.Printf("  数据: 总数=%d, 同步成功=%d, 失败=%d, 批次=%d, 耗时=%v\n",
				tr.DataSync.TotalRows,
				tr.DataSync.SyncedRows,
				tr.DataSync.FailedRows,
				tr.DataSync.BatchCount,
				tr.DataSync.Duration)
		}
		if tr.Verify != nil {
			fmt.Printf("  验证: 源行数=%d, 目标行数=%d, 缺失=%d, 多余=%d, 不一致=%d, 耗时=%v\n",
				tr.Verify.SourceRowCount,
				tr.Verify.TargetRowCount,
				len(tr.Verify.MissingRows),
				len(tr.Verify.ExtraRows),
				len(tr.Verify.InconsistentRows),
				tr.Verify.Duration)
			for i, diff := range tr.Verify.InconsistentRows {
				if i >= 5 {
					fmt.Printf("    ... 还有 %d 条不一致记录未显示\n", len(tr.Verify.InconsistentRows)-5)
					break
				}
				fmt.Printf("    不一致行[%s]: 字段=%v\n", diff.RowKey, diff.DiffFields)
			}
		}
		if tr.Repair != nil {
			fmt.Printf("  修复: 插入=%d, 更新=%d, 删除=%d, 失败=%d, 耗时=%v\n",
				tr.Repair.InsertedRows,
				tr.Repair.UpdatedRows,
				tr.Repair.DeletedRows,
				tr.Repair.FailedOperations,
				tr.Repair.Duration)
		}
		if tr.SchemaSync != nil && tr.SchemaSync.Error != "" {
			fmt.Printf("  结构错误: %s\n", tr.SchemaSync.Error)
		}
		if tr.DataSync != nil && tr.DataSync.Error != "" {
			fmt.Printf("  数据错误: %s\n", tr.DataSync.Error)
		}
		if tr.Repair != nil && tr.Repair.Error != "" {
			fmt.Printf("  修复错误: %s\n", tr.Repair.Error)
		}
	}

	fmt.Println()
	fmt.Println(strings.Repeat("=", 80))
}

func statusText(status string) string {
	switch status {
	case "success":
		return "✅ 成功"
	case "partial_success":
		return "⚠️  部分成功"
	case "failed":
		return "❌ 失败"
	default:
		return status
	}
}
