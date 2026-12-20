package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDatabaseDriver(t *testing.T) {
	for _, k := range []string{"ANCHORAGE_DB_DRIVER", "ANCHORAGE_DB_DSN", "ANCHORAGE_DB_MAX_OPEN_CONNS", "ANCHORAGE_SECRET_KEY"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	c, err := Load("")
	if err != nil || c.Database.Driver != DBSQLite || c.Database.Path == "" {
		t.Fatalf("default: %v %+v", err, c.Database)
	}

	path := filepath.Join(t.TempDir(), "c.yaml")
	yaml := "secret_key: k\ndatabase:\n  driver: postgres\n  max_open_conns: 7\n  dsn: postgres://u:p@db/anchorage\n"
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	if c, err = Load(path); err != nil || c.Database.Driver != DBPostgres || c.Database.MaxOpenConns != 7 || c.Database.DSN != "postgres://u:p@db/anchorage" {
		t.Fatalf("yaml: %v %+v", err, c.Database)
	}

	t.Setenv("ANCHORAGE_DB_DRIVER", "postgres")
	if _, err = Load(""); err == nil || !strings.Contains(err.Error(), "ANCHORAGE_DB_DSN") {
		t.Fatalf("postgres without dsn: %v", err)
	}
	t.Setenv("ANCHORAGE_DB_DSN", "host=db dbname=anchorage")
	if _, err = Load(""); err == nil || !strings.Contains(err.Error(), "ANCHORAGE_SECRET_KEY") {
		t.Fatalf("postgres without secret key: %v", err)
	}
	t.Setenv("ANCHORAGE_SECRET_KEY", "0123456789abcdef0123456789abcdef")
	if c, err = Load(""); err != nil || c.Database.DSN != "host=db dbname=anchorage" {
		t.Fatalf("env: %v %+v", err, c.Database)
	}
	for _, invalid := range []string{"-1", "abc"} {
		t.Setenv("ANCHORAGE_DB_MAX_OPEN_CONNS", invalid)
		if _, err := Load(path); err == nil {
			t.Fatalf("invalid pool size accepted: %s", invalid)
		}
	}
	t.Setenv("ANCHORAGE_DB_MAX_OPEN_CONNS", "5")
	if c, err = Load(path); err != nil || c.Database.MaxOpenConns != 5 {
		t.Fatalf("pool override: %v", err)
	}
	t.Setenv("ANCHORAGE_DB_DRIVER", "mysql")
	if _, err = Load(""); err == nil {
		t.Fatal("unknown driver accepted")
	}
}

func TestCatalogRefreshInterval(t *testing.T) {
	for _, v := range []string{"-1s", "1ms", "abc", "0", "250ms", "1m"} {
		t.Setenv("ANCHORAGE_DB_CATALOG_REFRESH_INTERVAL", v)
		c, err := Load("")
		valid := v == "0" || v == "250ms" || v == "1m"
		if (err == nil) != valid || valid && c.Database.CatalogRefreshInterval != v {
			t.Fatalf("interval %q: %v", v, err)
		}
	}
}
