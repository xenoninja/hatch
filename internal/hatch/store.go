package hatch

import (
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	_ "modernc.org/sqlite"
)

type project struct {
	Name, Date, Status, Location string
	Device, Inode                sql.NullString
}
type store struct {
	db          *sql.DB
	lock        *os.File
	experiments string
}

// Only a missing directory entry permits initialization. A dangling link
// can point to an existing registry on a temporarily unavailable volume.
func registryExists(path string) (bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			return false, fmt.Errorf("registry database %s: dangling symlink: %w", path, err)
		} else if err != nil {
			return false, err
		}
	}
	return true, nil
}

func openStore(root, experiments string, create bool) (*store, error) {
	path := filepath.Join(root, "hatch.db")
	exists, err := registryExists(path)
	if err != nil || (!create && !exists) {
		return nil, err
	}
	if create {
		if err := makeDurableDirectories(root, 0700); err != nil {
			return nil, err
		}
	}
	lock, err := os.OpenFile(filepath.Join(root, "mutation.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		lock.Close()
		return nil, err
	}
	exists, err = registryExists(path)
	if err != nil || (!create && !exists) {
		lock.Close()
		return nil, err
	}
	mode := "rw"
	if !exists {
		mode = "rwc"
	}
	uri := url.URL{Scheme: "file", Path: path}
	db, err := sql.Open("sqlite", uri.String()+"?mode="+mode)
	if err != nil {
		lock.Close()
		return nil, err
	}
	s := &store{db: db, lock: lock, experiments: experiments}
	db.SetMaxOpenConns(1)
	if _, err = db.Exec(`PRAGMA synchronous=FULL; PRAGMA busy_timeout=5000;`); err != nil {
		s.close()
		return nil, err
	}
	interrupt("before-schema-init")
	changed, err := ensureStoreSchema(db)
	if err != nil {
		s.close()
		return nil, err
	}
	if create || changed {
		if err := syncDirectory(root); err != nil {
			s.close()
			return nil, err
		}
	}
	return s, nil
}

type storeTable struct {
	name            string
	ddl             string
	requiredColumns []string
}

var storeTables = []storeTable{
	{
		name: "projects",
		ddl: `CREATE TABLE IF NOT EXISTS projects (
   sequence INTEGER PRIMARY KEY AUTOINCREMENT,
   name TEXT NOT NULL UNIQUE, created_date TEXT NOT NULL,
   status TEXT NOT NULL, location TEXT NOT NULL UNIQUE,
   device TEXT, inode TEXT
  )`,
		requiredColumns: []string{"sequence", "name", "created_date", "status", "location"},
	},
	{
		name: "pending_creation",
		ddl: `CREATE TABLE IF NOT EXISTS pending_creation (
   singleton INTEGER PRIMARY KEY CHECK(singleton=1), name TEXT NOT NULL,
   created_date TEXT NOT NULL, location TEXT NOT NULL, device TEXT, inode TEXT
  )`,
		requiredColumns: []string{"singleton", "name", "created_date", "location", "device", "inode"},
	},
	{
		name: "pending_promotion",
		ddl: `CREATE TABLE IF NOT EXISTS pending_promotion (
 singleton INTEGER PRIMARY KEY CHECK(singleton=1), name TEXT NOT NULL,
 source TEXT NOT NULL, target TEXT NOT NULL, device TEXT NOT NULL, inode TEXT NOT NULL
 )`,
		requiredColumns: []string{"singleton", "name", "source", "target", "device", "inode"},
	},
	{
		name: "pending_removal",
		ddl: `CREATE TABLE IF NOT EXISTS pending_removal (
 singleton INTEGER PRIMARY KEY CHECK(singleton=1), name TEXT NOT NULL,
 source TEXT NOT NULL, target TEXT NOT NULL DEFAULT '', device TEXT NOT NULL, inode TEXT NOT NULL,
 in_flight INTEGER NOT NULL DEFAULT 0 CHECK(in_flight IN (0,1)),
 trash_info TEXT NOT NULL DEFAULT ''
 )`,
		requiredColumns: []string{"singleton", "name", "source", "target", "device", "inode", "in_flight"},
	},
}

// Initialize or migrate all supported registry schema versions atomically under
// the registry lock. Existing records and pending evidence are preserved, while
// malformed or unrelated databases fail without being modified.
func ensureStoreSchema(db *sql.DB) (bool, error) {
	tx, err := db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	existing, err := existingSchemaTables(tx)
	if err != nil {
		return false, err
	}
	existingColumns := make(map[string]map[string]bool, len(storeTables))
	for _, table := range storeTables {
		if !existing[table.name] {
			continue
		}
		columns, err := tableColumns(tx, table.name)
		if err != nil {
			return false, err
		}
		for _, col := range table.requiredColumns {
			if !columns[col] {
				return false, fmt.Errorf("malformed registry database: table %q missing required column %q", table.name, col)
			}
		}
		existingColumns[table.name] = columns
	}
	changed := false
	for _, table := range storeTables {
		if existing[table.name] {
			continue
		}
		if _, err := tx.Exec(table.ddl); err != nil {
			return false, err
		}
		changed = true
	}

	migrated, err := migrateStoreSchema(tx, existingColumns)
	if err != nil {
		return false, err
	}
	changed = changed || migrated
	if changed {
		interrupt("during-schema-init")
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return changed, nil
}

func migrateStoreSchema(tx *sql.Tx, existingColumns map[string]map[string]bool) (bool, error) {
	changed := false
	// Existing registries predate persisted project directory identity.
	if cols := existingColumns["projects"]; cols != nil {
		for _, column := range []string{"device", "inode"} {
			if !cols[column] {
				if _, err := tx.Exec(`ALTER TABLE projects ADD COLUMN ` + column + ` TEXT`); err != nil {
					return false, err
				}
				cols[column] = true
				changed = true
			}
		}
	}
	// Existing macOS registries predate durable Linux trash metadata receipts.
	if cols := existingColumns["pending_removal"]; cols != nil && !cols["trash_info"] {
		if _, err := tx.Exec(`ALTER TABLE pending_removal ADD COLUMN trash_info TEXT NOT NULL DEFAULT ''`); err != nil {
			return false, err
		}
		cols["trash_info"] = true
		changed = true
	}
	return changed, nil
}

func existingSchemaTables(tx *sql.Tx) (map[string]bool, error) {
	known := make(map[string]bool, len(storeTables))
	for _, table := range storeTables {
		known[table.name] = true
	}
	rows, err := tx.Query(`SELECT type, name FROM sqlite_master WHERE name NOT GLOB 'sqlite_*'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	existing := make(map[string]bool, len(storeTables))
	for rows.Next() {
		var objType, name string
		if err := rows.Scan(&objType, &name); err != nil {
			return nil, err
		}
		lower := strings.ToLower(name)
		switch objType {
		case "table":
			if !known[lower] {
				return nil, fmt.Errorf("malformed registry database: unexpected table %q", name)
			}
			existing[lower] = true
		case "view":
			return nil, fmt.Errorf("malformed registry database: unexpected view %q", name)
		case "index", "trigger":
			if known[lower] {
				return nil, fmt.Errorf("malformed registry database: unexpected %s %q", objType, name)
			}
		}
	}
	return existing, rows.Err()
}

func tableColumns(tx *sql.Tx, table string) (map[string]bool, error) {
	rows, err := tx.Query(`SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	columns := make(map[string]bool)
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		columns[strings.ToLower(name)] = true
	}
	return columns, rows.Err()
}

func (s *store) close() { s.db.Close(); s.lock.Close() }

func (s *store) info(name string) (project, error) {
	var p project
	err := s.db.QueryRow(`SELECT name,created_date,status,location,device,inode FROM projects WHERE name=?`, name).Scan(&p.Name, &p.Date, &p.Status, &p.Location, &p.Device, &p.Inode)
	if errors.Is(err, sql.ErrNoRows) {
		return p, fmt.Errorf("unknown experimental project %q", name)
	}
	return p, err
}

func (s *store) list() ([]project, error) {
	// The unique sequence is a total creation order, including same-date
	// creations and clock changes; no date-based tie breaker is needed.
	rows, err := s.db.Query(`SELECT name,created_date,status,location,device,inode FROM projects ORDER BY sequence DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var projects []project
	for rows.Next() {
		var p project
		if err := rows.Scan(&p.Name, &p.Date, &p.Status, &p.Location, &p.Device, &p.Inode); err != nil {
			return nil, err
		}
		projects = append(projects, p)
	}
	return projects, rows.Err()
}

// Sync readable ancestors, including existing ones: an earlier invocation
// may have stopped between mkdir and syncing its parent. Before creating
// anything, require the nearest existing ancestor to be syncable. Thus Hatch
// never creates entries directly inside an unreadable ancestor; those farther
// up the tree can safely terminate the sync walk (with stable permissions).
func makeDurableDirectories(path string, mode os.FileMode) error {
	for parent := path; ; parent = filepath.Dir(parent) {
		_, err := os.Stat(parent)
		if err == nil {
			if err := syncDirectory(parent); err != nil {
				return err
			}
			break
		}
		if !errors.Is(err, os.ErrNotExist) || parent == filepath.Dir(parent) {
			return err
		}
	}
	if err := os.MkdirAll(path, mode); err != nil {
		return err
	}
	interrupt("before-storage-sync")
	for current := path; ; current = filepath.Dir(current) {
		if err := syncDirectory(current); err != nil {
			if current != path && errors.Is(err, os.ErrPermission) {
				return nil
			}
			return err
		}
		if current == filepath.Dir(current) {
			return nil
		}
	}
}

// The test build can inject a directory sync failure at this filesystem boundary.
var syncDirectoryHandle = func(f *os.File) error { return f.Sync() }

func openSyncDirectory(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_DIRECTORY, 0)
	if err != nil {
		return nil, err
	}
	if err := syncDirectoryHandle(f); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func syncMoveParents(source, target string) error {
	for _, parent := range []string{filepath.Dir(source), filepath.Dir(target)} {
		if err := syncDirectory(parent); err != nil {
			return err
		}
	}
	return nil
}

func syncDirectory(path string) error {
	f, err := openSyncDirectory(path)
	if err != nil {
		return err
	}
	return f.Close()
}

type directoryID struct{ device, inode string }

func (p project) recordedIdentity() (directoryID, bool, error) {
	if !p.Device.Valid && !p.Inode.Valid {
		return directoryID{}, false, nil
	}
	if !p.Device.Valid || !p.Inode.Valid || p.Device.String == "" || p.Inode.String == "" {
		return directoryID{}, false, fmt.Errorf("project %q has incomplete recorded directory identity; manual investigation required", p.Name)
	}
	return directoryID{p.Device.String, p.Inode.String}, true, nil
}

func (s *store) pendingProjectMatches(name, source string, expected directoryID) (bool, error) {
	if expected.device == "" || expected.inode == "" {
		return false, nil
	}
	var p project
	err := s.db.QueryRow(`SELECT name,created_date,status,location,device,inode FROM projects WHERE name=?`, name).Scan(&p.Name, &p.Date, &p.Status, &p.Location, &p.Device, &p.Inode)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if p.Location != source {
		return false, nil
	}
	if err := guardMutableProject(p); err != nil {
		return false, nil
	}
	recorded, hasRecorded, err := p.recordedIdentity()
	if err != nil {
		return false, nil
	}
	if hasRecorded && recorded != expected {
		return false, nil
	}
	return true, nil
}

func directoryIdentity(path string) (directoryID, error) {
	return readDirectoryIdentity(path, true)
}

// Existing records and intents with a numeric device ID must still be checked
// against that ID. An inode alone cannot identify the original volume.
func directoryIdentityFor(path string, expected directoryID) (directoryID, error) {
	return readDirectoryIdentity(path, expected.device == "" || strings.HasPrefix(expected.device, volumeUUIDPrefix))
}

const volumeUUIDPrefix = "uuid:"

func readDirectoryIdentity(path string, persistent bool) (directoryID, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return directoryID{}, err
	}
	if !info.IsDir() {
		return directoryID{}, fmt.Errorf("not a directory: %s", path)
	}
	stat := info.Sys().(*syscall.Stat_t)
	id := directoryID{fmt.Sprint(stat.Dev), fmt.Sprint(stat.Ino)}
	if persistent {
		uuid, err := directoryVolumeUUID(path, info)
		if err != nil {
			return directoryID{}, err
		}
		if uuid != "" {
			id.device = volumeUUIDPrefix + uuid
		}
	}
	return id, nil
}

func fileIdentity(path string) (directoryID, error) {
	info, err := os.Stat(path)
	if err != nil {
		return directoryID{}, err
	}
	stat := info.Sys().(*syscall.Stat_t)
	return directoryID{fmt.Sprint(stat.Dev), fmt.Sprint(stat.Ino)}, nil
}

func (s *store) create(name, date string) (project, error) {
	p := project{Name: name, Date: date, Status: "active", Location: filepath.Join(s.experiments, date+"-"+name)}
	var count int
	if err := s.db.QueryRow(`SELECT count(*) FROM projects WHERE name=?`, name).Scan(&count); err != nil {
		return p, err
	}
	if count != 0 {
		return p, fmt.Errorf("experimental project %q is already tracked", name)
	}
	if _, err := os.Lstat(p.Location); err == nil {
		return p, fmt.Errorf("destination already exists: %s", p.Location)
	} else if !errors.Is(err, os.ErrNotExist) {
		return p, err
	}
	if err := s.guardIndependentLocation(p.Location, ""); err != nil {
		return p, err
	}
	if err := makeDurableDirectories(s.experiments, 0755); err != nil {
		return p, err
	}
	if _, err := s.db.Exec(`INSERT INTO pending_creation(singleton,name,created_date,location) VALUES(1,?,?,?)`, name, date, p.Location); err != nil {
		return p, err
	}
	interrupt("before-directory")
	if err := os.Mkdir(p.Location, 0755); err != nil {
		// Keep intent if the path appeared: ownership is uncertain and recovery must block.
		return p, fmt.Errorf("create %s: %w", p.Location, err)
	}
	interrupt("after-directory")
	if err := syncDirectory(p.Location); err != nil {
		return p, err
	}
	if err := syncDirectory(s.experiments); err != nil {
		return p, err
	}
	identity, err := directoryIdentity(p.Location)
	if err != nil {
		return p, err
	}
	if _, err := s.db.Exec(`UPDATE pending_creation SET device=?,inode=? WHERE singleton=1`, identity.device, identity.inode); err != nil {
		return p, err
	}
	interrupt("before-registry")
	p.Device = sql.NullString{String: identity.device, Valid: true}
	p.Inode = sql.NullString{String: identity.inode, Valid: true}
	if err := s.completeCreation(p); err != nil {
		return p, err
	}
	interrupt("after-registry")
	return p, nil
}

func (s *store) completeCreation(p project) error {
	identity, recorded, err := p.recordedIdentity()
	if err != nil {
		return fmt.Errorf("cannot register experimental project %q at %s: %w; files and pending evidence preserved", p.Name, p.Location, err)
	}
	if !recorded {
		return fmt.Errorf("cannot register experimental project %q at %s: missing directory identity; files and pending evidence preserved; manual investigation required", p.Name, p.Location)
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO projects(name,created_date,status,location,device,inode) VALUES(?,?,?,?,?,?)`, p.Name, p.Date, p.Status, p.Location, identity.device, identity.inode); err != nil {
		return fmt.Errorf("cannot register experimental project %q at %s: %w; files and pending evidence preserved; manual investigation required", p.Name, p.Location, err)
	}
	if _, err := tx.Exec(`DELETE FROM pending_creation WHERE singleton=1`); err != nil {
		return err
	}
	interrupt("during-registry")
	return tx.Commit()
}

func (s *store) reconcile() error {
	if err := s.reconcileRemoval(); err != nil {
		return err
	}
	if err := s.reconcilePromotion(); err != nil {
		return err
	}
	var p project
	var dev, ino sql.NullString
	err := s.db.QueryRow(`SELECT name,created_date,location,device,inode FROM pending_creation WHERE singleton=1`).Scan(&p.Name, &p.Date, &p.Location, &dev, &ino)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	expected := directoryID{dev.String, ino.String}
	actual, err := directoryIdentityFor(p.Location, expected)
	if errors.Is(err, os.ErrNotExist) && !dev.Valid && !ino.Valid {
		_, err = s.db.Exec(`DELETE FROM pending_creation WHERE singleton=1`)
		return err
	}
	if err != nil || !dev.Valid || !ino.Valid || dev.String == "" || ino.String == "" || actual != expected {
		return fmt.Errorf("uncertain interrupted creation of %q at %s; files preserved, mutations blocked (pending evidence in registry); manual investigation required", p.Name, p.Location)
	}
	p.Status = "active"
	p.Device, p.Inode = dev, ino
	return s.completeCreation(p)
}
