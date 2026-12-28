package repo

import (
	"bytes"
	"log"
	"strings"
	"testing"

	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// MySQL rejects DATETIME(3) DEFAULT CURRENT_TIMESTAMP without matching
// fractional precision. Keep the generated DDL in sync with migration 057.
func TestRunAlertMySQLDDL(t *testing.T) {
	var buf bytes.Buffer
	db, err := gorm.Open(mysql.New(mysql.Config{DSN: "tcp(127.0.0.1:1)/unused", SkipInitializeWithVersion: true}), &gorm.Config{DisableAutomaticPing: true, DryRun: true, Logger: logger.New(log.New(&buf, "", 0), logger.Config{LogLevel: logger.Info})})
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Set("gorm:table_options", alertTableOptions).Migrator().CreateTable(assistantRunAlertRow{}); err != nil {
		t.Fatal(err)
	}
	_, ddl, ok := strings.Cut(buf.String(), "CREATE TABLE ")
	if !ok || !strings.Contains(strings.ToLower(ddl), "`dismissed_at` datetime not null default current_timestamp") {
		t.Fatal(buf.String())
	}
	t.Log("CREATE TABLE " + strings.TrimSpace(ddl) + ";")
}
