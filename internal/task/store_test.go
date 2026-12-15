package task

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
)

// testStoreAt 在临时目录打开一个独立 store（测试隔离，不碰全局 tasks/syncTask.sqlite.db）
func testStoreAt(t *testing.T) (*TaskStore, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "syncTask.sqlite.db")
	s, err := OpenStoreAtPath(path)
	if err != nil {
		t.Fatalf("OpenStoreAtPath: %v", err)
	}
	return s, path
}

func TestGlobalStorePath(t *testing.T) {
	got := GlobalStorePath()
	if got != "syncTask.sqlite.db" {
		t.Errorf("GlobalStorePath: got %q, want syncTask.sqlite.db", got)
	}
	if filepath.Base(got) != "syncTask.sqlite.db" {
		t.Errorf("basename: %q", filepath.Base(got))
	}
	// 是相对路径，不带 tasks/ 前缀
	if filepath.Dir(got) != "." && filepath.Dir(got) != "" {
		t.Errorf("dir should be root, got %q", filepath.Dir(got))
	}
}

func TestOpenStore_CreatesFileAndTables(t *testing.T) {
	store, path := testStoreAt(t)
	defer store.Close()

	// 文件已生成，且路径在临时目录
	if _, err := os.Stat(path); err != nil {
		t.Errorf("db file not created at %s: %v", path, err)
	}
	if store.Path() != path {
		t.Errorf("store.Path() mismatch: store=%q actual=%q", store.Path(), path)
	}

	// 两张业务表都在
	rows, err := store.db.Query(`SELECT name FROM sqlite_master WHERE type='table' AND name IN ('task','task_table') ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var tables []string
	for rows.Next() {
		var n string
		rows.Scan(&n)
		tables = append(tables, n)
	}
	if !reflect.DeepEqual(tables, []string{"task", "task_table"}) {
		t.Errorf("tables: got %v, want [task, task_table]", tables)
	}
}

func TestOpenStoreAtPath_AutoMkdir(t *testing.T) {
	// 传入不存在的父目录 → 自动创建
	parent := filepath.Join(t.TempDir(), "nested", "dir")
	path := filepath.Join(parent, "syncTask.sqlite.db")
	s, err := OpenStoreAtPath(path)
	if err != nil {
		t.Fatalf("OpenStoreAtPath nested: %v", err)
	}
	defer s.Close()
	if _, err := os.Stat(path); err != nil {
		t.Errorf("auto mkdir failed: %v", err)
	}
}

func TestOpenStore_ReopenExisting_DB_OK(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "syncTask.sqlite.db")
	s1, err := OpenStoreAtPath(path)
	if err != nil {
		t.Fatal(err)
	}
	s1.SaveTaskConfig("tid-1", dir, `{"name":"first"}`, "hash1", "", 0)
	s1.SaveTaskConfig("tid-2", dir, `{"name":"second"}`, "hash2", "", 0)
	s1.Close()

	// 同一个文件重开，所有任务都可见（全局文件的核心行为）
	s2, err := OpenStoreAtPath(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer s2.Close()

	for _, tid := range []string{"tid-1", "tid-2"} {
		j, h, err := s2.LoadTaskConfig(tid)
		if err != nil {
			t.Fatalf("LoadTaskConfig %s: %v", tid, err)
		}
		if h == "" || j == "" {
			t.Errorf("%s data missing", tid)
		}
	}

	// 不存在的 task → 报错
	if _, _, err := s2.LoadTaskConfig("not-exist"); err == nil {
		t.Error("expected error for missing task")
	}
}

// ---------- SaveTaskConfig + MarkTaskDone + LoadTaskConfig ----------

func TestSaveAndLoadTaskConfig(t *testing.T) {
	store, _ := testStoreAt(t)
	defer store.Close()

	cfg := map[string]interface{}{
		"name":   "unit-test",
		"source": map[string]string{"type": "postgres", "database": "aidrama"},
	}
	data, _ := json.Marshal(cfg)
	cfgJSON := string(data)
	cfgHash := ConfigHashJSON([]byte(cfgJSON))

	if err := store.SaveTaskConfig("tid-1", "/tmp/x", cfgJSON, cfgHash, "cfg.json", 42); err != nil {
		t.Fatal(err)
	}
	// 幂等：再覆盖一次
	if err := store.SaveTaskConfig("tid-1", "/tmp/x", cfgJSON, cfgHash, "cfg.json", 42); err != nil {
		t.Fatalf("re-save: %v", err)
	}

	gotJSON, gotHash, err := store.LoadTaskConfig("tid-1")
	if err != nil {
		t.Fatal(err)
	}
	if gotJSON != cfgJSON {
		t.Errorf("json mismatch")
	}
	if gotHash != cfgHash {
		t.Errorf("hash mismatch")
	}

	var back map[string]interface{}
	if err := json.Unmarshal([]byte(gotJSON), &back); err != nil {
		t.Fatalf("unmarshal back: %v", err)
	}
	if back["name"] != "unit-test" {
		t.Errorf("name roundtrip failed")
	}

	// Load 不存在的 task
	_, _, err = store.LoadTaskConfig("not-exist")
	if err == nil {
		t.Error("expected error for missing task, got nil")
	}
}

func TestMarkTaskDone(t *testing.T) {
	store, _ := testStoreAt(t)
	defer store.Close()
	store.SaveTaskConfig("tid-2", "/tmp", "{}", "h", "", 0)

	if err := store.MarkTaskDone("tid-2", "success", ""); err != nil {
		t.Fatal(err)
	}
	var status, errLog, endTime string
	err := store.db.QueryRow(`SELECT status, error_log, end_time FROM task WHERE task_id='tid-2'`).Scan(&status, &errLog, &endTime)
	if err != nil {
		t.Fatal(err)
	}
	if status != "success" {
		t.Errorf("status: %s", status)
	}
	if endTime == "" {
		t.Error("end_time not set")
	}

	store.MarkTaskDone("tid-2", "partial", "[t1] schema failed; [t2] data failed; ")
	err = store.db.QueryRow(`SELECT status, error_log FROM task WHERE task_id='tid-2'`).Scan(&status, &errLog)
	if err != nil {
		t.Fatal(err)
	}
	if status != "partial" {
		t.Errorf("status=partial expected, got %q", status)
	}
	if errLog != "[t1] schema failed; [t2] data failed; " {
		t.Errorf("error_log: %q", errLog)
	}
}

// ---------- StartTable + FinishTable + GetTableStatus ----------

func TestStartAndFinishTable(t *testing.T) {
	store, _ := testStoreAt(t)
	defer store.Close()

	store.StartTable("tid", "users", "hash1")
	status, err := store.GetTableStatus("tid", "users")
	if err != nil {
		t.Fatal(err)
	}
	if status != "running" {
		t.Errorf("initial status: %q want 'running'", status)
	}

	store.FinishTable("tid", "users", "success", 100, 100, 0, "")
	status, _ = store.GetTableStatus("tid", "users")
	if status != "success" {
		t.Errorf("after finish: %q want 'success'", status)
	}

	var total, success, failed int
	var errLog string
	store.db.QueryRow(`SELECT total_rows, success_rows, failed_rows, error_log FROM task_table
		WHERE task_id='tid' AND table_name='users'`).Scan(&total, &success, &failed, &errLog)
	if total != 100 || success != 100 || failed != 0 || errLog != "" {
		t.Errorf("counts: total=%d success=%d failed=%d err=%q", total, success, failed, errLog)
	}

	store.StartTable("tid", "orders", "hash1")
	store.FinishTable("tid", "orders", "failed", 50, 45, 5, "data: duplicate key")
	status, _ = store.GetTableStatus("tid", "orders")
	if status != "failed" {
		t.Errorf("orders status: %q", status)
	}
	store.db.QueryRow(`SELECT error_log FROM task_table WHERE task_id='tid' AND table_name='orders'`).Scan(&errLog)
	if errLog != "data: duplicate key" {
		t.Errorf("orders error_log: %q", errLog)
	}

	// 不存在的表 → 空字符串
	status, err = store.GetTableStatus("tid", "does_not_exist")
	if err != nil {
		t.Errorf("GetTableStatus missing: unexpected err %v", err)
	}
	if status != "" {
		t.Errorf("GetTableStatus missing: got %q want empty", status)
	}
}

// ---------- 多任务共存（全局文件核心场景） ----------

func TestMultipleTasksCoexist(t *testing.T) {
	store, _ := testStoreAt(t)
	defer store.Close()

	// 三个任务写同一个文件（生产实际行为）
	for _, tid := range []string{"dts_aaa", "dts_bbb", "dts_ccc"} {
		store.SaveTaskConfig(tid, "/tmp/"+tid, `{"name":"`+tid+`"}`, "h", "", 2)
		store.StartTable(tid, "t1", "h")
		store.FinishTable(tid, "t1", "success", 10, 10, 0, "")
		store.StartTable(tid, "t2", "h")
		store.FinishTable(tid, "t2", "failed", 5, 3, 2, "err")
	}

	// 交叉查询：task_id 正确隔离
	for _, tid := range []string{"dts_aaa", "dts_bbb", "dts_ccc"} {
		all, _ := store.ListTables(tid)
		if len(all) != 2 {
			t.Errorf("%s tables: %v", tid, all)
		}
		toRun, _ := store.TablesToRun(tid)
		if !reflect.DeepEqual(toRun, []string{"t2"}) {
			t.Errorf("%s TablesToRun: %v want [t2]", tid, toRun)
		}
	}

	// 全局统计应该有 3×2=6 条 task_table
	var cnt int
	store.db.QueryRow(`SELECT count(*) FROM task_table`).Scan(&cnt)
	if cnt != 6 {
		t.Errorf("global row count: %d want 6", cnt)
	}
}

// ---------- ListTables + TablesToRun ----------

func TestListTablesAndTablesToRun(t *testing.T) {
	store, _ := testStoreAt(t)
	defer store.Close()

	tables := []string{"activities", "art_styles", "gen_models", "users"}
	for _, t := range tables {
		store.StartTable("tid-3", t, "hash")
	}
	store.FinishTable("tid-3", "art_styles", "success", 12, 12, 0, "")
	store.FinishTable("tid-3", "gen_models", "success", 7, 7, 0, "")
	store.FinishTable("tid-3", "users", "failed", 3, 0, 3, "fk")

	got, err := store.ListTables("tid-3")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, tables) {
		t.Errorf("ListTables order: %v", got)
	}

	toRun, err := store.TablesToRun("tid-3")
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(toRun)
	if !reflect.DeepEqual(toRun, []string{"activities", "users"}) {
		t.Errorf("TablesToRun: %v want [activities users]", toRun)
	}

	empty, _ := store.TablesToRun("empty")
	if len(empty) != 0 {
		t.Errorf("empty task TablesToRun: %v", empty)
	}
}

// ---------- ConfigHashJSON + ConfigHashFile + DumpConfigJSON ----------

func TestConfigHashJSON(t *testing.T) {
	data := []byte(`{"a":1}`)
	got := ConfigHashJSON(data)
	sum := sha256.Sum256(data)
	want := hex.EncodeToString(sum[:])
	if got != want {
		t.Errorf("ConfigHashJSON: got %q want %q", got, want)
	}
	if len(got) != 64 {
		t.Errorf("len: %d", len(got))
	}

	if ConfigHashJSON([]byte("x")) == ConfigHashJSON([]byte("y")) {
		t.Error("different content should yield different hash")
	}
	if ConfigHashJSON([]byte("abc")) != ConfigHashJSON([]byte("abc")) {
		t.Error("identical content should yield identical hash")
	}
}

func TestConfigHashFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "cfg.json")
	content := []byte(`{"name":"x"}`)
	os.WriteFile(path, content, 0644)

	hash, err := ConfigHashFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if hash != ConfigHashJSON(content) {
		t.Error("file hash mismatch")
	}

	_, err = ConfigHashFile(filepath.Join(dir, "missing.json"))
	if err == nil {
		t.Error("expected error for missing file")
	}
}

func TestDumpConfigJSON(t *testing.T) {
	type Cfg struct {
		Name string `json:"name"`
		Port int    `json:"port"`
	}
	cfg := Cfg{Name: "demo", Port: 5432}

	j, h, err := DumpConfigJSON(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var back Cfg
	if err := json.Unmarshal([]byte(j), &back); err != nil {
		t.Fatalf("roundtrip: %v", err)
	}
	if back.Name != cfg.Name || back.Port != cfg.Port {
		t.Errorf("roundtrip mismatch")
	}
	if h != ConfigHashJSON([]byte(j)) {
		t.Error("hash mismatch")
	}
}

// ---------- OpenTaskForResume + Close ----------

func TestOpenTaskForResume(t *testing.T) {
	baseDir := t.TempDir()
	taskID := "dts_resume_unit_test"

	taskDir := filepath.Join(baseDir, taskID)
	os.MkdirAll(taskDir, 0755)

	// 用全局路径（测试里模拟 production 行为：先手动建一条记录）
	store, _ := OpenStoreAtPath(filepath.Join(t.TempDir(), "syncTask.sqlite.db"))
	store.SaveTaskConfig(taskID, taskDir, `{"name":"resume-test"}`, "h", "", 0)
	store.Close()

	// 生产代码里 OpenTaskForResume 内部会调 OpenStore() 打开全局 tasks/syncTask.sqlite.db
	// 单元测试走 OpenStoreAtPath 隔离，这里只验证 resume 的目录检查 + Store 打开路径
	resumed, err := OpenTaskForResume(baseDir, taskID)
	if err != nil {
		t.Fatalf("OpenTaskForResume: %v", err)
	}
	defer resumed.Close()

	if resumed.TaskID != taskID {
		t.Errorf("TaskID: %s", resumed.TaskID)
	}
	if resumed.TaskDir != taskDir {
		t.Errorf("TaskDir: %s want %s", resumed.TaskDir, taskDir)
	}
	if resumed.Store == nil {
		t.Fatal("Store not opened")
	}
	// SQLiteDB 字段现在应该指向全局路径
	if resumed.SQLiteDB != GlobalStorePath() {
		t.Errorf("SQLiteDB: %q want %q", resumed.SQLiteDB, GlobalStorePath())
	}

	// 不存在的目录 → 报错
	_, err = OpenTaskForResume(baseDir, "does-not-exist")
	if err == nil {
		t.Error("expected error for missing task dir")
	}
}
