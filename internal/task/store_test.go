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

func tempTaskDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestDBPath(t *testing.T) {
	got := DBPath("/var/log/tasks/dts_xxx")
	want := filepath.Join("/var/log/tasks/dts_xxx", "sync.sqlite.db")
	if got != want {
		t.Errorf("DBPath: got %q, want %q", got, want)
	}
}

// ---------- OpenStore + initSchema ----------

func TestOpenStore_CreatesFileAndTables(t *testing.T) {
	dir := tempTaskDir(t)
	store, err := OpenStore(dir)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	// 文件已生成
	if _, err := os.Stat(DBPath(dir)); err != nil {
		t.Errorf("db file not created: %v", err)
	}

	// 两张业务表都在（sqlite_sequence 是 sqlite 内部用的，忽略）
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

func TestOpenStore_ReopenExisting_DB_OK(t *testing.T) {
	dir := tempTaskDir(t)
	s1, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	s1.SaveTaskConfig("tid", dir, `{"name":"x"}`, "hash", "cfg.json", 0)
	s1.Close()

	s2, err := OpenStore(dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer s2.Close()
	cfgJSON, cfgHash, err := s2.LoadTaskConfig("tid")
	if err != nil {
		t.Fatalf("LoadTaskConfig: %v", err)
	}
	if cfgJSON != `{"name":"x"}` {
		t.Errorf("cfgJSON changed: %q", cfgJSON)
	}
	if cfgHash != "hash" {
		t.Errorf("cfgHash changed: %q", cfgHash)
	}
}

// ---------- SaveTaskConfig + MarkTaskDone + LoadTaskConfig ----------

func TestSaveAndLoadTaskConfig(t *testing.T) {
	store, err := OpenStore(tempTaskDir(t))
	if err != nil {
		t.Fatal(err)
	}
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

	// 从 SQLite 反序列化回来的内容应该能还原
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
	store, _ := OpenStore(tempTaskDir(t))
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

	// partial + error log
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
	store, _ := OpenStore(tempTaskDir(t))
	defer store.Close()

	store.StartTable("tid", "users", "hash1")

	// 初始状态
	status, err := store.GetTableStatus("tid", "users")
	if err != nil {
		t.Fatal(err)
	}
	if status != "running" {
		t.Errorf("initial status: %q want 'running'", status)
	}

	// 完成成功
	store.FinishTable("tid", "users", "success", 100, 100, 0, "")
	status, _ = store.GetTableStatus("tid", "users")
	if status != "success" {
		t.Errorf("after finish: %q want 'success'", status)
	}
	store.db.QueryRow(`SELECT total_rows, success_rows, failed_rows, error_log FROM task_table
		WHERE task_id='tid' AND table_name='users'`).Scan(&err, &err, &err, &err)

	var total, success, failed int
	var errLog string
	store.db.QueryRow(`SELECT total_rows, success_rows, failed_rows, error_log FROM task_table
		WHERE task_id='tid' AND table_name='users'`).Scan(&total, &success, &failed, &errLog)
	if total != 100 || success != 100 || failed != 0 || errLog != "" {
		t.Errorf("counts: total=%d success=%d failed=%d err=%q", total, success, failed, errLog)
	}

	// 失败场景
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

	// 不存在的表 → 空字符串，不报错
	status, err = store.GetTableStatus("tid", "does_not_exist")
	if err != nil {
		t.Errorf("GetTableStatus missing: unexpected err %v", err)
	}
	if status != "" {
		t.Errorf("GetTableStatus missing: got %q want empty", status)
	}
}

// ---------- ListTables + TablesToRun ----------

func TestListTablesAndTablesToRun(t *testing.T) {
	store, _ := OpenStore(tempTaskDir(t))
	defer store.Close()

	tables := []string{"activities", "art_styles", "gen_models", "users"}
	for _, t := range tables {
		store.StartTable("tid-3", t, "hash")
	}
	store.FinishTable("tid-3", "art_styles", "success", 12, 12, 0, "")
	store.FinishTable("tid-3", "gen_models", "success", 7, 7, 0, "")
	store.FinishTable("tid-3", "users", "failed", 3, 0, 3, "fk")
	// activities 保持 running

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

	// 空任务 → 空切片
	empty, _ := store.TablesToRun("empty")
	if len(empty) != 0 {
		t.Errorf("empty task TablesToRun: %v", empty)
	}
	emptyList, _ := store.ListTables("empty")
	if len(emptyList) != 0 {
		t.Errorf("empty task ListTables: %v", emptyList)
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

	// 不同内容 → 不同 hash
	if ConfigHashJSON([]byte("x")) == ConfigHashJSON([]byte("y")) {
		t.Error("different content should yield different hash")
	}
	// 同内容 → 同 hash
	if ConfigHashJSON([]byte("abc")) != ConfigHashJSON([]byte("abc")) {
		t.Error("identical content should yield identical hash")
	}
}

func TestConfigHashFile(t *testing.T) {
	dir := tempTaskDir(t)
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
	baseDir := tempTaskDir(t)
	taskID := "dts_resume_unit_test"

	// OpenTaskForResume 会自己拼 filepath.Join(baseDir, taskID)
	taskDir := filepath.Join(baseDir, taskID)
	os.MkdirAll(taskDir, 0755)
	s, _ := OpenStore(taskDir)
	s.SaveTaskConfig(taskID, taskDir, `{"name":"resume-test"}`, "h", "", 0)
	s.Close()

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
	j, _, err := resumed.Store.LoadTaskConfig(taskID)
	if err != nil {
		t.Fatal(err)
	}
	if j != `{"name":"resume-test"}` {
		t.Errorf("LoadTaskConfig roundtrip: %q", j)
	}

	// 不存在的目录 → 报错
	_, err = OpenTaskForResume(baseDir, "does-not-exist")
	if err == nil {
		t.Error("expected error for missing task dir")
	}
}
