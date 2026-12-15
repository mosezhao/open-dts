// Command gendb 生成 dts 默认演示用的 SQLite 源库 / 目标库。
//
// 输出:
//
//	test/test-source-sqlite.db   含 2 张表: small_data(10 万行), large_data(100 万行)
//	test/test-target-sqlite.db   空壳，同 schema，给 dts 作为目标端
//
// 用法:
//
//	go run ./cmd/gendb -out test
//
// 之后可直接跑:
//
//	go run . -config test/sqlite_test_config.json
package main

import (
	"flag"
	"fmt"
	"log"
	"math/rand"
	"os"
	"path/filepath"
	"time"

	_ "github.com/mattn/go-sqlite3"

	"database/sql"
)

func main() {
	outDir := flag.String("out", "test", "输出目录")
	flag.Parse()

	if err := os.MkdirAll(*outDir, 0755); err != nil {
		log.Fatal(err)
	}

	srcPath := filepath.Join(*outDir, "test-source-sqlite.db")
	tgtPath := filepath.Join(*outDir, "test-target-sqlite.db")

	// 清理旧文件
	for _, p := range []string{srcPath, tgtPath} {
		os.Remove(p)
		os.Remove(p + "-wal")
		os.Remove(p + "-shm")
		os.Remove(p + "-journal")
	}

	// 生成源库
	t0 := time.Now()
	if err := buildSource(srcPath); err != nil {
		log.Fatalf("build source: %v", err)
	}
	log.Printf("source db built in %s\n", time.Since(t0))

	// 目标库：同 schema 空壳
	if err := buildTarget(tgtPath); err != nil {
		log.Fatalf("build target: %v", err)
	}

	fmt.Printf("\n✅ Done\n  src: %s  (%s)\n", srcPath, humanSize(srcPath))
	fmt.Printf("  tgt: %s  (%s)\n", tgtPath, humanSize(tgtPath))
	fmt.Println("\n  Try it:  go run . -config test/sqlite_test_config.json")
}

const schemaDDL = `
CREATE TABLE small_data (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	user_id    INTEGER NOT NULL,
	name       TEXT    NOT NULL,
	email      TEXT,
	score      REAL    DEFAULT 0,
	active     INTEGER NOT NULL DEFAULT 1,
	tags       TEXT,                    -- JSON array
	profile    TEXT,                    -- JSON object
	created_at TEXT    NOT NULL,
	updated_at TEXT    NOT NULL
);
CREATE INDEX idx_small_data_user  ON small_data(user_id);
CREATE INDEX idx_small_data_score ON small_data(score);

CREATE TABLE large_data (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	category   TEXT    NOT NULL,
	value_a    REAL    DEFAULT 0,
	value_b    REAL    DEFAULT 0,
	value_c    REAL    DEFAULT 0,
	flag       INTEGER NOT NULL DEFAULT 0,
	payload    TEXT,                    -- JSON object (~200B)
	ts         TEXT    NOT NULL
);
CREATE INDEX idx_large_data_cat   ON large_data(category);
CREATE INDEX idx_large_data_flag  ON large_data(flag);
`

func buildSource(path string) error {
	db, err := sql.Open("sqlite3", path+"?_journal_mode=WAL&_busy_timeout=5000")
	if err != nil {
		return err
	}
	defer func() {
		db.Exec("PRAGMA wal_checkpoint(TRUNCATE)")
		db.Exec("PRAGMA journal_mode=DELETE")
		db.Close()
	}()
	db.Ping()

	if _, err := db.Exec(schemaDDL); err != nil {
		return fmt.Errorf("create schema: %w", err)
	}

	rng := rand.New(rand.NewSource(42))

	// --- small_data 100,000 ---
	log.Printf("inserting small_data 100,000 rows ...")
	t0 := time.Now()
	if err := batchInsertSmall(db, rng, 100_000); err != nil {
		return err
	}
	log.Printf("  done (%s)\n", time.Since(t0))

	// --- large_data 1,000,000 ---
	log.Printf("inserting large_data 1,000,000 rows ...")
	t0 = time.Now()
	if err := batchInsertLarge(db, rng, 1_000_000); err != nil {
		return err
	}
	log.Printf("  done (%s)\n", time.Since(t0))

	// 验证
	var cnt1, cnt2 int
	db.QueryRow("SELECT count(*) FROM small_data").Scan(&cnt1)
	db.QueryRow("SELECT count(*) FROM large_data").Scan(&cnt2)
	log.Printf("rows: small_data=%d  large_data=%d  total=%d\n", cnt1, cnt2, cnt1+cnt2)
	return nil
}

func buildTarget(path string) error {
	db, err := sql.Open("sqlite3", path+"?_journal_mode=WAL")
	if err != nil {
		return err
	}
	defer func() {
		db.Exec("PRAGMA wal_checkpoint(TRUNCATE)")
		db.Exec("PRAGMA journal_mode=DELETE")
		db.Close()
	}()
	if _, err := db.Exec(schemaDDL); err != nil {
		return err
	}
	log.Printf("target db built (empty schema)\n")
	return nil
}

// ----- batch writers -----

func batchInsertSmall(db *sql.DB, rng *rand.Rand, total int) error {
	const batchSize = 1000

	tx, err := db.Begin()
	if err != nil {
		return err
	}
	stmt, err := tx.Prepare(`INSERT INTO small_data
		(user_id, name, email, score, active, tags, profile, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()

	firstNames := []string{"Alice", "Bob", "Carol", "David", "Eve", "Frank", "Grace", "Henry", "Ivy", "Jack"}
	lastNames := []string{"Smith", "Johnson", "Brown", "Garcia", "Miller", "Davis", "Rodriguez", "Martinez"}
	tagPool := []string{"vip", "active", "new", "trial", "blocked", "verified"}

	t0 := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	cur := t0

	for i := 0; i < total; i++ {
		if i > 0 && i%batchSize == 0 {
			if err := tx.Commit(); err != nil {
				return err
			}
			tx, err = db.Begin()
			if err != nil {
				return err
			}
			stmt, err = tx.Prepare(`INSERT INTO small_data
				(user_id, name, email, score, active, tags, profile, created_at, updated_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`)
			if err != nil {
				return err
			}
		}

		cur = cur.Add(time.Duration(rng.Int63n(int64(24 * time.Hour))))
		name := firstNames[rng.Intn(len(firstNames))] + " " + lastNames[rng.Intn(len(lastNames))]
		email := fmt.Sprintf("user%d@example.com", i)
		score := rng.Float64() * 100
		active := rng.Intn(2)

		// 1~3 个标签
		ntags := 1 + rng.Intn(3)
		tags := "["
		for k := 0; k < ntags; k++ {
			if k > 0 {
				tags += ","
			}
			tags += `"` + tagPool[rng.Intn(len(tagPool))] + `"`
		}
		tags += "]"

		profile := fmt.Sprintf(
			`{"age":%d,"country":"%s","preferences":{"theme":"%s","lang":"%s"}}`,
			18+rng.Intn(50),
			[]string{"US", "CN", "JP", "DE", "FR", "IN"}[rng.Intn(6)],
			[]string{"dark", "light"}[rng.Intn(2)],
			[]string{"en", "zh", "ja"}[rng.Intn(3)],
		)

		if _, err := stmt.Exec(
			rng.Intn(50000)+1, // user_id
			name,
			email,
			score,
			active,
			tags,
			profile,
			cur.Format(time.RFC3339),
			cur.Add(time.Minute).Format(time.RFC3339),
		); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func batchInsertLarge(db *sql.DB, rng *rand.Rand, total int) error {
	const batchSize = 2000

	tx, err := db.Begin()
	if err != nil {
		return err
	}
	stmt, err := tx.Prepare(`INSERT INTO large_data
		(category, value_a, value_b, value_c, flag, payload, ts)
		VALUES (?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()

	categories := []string{"sensor-a", "sensor-b", "sensor-c", "sensor-d", "sensor-e", "batch-a", "batch-b", "batch-c"}
	t0 := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	cur := t0

	for i := 0; i < total; i++ {
		if i > 0 && i%batchSize == 0 {
			if err := tx.Commit(); err != nil {
				return err
			}
			tx, err = db.Begin()
			if err != nil {
				return err
			}
			stmt, err = tx.Prepare(`INSERT INTO large_data
				(category, value_a, value_b, value_c, flag, payload, ts)
				VALUES (?, ?, ?, ?, ?, ?, ?)`)
			if err != nil {
				return err
			}
		}

		cur = cur.Add(time.Duration(rng.Int63n(int64(time.Hour))))
		payload := fmt.Sprintf(
			`{"device_id":"dev-%d","seq":%d,"metrics":{"cpu":%.2f,"mem":%.2f,"disk":%.2f},"meta":{"region":"%s","node":"node-%d"}}`,
			rng.Intn(10000), i,
			rng.Float64()*100, rng.Float64()*100, rng.Float64()*100,
			[]string{"us-east", "us-west", "eu-central", "ap-north"}[rng.Intn(4)],
			rng.Intn(500),
		)

		if _, err := stmt.Exec(
			categories[rng.Intn(len(categories))],
			rng.Float64()*1000,
			rng.Float64()*1000,
			rng.Float64()*1000,
			rng.Intn(10),
			payload,
			cur.Format(time.RFC3339),
		); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func humanSize(path string) string {
	info, err := os.Stat(path)
	if err != nil {
		return "?"
	}
	size := info.Size()
	switch {
	case size > 1024*1024*1024:
		return fmt.Sprintf("%.1f GB", float64(size)/(1024*1024*1024))
	case size > 1024*1024:
		return fmt.Sprintf("%.1f MB", float64(size)/(1024*1024))
	case size > 1024:
		return fmt.Sprintf("%.1f KB", float64(size)/1024)
	}
	return fmt.Sprintf("%d B", size)
}
