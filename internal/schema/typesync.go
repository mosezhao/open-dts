package schema

import (
	"fmt"
	"strings"

	"github.com/mosezhao/open-dts/internal/database"
)

// EnumType 描述 Postgres 自定义枚举类型
type EnumType struct {
	Name   string
	Values []string // 按 enumsortorder 排序
}

// EnumSyncResult 描述枚举同步结果
type EnumSyncResult struct {
	Type       string   // "postgres" 或 ""
	EnumCount  int      // 源库枚举总数
	Created    []string // 新建的枚举名
	Altered    []string // 追加了值的枚举名
	Unchanged  []string // 完全一致的枚举名
	Skipped    []string // 因目标已有且无法安全改动的枚举
	ExecutedSQL []string
	Success    bool
	Error      string
}

// SyncEnumTypes 将源库的 Postgres 自定义枚举同步到目标库。
// 仅对 Postgres 生效，其他 DB 直接返回空结果。
// 策略：
//   - 目标库缺失 → CREATE TYPE ... AS ENUM (...)
//   - 目标库有但值不全 → ALTER TYPE ... ADD VALUE 'xxx' 追加缺失值（PG 不支持删值）
//   - 目标库有额外值 → 保留不删（防止破坏目标已有数据约束）
func SyncEnumTypes(src, tgt *database.Database) *EnumSyncResult {
	result := &EnumSyncResult{}
	if src.Type != "postgres" || tgt.Type != "postgres" {
		result.Success = true
		return result
	}
	result.Type = "postgres"

	srcEnums, err := fetchEnumTypes(src)
	if err != nil {
		result.Error = fmt.Sprintf("查询源库枚举失败: %v", err)
		return result
	}
	tgtEnums, err := fetchEnumTypes(tgt)
	if err != nil {
		result.Error = fmt.Sprintf("查询目标库枚举失败: %v", err)
		return result
	}

	result.EnumCount = len(srcEnums)
	tgtMap := make(map[string]EnumType, len(tgtEnums))
	for _, e := range tgtEnums {
		tgtMap[e.Name] = e
	}

	for _, srcEnum := range srcEnums {
		tgtEnum, exists := tgtMap[srcEnum.Name]
		sqls := generateEnumSyncSQL(srcEnum, tgtEnum, exists)
		if len(sqls) == 0 {
			result.Unchanged = append(result.Unchanged, srcEnum.Name)
			continue
		}
		for _, sql := range sqls {
			if _, err := tgt.DB.Exec(sql); err != nil {
				result.Skipped = append(result.Skipped, srcEnum.Name)
				result.Error += fmt.Sprintf("执行失败 [%s]: %v (SQL: %s); ", srcEnum.Name, err, sql)
				continue
			}
			result.ExecutedSQL = append(result.ExecutedSQL, sql)
		}
		if !exists {
			result.Created = append(result.Created, srcEnum.Name)
		} else {
			result.Altered = append(result.Altered, srcEnum.Name)
		}
	}

	result.Success = true
	return result
}

// generateEnumSyncSQL 对比源/目标枚举，输出需要在目标库执行的 DDL。
// exists=false → CREATE TYPE
// exists=true → 仅追加缺失值（PG ALTER TYPE 只能 ADD VALUE）
func generateEnumSyncSQL(src, tgt EnumType, exists bool) []string {
	if !exists {
		return []string{buildCreateEnumSQL(src)}
	}
	// 目标存在：找出源有但目标没有的值，按源顺序追加
	tgtValues := make(map[string]bool, len(tgt.Values))
	for _, v := range tgt.Values {
		tgtValues[v] = true
	}
	var missing []string
	for _, v := range src.Values {
		if !tgtValues[v] {
			missing = append(missing, v)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	var sqls []string
	// 按顺序追加：第一个可以先找到源里它前面的那个值放 AFTER
	for i, v := range missing {
		var sql string
		if i == 0 {
			// 找源枚举里紧跟在 missing[0] 之前的那个已有值放 AFTER
			after := findPreceding(src.Values, missing[0], tgtValues)
			if after != "" {
				sql = fmt.Sprintf(`ALTER TYPE "%s" ADD VALUE '%s' AFTER '%s'`, src.Name, escapeEnumLabel(v), escapeEnumLabel(after))
			} else {
				sql = fmt.Sprintf(`ALTER TYPE "%s" ADD VALUE '%s'`, src.Name, escapeEnumLabel(v))
			}
		} else {
			// 紧跟在 missing[i-1] 后面
			sql = fmt.Sprintf(`ALTER TYPE "%s" ADD VALUE '%s' AFTER '%s'`, src.Name, escapeEnumLabel(v), escapeEnumLabel(missing[i-1]))
		}
		sqls = append(sqls, sql)
	}
	return sqls
}

// findPreceding 在整个源枚举值序列里（按顺序）找到值 v 的前一个已存在于目标库的值
func findPreceding(allValues []string, v string, tgtHas map[string]bool) string {
	foundV := false
	for _, cur := range allValues {
		if cur == v {
			foundV = true
			continue
		}
		if !foundV {
			if tgtHas[cur] {
				// 继续向后走，直到找到 v 之前最后一个 tgt 有
			}
		} else {
			break
		}
	}
	// 再正向扫一遍，追踪最后一个 tgt 有且在 v 之前的
	var last string
	for _, cur := range allValues {
		if cur == v {
			break
		}
		if tgtHas[cur] {
			last = cur
		}
	}
	return last
}

func buildCreateEnumSQL(e EnumType) string {
	parts := make([]string, len(e.Values))
	for i, v := range e.Values {
		parts[i] = fmt.Sprintf("'%s'", escapeEnumLabel(v))
	}
	return fmt.Sprintf(`DROP TYPE IF EXISTS "%s"; CREATE TYPE "%s" AS ENUM (%s)`,
		e.Name, e.Name, strings.Join(parts, ", "))
}

func escapeEnumLabel(v string) string {
	return strings.ReplaceAll(v, "'", "''")
}

// fetchEnumTypes 查询 Postgres 枚举类型及值（按 enumsortorder 排序）
func fetchEnumTypes(db *database.Database) ([]EnumType, error) {
	if db.Type != "postgres" {
		return nil, nil
	}
	rows, err := db.DB.Query(`
		SELECT t.typname, e.enumlabel, e.enumsortorder
		FROM pg_type t
		JOIN pg_namespace n ON t.typnamespace = n.oid
		JOIN pg_enum e ON t.oid = e.enumtypid
		WHERE n.nspname = 'public'
		ORDER BY t.typname, e.enumsortorder
	`)
	if err != nil {
		return nil, fmt.Errorf("pg_enum query: %w", err)
	}
	defer rows.Close()

	var result []EnumType
	current := ""
	for rows.Next() {
		var name, label string
		var orderNum float64
		if err := rows.Scan(&name, &label, &orderNum); err != nil {
			return nil, err
		}
		if name != current {
			result = append(result, EnumType{Name: name})
			current = name
		}
		result[len(result)-1].Values = append(result[len(result)-1].Values, label)
	}
	return result, rows.Err()
}
