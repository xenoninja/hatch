package hatch

import (
	"bytes"
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func testDBPath(home string) string {
	return filepath.Join(home, ".local", "share", "hatch", "hatch.db")
}

func execRawSQLite(t *testing.T, path string, statements ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	uri := url.URL{Scheme: "file", Path: path}
	db, err := sql.Open("sqlite", uri.String()+"?mode=rwc")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, stmt := range statements {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("exec %q: %v", stmt, err)
		}
	}
}

func rawTableNames(t *testing.T, path string) []string {
	t.Helper()
	uri := url.URL{Scheme: "file", Path: path}
	db, err := sql.Open("sqlite", uri.String()+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type='table' AND name NOT GLOB 'sqlite_*' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return names
}

func assertFullSchema(t *testing.T, path string) {
	t.Helper()
	got := strings.Join(rawTableNames(t, path), ",")
	want := "pending_creation,pending_promotion,pending_removal,projects"
	if got != want {
		t.Fatalf("tables: got %q, want %q", got, want)
	}
	uri := url.URL{Scheme: "file", Path: path}
	db, err := sql.Open("sqlite", uri.String()+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var hasTrashInfo int
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('pending_removal') WHERE name='trash_info'`).Scan(&hasTrashInfo); err != nil {
		t.Fatal(err)
	}
	if hasTrashInfo != 1 {
		t.Fatalf("pending_removal missing trash_info column")
	}
	var identityCols int
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('projects') WHERE name IN ('device','inode')`).Scan(&identityCols); err != nil {
		t.Fatal(err)
	}
	if identityCols != 2 {
		t.Fatalf("projects missing device/inode columns: got %d", identityCols)
	}
}

func TestInspectionInitializesEmptyAndPartialDatabases(t *testing.T) {
	const (
		projectsDDL = `CREATE TABLE projects (
			sequence INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT NOT NULL UNIQUE, created_date TEXT NOT NULL,
			status TEXT NOT NULL, location TEXT NOT NULL UNIQUE
		)`
		pendingCreationDDL = `CREATE TABLE pending_creation (
			singleton INTEGER PRIMARY KEY CHECK(singleton=1), name TEXT NOT NULL,
			created_date TEXT NOT NULL, location TEXT NOT NULL, device TEXT, inode TEXT
		)`
		pendingPromotionDDL = `CREATE TABLE pending_promotion (
			singleton INTEGER PRIMARY KEY CHECK(singleton=1), name TEXT NOT NULL,
			source TEXT NOT NULL, target TEXT NOT NULL, device TEXT NOT NULL, inode TEXT NOT NULL
		)`
		pendingRemovalV3DDL = `CREATE TABLE pending_removal (
			singleton INTEGER PRIMARY KEY CHECK(singleton=1), name TEXT NOT NULL,
			source TEXT NOT NULL, target TEXT NOT NULL DEFAULT '', device TEXT NOT NULL, inode TEXT NOT NULL,
			in_flight INTEGER NOT NULL DEFAULT 0 CHECK(in_flight IN (0,1))
		)`
	)

	cases := []struct {
		name  string
		setup func(t *testing.T, home, dbPath string)
		check func(t *testing.T, home string)
	}{
		{
			name: "zero-byte-file",
			setup: func(t *testing.T, _, dbPath string) {
				if err := os.MkdirAll(filepath.Dir(dbPath), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(dbPath, nil, 0600); err != nil {
					t.Fatal(err)
				}
			},
			check: func(t *testing.T, home string) {
				contains(t, run(t, home, true, nil, "list"), "No experimental projects tracked.")
				contains(t, run(t, home, false, nil, "info", "missing"), "unknown experimental project")
				contains(t, run(t, home, false, nil, "path", "missing"), "unknown experimental project")
				run(t, home, true, nil, "new", "fresh")
				contains(t, run(t, home, true, nil, "list"), "fresh")
			},
		},
		{
			name: "empty-sqlite-header",
			setup: func(t *testing.T, _, dbPath string) {
				execRawSQLite(t, dbPath, `CREATE TABLE tmp (x INT)`, `DROP TABLE tmp`)
			},
			check: func(t *testing.T, home string) {
				contains(t, run(t, home, false, nil, "info", "missing"), "unknown experimental project")
				contains(t, run(t, home, true, nil, "list"), "No experimental projects tracked.")
			},
		},
		{
			name: "only-projects-table",
			setup: func(t *testing.T, home, dbPath string) {
				loc := filepath.Join(home, "experiments", "2026-09-14-kept")
				if err := os.MkdirAll(loc, 0755); err != nil {
					t.Fatal(err)
				}
				execRawSQLite(t, dbPath,
					projectsDDL,
					`INSERT INTO projects(name,created_date,status,location) VALUES('kept','2026-09-14','active','`+loc+`')`,
				)
			},
			check: func(t *testing.T, home string) {
				contains(t, run(t, home, true, nil, "list"), "kept", "2026-09-14", "active")
				contains(t, run(t, home, true, nil, "info", "kept"), "Status: active")
			},
		},
		{
			name: "legacy-broken-inspection-only-promotion-and-removal",
			setup: func(t *testing.T, _, dbPath string) {
				execRawSQLite(t, dbPath, pendingPromotionDDL, pendingRemovalV3DDL)
			},
			check: func(t *testing.T, home string) {
				contains(t, run(t, home, true, nil, "list"), "No experimental projects tracked.")
				run(t, home, true, nil, "new", "after-repair")
				contains(t, run(t, home, true, nil, "info", "after-repair"), "Status: active")
			},
		},
		{
			name: "only-pending-creation-retains-evidence",
			setup: func(t *testing.T, home, dbPath string) {
				loc := filepath.Join(home, "experiments", "2026-09-14-orphan")
				if err := os.MkdirAll(loc, 0755); err != nil {
					t.Fatal(err)
				}
				execRawSQLite(t, dbPath,
					pendingCreationDDL,
					`INSERT INTO pending_creation(singleton,name,created_date,location) VALUES(1,'orphan','2026-09-14','`+loc+`')`,
				)
			},
			check: func(t *testing.T, home string) {
				contains(t, run(t, home, false, nil, "list"), "uncertain", "orphan")
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			dbPath := testDBPath(home)
			tc.setup(t, home, dbPath)
			tc.check(t, home)
			assertFullSchema(t, dbPath)
		})
	}
}

func TestInterruptedSchemaInitializationAndMigration(t *testing.T) {
	t.Run("interrupted-fresh-bootstrap", func(t *testing.T) {
		for _, point := range []string{"before-schema-init", "during-schema-init"} {
			t.Run(point, func(t *testing.T) {
				home := t.TempDir()
				out, err := invoke(home, []string{"HATCH_TEST_INTERRUPT=" + point}, "new", "alpha")
				if err == nil || !strings.Contains(err.Error(), "86") {
					t.Fatalf("fault %s did not fire: %s %v", point, out, err)
				}
				dbPath := testDBPath(home)
				if _, err := os.Stat(dbPath); err != nil {
					t.Fatalf("expected hatch.db to exist after %s: %v", point, err)
				}
				// Uncommitted DDL must roll back cleanly, never leaving a partial schema.
				if names := rawTableNames(t, dbPath); len(names) != 0 {
					t.Fatalf("partial schema committed after %s: %v", point, names)
				}
				// Inspection initializes the empty DB atomically rather than failing with no such table.
				contains(t, run(t, home, true, nil, "list"), "No experimental projects tracked.")
				assertFullSchema(t, dbPath)
				contains(t, run(t, home, false, nil, "info", "alpha"), "unknown experimental project")
				run(t, home, true, nil, "new", "alpha")
				contains(t, run(t, home, true, nil, "info", "alpha"), "Status: active")
			})
		}
	})

	t.Run("interrupted-legacy-migration-rolls-back-atomically", func(t *testing.T) {
		home := t.TempDir()
		dbPath := testDBPath(home)
		loc := filepath.Join(home, "experiments", "2026-09-14-legacy")
		if err := os.MkdirAll(loc, 0755); err != nil {
			t.Fatal(err)
		}
		execRawSQLite(t, dbPath,
			`CREATE TABLE projects (
				sequence INTEGER PRIMARY KEY AUTOINCREMENT,
				name TEXT NOT NULL UNIQUE, created_date TEXT NOT NULL,
				status TEXT NOT NULL, location TEXT NOT NULL UNIQUE
			)`,
			`CREATE TABLE pending_creation (
				singleton INTEGER PRIMARY KEY CHECK(singleton=1), name TEXT NOT NULL,
				created_date TEXT NOT NULL, location TEXT NOT NULL, device TEXT, inode TEXT
			)`,
			`INSERT INTO projects(name,created_date,status,location) VALUES('legacy','2026-09-14','completed','`+loc+`')`,
		)
		out, err := invoke(home, []string{"HATCH_TEST_INTERRUPT=during-schema-init"}, "list")
		if err == nil || !strings.Contains(err.Error(), "86") {
			t.Fatalf("migration fault did not fire: %s %v", out, err)
		}
		// Migration must have rolled back completely to the v1 table set.
		if got := strings.Join(rawTableNames(t, dbPath), ","); got != "pending_creation,projects" {
			t.Fatalf("partial migration persisted: %q", got)
		}
		// Retrying inspection completes the migration atomically and preserves legacy records.
		contains(t, run(t, home, true, nil, "list"), "legacy", "2026-09-14", "completed")
		assertFullSchema(t, dbPath)
	})

	t.Run("interrupted-v3-column-migration-rolls-back-atomically", func(t *testing.T) {
		home := t.TempDir()
		dbPath := testDBPath(home)
		source := filepath.Join(home, "experiments", "2026-09-14-rem")
		if err := os.MkdirAll(source, 0755); err != nil {
			t.Fatal(err)
		}
		id, err := directoryIdentity(source)
		if err != nil {
			t.Fatal(err)
		}
		execRawSQLite(t, dbPath,
			`CREATE TABLE projects (
				sequence INTEGER PRIMARY KEY AUTOINCREMENT,
				name TEXT NOT NULL UNIQUE, created_date TEXT NOT NULL,
				status TEXT NOT NULL, location TEXT NOT NULL UNIQUE
			)`,
			`CREATE TABLE pending_creation (
				singleton INTEGER PRIMARY KEY CHECK(singleton=1), name TEXT NOT NULL,
				created_date TEXT NOT NULL, location TEXT NOT NULL, device TEXT, inode TEXT
			)`,
			`CREATE TABLE pending_promotion (
				singleton INTEGER PRIMARY KEY CHECK(singleton=1), name TEXT NOT NULL,
				source TEXT NOT NULL, target TEXT NOT NULL, device TEXT NOT NULL, inode TEXT NOT NULL
			)`,
			`CREATE TABLE pending_removal (
				singleton INTEGER PRIMARY KEY CHECK(singleton=1), name TEXT NOT NULL,
				source TEXT NOT NULL, target TEXT NOT NULL DEFAULT '', device TEXT NOT NULL, inode TEXT NOT NULL,
				in_flight INTEGER NOT NULL DEFAULT 0 CHECK(in_flight IN (0,1))
			)`,
			`INSERT INTO projects(name,created_date,status,location) VALUES('rem','2026-09-14','active','`+source+`')`,
			`INSERT INTO pending_removal(singleton,name,source,target,device,inode,in_flight) VALUES(1,'rem','`+source+`','','`+id.device+`','`+id.inode+`',1)`,
		)
		out, err := invoke(home, []string{"HATCH_TEST_INTERRUPT=during-schema-init"}, "list")
		if err == nil || !strings.Contains(err.Error(), "86") {
			t.Fatalf("v3 migration fault did not fire: %s %v", out, err)
		}
		// Uncommitted ALTER TABLE must roll back cleanly.
		uri := url.URL{Scheme: "file", Path: dbPath}
		db, err := sql.Open("sqlite", uri.String()+"?mode=ro")
		if err != nil {
			t.Fatal(err)
		}
		var hasTrashInfo, identityCols int
		err = db.QueryRow(`SELECT count(*) FROM pragma_table_info('pending_removal') WHERE name='trash_info'`).Scan(&hasTrashInfo)
		if err == nil {
			err = db.QueryRow(`SELECT count(*) FROM pragma_table_info('projects') WHERE name IN ('device','inode')`).Scan(&identityCols)
		}
		db.Close()
		if err != nil {
			t.Fatal(err)
		}
		if hasTrashInfo != 0 || identityCols != 0 {
			t.Fatalf("uncommitted column migrations persisted: trash_info=%d identity=%d", hasTrashInfo, identityCols)
		}
		// Retrying completes migration atomically and preserves pending removal evidence.
		contains(t, run(t, home, false, nil, "list"), "uncertain interrupted removal", "rem", source)
		assertFullSchema(t, dbPath)
	})
}

func TestLegacySchemaMigrationRetainsRecordsAndPendingEvidence(t *testing.T) {
	const (
		v1Projects = `CREATE TABLE projects (
			sequence INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT NOT NULL UNIQUE, created_date TEXT NOT NULL,
			status TEXT NOT NULL, location TEXT NOT NULL UNIQUE
		)`
		v1PendingCreation = `CREATE TABLE pending_creation (
			singleton INTEGER PRIMARY KEY CHECK(singleton=1), name TEXT NOT NULL,
			created_date TEXT NOT NULL, location TEXT NOT NULL, device TEXT, inode TEXT
		)`
		v2PendingPromotion = `CREATE TABLE pending_promotion (
			singleton INTEGER PRIMARY KEY CHECK(singleton=1), name TEXT NOT NULL,
			source TEXT NOT NULL, target TEXT NOT NULL, device TEXT NOT NULL, inode TEXT NOT NULL
		)`
		v3PendingRemoval = `CREATE TABLE pending_removal (
			singleton INTEGER PRIMARY KEY CHECK(singleton=1), name TEXT NOT NULL,
			source TEXT NOT NULL, target TEXT NOT NULL DEFAULT '', device TEXT NOT NULL, inode TEXT NOT NULL,
			in_flight INTEGER NOT NULL DEFAULT 0 CHECK(in_flight IN (0,1))
		)`
	)

	t.Run("v1-recovers-pending-creation-and-retains-projects", func(t *testing.T) {
		home := t.TempDir()
		dbPath := testDBPath(home)
		existingLoc := filepath.Join(home, "experiments", "2026-09-13-old")
		pendingLoc := filepath.Join(home, "experiments", "2026-09-14-pending")
		if err := os.MkdirAll(existingLoc, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(pendingLoc, 0755); err != nil {
			t.Fatal(err)
		}
		id, err := directoryIdentity(pendingLoc)
		if err != nil {
			t.Fatal(err)
		}
		execRawSQLite(t, dbPath,
			v1Projects,
			v1PendingCreation,
			`INSERT INTO projects(name,created_date,status,location) VALUES('old','2026-09-13','abandoned','`+existingLoc+`')`,
			`INSERT INTO pending_creation(singleton,name,created_date,location,device,inode) VALUES(1,'pending','2026-09-14','`+pendingLoc+`','`+id.device+`','`+id.inode+`')`,
		)
		out := run(t, home, true, nil, "list")
		contains(t, out, "old", "abandoned", "pending", "active")
		assertFullSchema(t, dbPath)
	})

	t.Run("v2-retains-uncertain-pending-promotion", func(t *testing.T) {
		home := t.TempDir()
		dbPath := testDBPath(home)
		source := filepath.Join(home, "experiments", "2026-09-14-promo")
		target := filepath.Join(home, "promoted", "promo")
		if err := os.MkdirAll(source, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(target, 0755); err != nil {
			t.Fatal(err)
		}
		id, err := directoryIdentity(source)
		if err != nil {
			t.Fatal(err)
		}
		execRawSQLite(t, dbPath,
			v1Projects,
			v1PendingCreation,
			v2PendingPromotion,
			`INSERT INTO projects(name,created_date,status,location) VALUES('promo','2026-09-14','active','`+source+`')`,
			`INSERT INTO pending_promotion(singleton,name,source,target,device,inode) VALUES(1,'promo','`+source+`','`+target+`','`+id.device+`','`+id.inode+`')`,
		)
		// Both source and target exist, so promotion evidence must remain blocked and preserved.
		contains(t, run(t, home, false, nil, "list"), "uncertain interrupted promotion", "promo", source, target)
		assertFullSchema(t, dbPath)
	})

	t.Run("v3-adds-trash-info-and-retains-pending-removal", func(t *testing.T) {
		home := t.TempDir()
		dbPath := testDBPath(home)
		source := filepath.Join(home, "experiments", "2026-09-14-rem")
		if err := os.MkdirAll(source, 0755); err != nil {
			t.Fatal(err)
		}
		id, err := directoryIdentity(source)
		if err != nil {
			t.Fatal(err)
		}
		execRawSQLite(t, dbPath,
			v1Projects,
			v1PendingCreation,
			v2PendingPromotion,
			v3PendingRemoval,
			`INSERT INTO projects(name,created_date,status,location) VALUES('rem','2026-09-14','active','`+source+`')`,
			`INSERT INTO pending_removal(singleton,name,source,target,device,inode,in_flight) VALUES(1,'rem','`+source+`','','`+id.device+`','`+id.inode+`',1)`,
		)
		// in_flight=1 macOS removal evidence must be preserved across the trash_info migration.
		contains(t, run(t, home, false, nil, "list"), "uncertain interrupted removal", "rem", source)
		assertFullSchema(t, dbPath)
	})
}

func TestDanglingRegistrySymlink(t *testing.T) {
	home := resolvedTempDir(t)
	path := testDBPath(home)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(home, "registry.db")
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"list"}, {"path", "alpha"}, {"new", "alpha"}} {
		assertPath(t, home, nil, "", "dangling symlink", args...)
		absent(t, target, filepath.Join(home, "experiments"))
	}
	// A restored registry can still be used through the same link.
	if err := os.WriteFile(target, nil, 0600); err != nil {
		t.Fatal(err)
	}
	run(t, home, true, nil, "new", "alpha")
	contains(t, run(t, home, true, nil, "list"), "alpha")
	assertFullSchema(t, target)
}

func TestFreshInspectionSideEffectFreeWithExistingStorageDir(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, ".local", "share", "hatch")
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	contains(t, run(t, home, true, nil, "list"), "No experimental projects tracked.")
	contains(t, run(t, home, false, nil, "info", "missing"), "unknown experimental project")
	contains(t, run(t, home, false, nil, "path", "missing"), "unknown experimental project")
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 0 {
		t.Fatalf("inspection created side effects in empty storage dir: %v %v", entries, err)
	}
	absent(t, filepath.Join(home, "experiments"))
}

func TestMalformedDatabasesNotMasked(t *testing.T) {
	cases := []struct {
		name     string
		setup    func(t *testing.T, dbPath string) []byte
		wantText string
		checkRaw func(t *testing.T, dbPath string, before []byte)
	}{
		{
			name: "non-sqlite-bytes",
			setup: func(t *testing.T, dbPath string) []byte {
				data := []byte("not a database")
				if err := os.MkdirAll(filepath.Dir(dbPath), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(dbPath, data, 0600); err != nil {
					t.Fatal(err)
				}
				return data
			},
			wantText: "database",
			checkRaw: func(t *testing.T, dbPath string, before []byte) {
				after, err := os.ReadFile(dbPath)
				if err != nil || !bytes.Equal(before, after) {
					t.Fatalf("non-sqlite file was modified: %v", err)
				}
			},
		},
		{
			name: "truncated-sqlite-file",
			setup: func(t *testing.T, dbPath string) []byte {
				execRawSQLite(t, dbPath, `CREATE TABLE projects (sequence INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL UNIQUE, created_date TEXT NOT NULL, status TEXT NOT NULL, location TEXT NOT NULL UNIQUE)`)
				full, err := os.ReadFile(dbPath)
				if err != nil {
					t.Fatal(err)
				}
				truncated := full[:64]
				if err := os.WriteFile(dbPath, truncated, 0600); err != nil {
					t.Fatal(err)
				}
				return truncated
			},
			wantText: "database",
			checkRaw: func(t *testing.T, dbPath string, before []byte) {
				after, err := os.ReadFile(dbPath)
				if err != nil || !bytes.Equal(before, after) {
					t.Fatalf("truncated file was modified: %v", err)
				}
			},
		},
		{
			name: "truncated-after-schema-page",
			setup: func(t *testing.T, dbPath string) []byte {
				execRawSQLite(t, dbPath,
					`CREATE TABLE projects (sequence INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL UNIQUE, created_date TEXT NOT NULL, status TEXT NOT NULL, location TEXT NOT NULL UNIQUE)`,
					`CREATE TABLE pending_creation (singleton INTEGER PRIMARY KEY CHECK(singleton=1), name TEXT NOT NULL, created_date TEXT NOT NULL, location TEXT NOT NULL, device TEXT, inode TEXT)`,
					`CREATE TABLE pending_promotion (singleton INTEGER PRIMARY KEY CHECK(singleton=1), name TEXT NOT NULL, source TEXT NOT NULL, target TEXT NOT NULL, device TEXT NOT NULL, inode TEXT NOT NULL)`,
					`CREATE TABLE pending_removal (singleton INTEGER PRIMARY KEY CHECK(singleton=1), name TEXT NOT NULL, source TEXT NOT NULL, target TEXT NOT NULL DEFAULT '', device TEXT NOT NULL, inode TEXT NOT NULL, in_flight INTEGER NOT NULL DEFAULT 0 CHECK(in_flight IN (0,1)), trash_info TEXT NOT NULL DEFAULT '')`,
					`INSERT INTO projects(name,created_date,status,location) VALUES('alpha','2026-09-14','active','/tmp/alpha')`,
				)
				full, err := os.ReadFile(dbPath)
				if err != nil {
					t.Fatal(err)
				}
				if len(full) <= 4096 {
					t.Fatalf("expected multi-page sqlite database, got %d bytes", len(full))
				}
				truncated := full[:4096]
				if err := os.WriteFile(dbPath, truncated, 0600); err != nil {
					t.Fatal(err)
				}
				return truncated
			},
			wantText: "database",
		},
		{
			name: "corrupted-schema-page",
			setup: func(t *testing.T, dbPath string) []byte {
				execRawSQLite(t, dbPath, `CREATE TABLE projects (sequence INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL UNIQUE, created_date TEXT NOT NULL, status TEXT NOT NULL, location TEXT NOT NULL UNIQUE)`)
				data, err := os.ReadFile(dbPath)
				if err != nil {
					t.Fatal(err)
				}
				// Corrupt the page 1 B-tree header bytes right after the 100-byte DB header.
				for i := 100; i < 120 && i < len(data); i++ {
					data[i] = 0xFF
				}
				if err := os.WriteFile(dbPath, data, 0600); err != nil {
					t.Fatal(err)
				}
				return data
			},
			wantText: "database",
		},
		{
			name: "unrelated-sqlite-database",
			setup: func(t *testing.T, dbPath string) []byte {
				execRawSQLite(t, dbPath, `CREATE TABLE bookmarks (id INTEGER PRIMARY KEY, url TEXT)`)
				return nil
			},
			wantText: "malformed registry database",
			checkRaw: func(t *testing.T, dbPath string, _ []byte) {
				if got := strings.Join(rawTableNames(t, dbPath), ","); got != "bookmarks" {
					t.Fatalf("unrelated database was modified: tables=%q", got)
				}
			},
		},
		{
			name: "unrelated-table-with-sqlite-prefix",
			setup: func(t *testing.T, dbPath string) []byte {
				execRawSQLite(t, dbPath, `CREATE TABLE sqlitecache (id INTEGER PRIMARY KEY)`)
				return nil
			},
			wantText: "malformed registry database",
			checkRaw: func(t *testing.T, dbPath string, _ []byte) {
				if got := strings.Join(rawTableNames(t, dbPath), ","); got != "sqlitecache" {
					t.Fatalf("unrelated database was modified: tables=%q", got)
				}
			},
		},
		{
			name: "malformed-projects-table",
			setup: func(t *testing.T, dbPath string) []byte {
				execRawSQLite(t, dbPath, `CREATE TABLE projects (id INTEGER PRIMARY KEY)`)
				return nil
			},
			wantText: "malformed registry database",
			checkRaw: func(t *testing.T, dbPath string, _ []byte) {
				if got := strings.Join(rawTableNames(t, dbPath), ","); got != "projects" {
					t.Fatalf("malformed database was mutated: tables=%q", got)
				}
			},
		},
		{
			name: "malformed-pending-removal-table",
			setup: func(t *testing.T, dbPath string) []byte {
				execRawSQLite(t, dbPath, `CREATE TABLE pending_removal (singleton INTEGER PRIMARY KEY)`)
				return nil
			},
			wantText: "malformed registry database",
			checkRaw: func(t *testing.T, dbPath string, _ []byte) {
				if got := strings.Join(rawTableNames(t, dbPath), ","); got != "pending_removal" {
					t.Fatalf("malformed database was mutated: tables=%q", got)
				}
			},
		},
		{
			name: "view-colliding-with-projects",
			setup: func(t *testing.T, dbPath string) []byte {
				execRawSQLite(t, dbPath, `CREATE VIEW projects AS SELECT 1 AS id`)
				return nil
			},
			wantText: "malformed registry database",
		},
		{
			name: "directory-at-db-path",
			setup: func(t *testing.T, dbPath string) []byte {
				if err := os.MkdirAll(dbPath, 0700); err != nil {
					t.Fatal(err)
				}
				return nil
			},
			wantText: "database",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			dbPath := testDBPath(home)
			before := tc.setup(t, dbPath)
			for _, args := range [][]string{{"list"}, {"info", "alpha"}, {"new", "alpha"}} {
				out := run(t, home, false, nil, args...)
				contains(t, strings.ToLower(out), tc.wantText)
			}
			if tc.checkRaw != nil {
				tc.checkRaw(t, dbPath, before)
			}
		})
	}
}

func TestConcurrentInspectionOnZeroByteDatabase(t *testing.T) {
	home := t.TempDir()
	dbPath := testDBPath(home)
	if err := os.MkdirAll(filepath.Dir(dbPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dbPath, nil, 0600); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan string, 10)
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out, err := invoke(home, nil, "list")
			if err != nil || !strings.Contains(out, "No experimental projects tracked.") {
				errs <- out + " / " + err.Error()
			}
		}()
	}
	wg.Wait()
	close(errs)
	for msg := range errs {
		t.Fatalf("concurrent list on empty DB failed: %s", msg)
	}
	assertFullSchema(t, dbPath)
}

func TestBrowserLoadInitializesZeroByteDatabase(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, ".local", "share", "hatch")
	dbPath := filepath.Join(root, "hatch.db")
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dbPath, nil, 0600); err != nil {
		t.Fatal(err)
	}
	candidates, err := loadBrowserCandidates(root, filepath.Join(home, "experiments"))
	if err != nil {
		t.Fatalf("loadBrowserCandidates on 0-byte DB: %v", err)
	}
	if len(candidates) != 0 {
		t.Fatalf("expected 0 candidates, got %v", candidates)
	}
	assertFullSchema(t, dbPath)
}
