package repo

import (
	"database/sql"
	"fmt"
	"os"
	"sync/atomic"
	"testing"
	"time"

	driver "github.com/go-sql-driver/mysql"
	mysqlgorm "gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// Opt-in integration fixture for the disposable, network-isolated MySQL
// container. It never opens the configured application database.
func openRunEvalTestStore(t *testing.T) *Store {
	t.Helper()
	dsn := os.Getenv("LOOPFORGE_EVAL_MYSQL_TEST_DSN")
	if dsn == "" {
		s, err := OpenTest()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(s.Close)
		return s
	}
	cfg, err := driver.ParseDSN(dsn)
	if err != nil {
		t.Fatal("invalid isolated MySQL DSN")
	}
	if cfg.Net != "tcp" || cfg.Addr != "127.0.0.1:3306" || cfg.DBName != "" || cfg.User != "root" || cfg.Passwd != "" {
		t.Fatal("integration test requires disposable local container")
	}
	admin, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("lf_eval_%d_%d", time.Now().UnixNano(), testStoreSeq.Add(1))
	if _, err = admin.Exec("CREATE DATABASE `" + name + "`"); err != nil {
		admin.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, err := admin.Exec("DROP DATABASE `" + name + "`")
		if err != nil {
			t.Error(err)
		}
		admin.Close()
	})
	cfg.DBName = name
	cfg.ParseTime = true
	cfg.Loc = time.UTC
	db, err := gorm.Open(mysqlgorm.Open(cfg.FormatDSN()), &gorm.Config{TranslateError: true, Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	s := newStore(db)
	s.SetCredentialKeyring(testCredentialKeyring)
	t.Cleanup(s.Close)
	if err = db.AutoMigrate(allModels()...); err != nil {
		t.Fatal(err)
	}
	if err = seedTestDefaults(s); err != nil {
		t.Fatal(err)
	}
	return s
}

// Force both transactions to finish their initial run read before either can
// lock the project. Under MySQL REPEATABLE READ this exposes a lost receipt;
// READ COMMITTED must observe the first transaction's committed application.
func synchronizeRunEvalReads(t *testing.T, s *Store) {
	t.Helper()
	if !s.isMySQL() {
		return
	}
	var seen atomic.Int32
	ready := make(chan struct{})
	name := "eval-concurrent-first-read"
	if err := s.DB.Callback().Query().After("gorm:query").Register(name, func(db *gorm.DB) {
		if db.Statement.Table != "runs" {
			return
		}
		if _, ok := db.Statement.ConnPool.(*sql.Tx); !ok {
			return
		}
		n := seen.Add(1)
		if n > 2 {
			return
		}
		if n == 2 {
			close(ready)
		}
		select {
		case <-ready:
		case <-time.After(10 * time.Second):
			t.Error("concurrent read barrier timed out")
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.DB.Callback().Query().Remove(name) })
}
