package hatch

import (
	"database/sql"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestAtomicMigrationPreservesLegacyPendingPromotionAndUpdatesIdentity(t *testing.T) {
	home := resolvedTempDir(t)
	dbPath := testDBPath(home)
	source := filepath.Join(home, "experiments", "2026-09-14-legacy-promo")
	target := filepath.Join(home, "promoted", "legacy-promo")
	if err := os.MkdirAll(filepath.Dir(source), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(target, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "keep.txt"), []byte("moved"), 0600); err != nil {
		t.Fatal(err)
	}
	id, err := readDirectoryIdentity(target, false)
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
		`INSERT INTO projects(name,created_date,status,location) VALUES('legacy-promo','2026-09-14','active','`+source+`')`,
		`INSERT INTO pending_promotion(singleton,name,source,target,device,inode) VALUES(1,'legacy-promo','`+source+`','`+target+`','`+id.device+`','`+id.inode+`')`,
	)

	// Interrupted schema migration must roll back both new tables and identity columns atomically.
	out, err := invoke(home, []string{"HATCH_TEST_INTERRUPT=during-schema-init"}, "list")
	if err == nil || !strings.Contains(err.Error(), "86") {
		t.Fatalf("expected schema migration interrupt, got %s %v", out, err)
	}
	if got := strings.Join(rawTableNames(t, dbPath), ","); got != "pending_creation,pending_promotion,projects" {
		t.Fatalf("partial table migration persisted: %q", got)
	}
	uri := url.URL{Scheme: "file", Path: dbPath}
	roDB, err := sql.Open("sqlite", uri.String()+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	var identityCols int
	err = roDB.QueryRow(`SELECT count(*) FROM pragma_table_info('projects') WHERE name IN ('device','inode')`).Scan(&identityCols)
	roDB.Close()
	if err != nil || identityCols != 0 {
		t.Fatalf("uncommitted projects identity columns persisted: count=%d err=%v", identityCols, err)
	}

	// Retrying completes schema migration atomically and finishes legacy pending promotion.
	contains(t, run(t, home, true, nil, "list"), "legacy-promo", "promoted")
	assertFullSchema(t, dbPath)
	contains(t, run(t, home, true, nil, "info", "legacy-promo"), "Status: promoted", "Location: "+target)

	roDB, err = sql.Open("sqlite", uri.String()+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer roDB.Close()
	var dev, ino sql.NullString
	if err := roDB.QueryRow(`SELECT device,inode FROM projects WHERE name='legacy-promo'`).Scan(&dev, &ino); err != nil {
		t.Fatal(err)
	}
	if !dev.Valid || !ino.Valid || dev.String != id.device || ino.String != id.inode {
		t.Fatalf("expected backfilled identity (%s,%s), got (%v,%v)", id.device, id.inode, dev, ino)
	}
}

func TestPromotionPreOpenedParentsWithIdentityAndLegacyTrust(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory read permissions")
	}

	t.Run("legacy-trust-succeeds-when-dest-becomes-0300-after-move", func(t *testing.T) {
		home := resolvedTempDir(t)
		source := filepath.Join(home, "experiments", "2026-01-01-legacy")
		if err := os.MkdirAll(source, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(source, "note.txt"), []byte("legacy data"), 0600); err != nil {
			t.Fatal(err)
		}
		origID, err := directoryIdentity(source)
		if err != nil {
			t.Fatal(err)
		}
		seedLegacyRegistry(t, home, []struct{ name, date, status, location string }{
			{"legacy", "2026-01-01", "active", source},
		})

		destParent := filepath.Join(home, "dest-parent")
		if err := os.Mkdir(destParent, 0700); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(destParent, 0700) })
		target := filepath.Join(destParent, "legacy-promoted")

		out := run(t, home, true, []string{"HATCH_TEST_CHMOD_AFTER_MOVE=" + destParent}, "promote", "legacy", target, "--trust-legacy-directory")
		contains(t, out, "Status: promoted", "Location: "+target)
		absent(t, source)
		gotID, err := directoryIdentity(target)
		if err != nil || gotID != origID {
			t.Fatalf("promoted target identity mismatch: got %v want %v (err %v)", gotID, origID, err)
		}
		// Registry must be unblocked and identity persisted.
		contains(t, run(t, home, true, nil, "list"), "legacy", "promoted")
	})

	t.Run("unreadable-dest-parent-fails-before-intent-and-leaves-legacy-unverified", func(t *testing.T) {
		home := resolvedTempDir(t)
		source := filepath.Join(home, "experiments", "2026-01-01-legacy")
		if err := os.MkdirAll(source, 0755); err != nil {
			t.Fatal(err)
		}
		seedLegacyRegistry(t, home, []struct{ name, date, status, location string }{
			{"legacy", "2026-01-01", "active", source},
		})

		destParent := filepath.Join(home, "unreadable-dest")
		if err := os.Mkdir(destParent, 0300); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(destParent, 0700) })
		target := filepath.Join(destParent, "legacy-promoted")

		contains(t, run(t, home, false, nil, "promote", "legacy", target, "--trust-legacy-directory"), "promotion destination parent")
		absent(t, target)
		// Registry stays unblocked and legacy record remains unverified.
		contains(t, run(t, home, true, nil, "info", "legacy"), "Status: active")
		contains(t, run(t, home, false, nil, "promote", "legacy", filepath.Join(home, "ok-target")), "legacy record", "--trust-legacy-directory")
	})
}

func TestUnlockedInteractiveLegacyRemovalAndStdoutFailure(t *testing.T) {
	t.Run("interactive-legacy-removal-releases-lock-for-concurrent-commands", func(t *testing.T) {
		home := resolvedTempDir(t)
		source := filepath.Join(home, "experiments", "2026-01-01-legacy")
		if err := os.MkdirAll(source, 0755); err != nil {
			t.Fatal(err)
		}
		seedLegacyRegistry(t, home, []struct{ name, date, status, location string }{
			{"legacy", "2026-01-01", "active", source},
		})
		trash := filepath.Join(home, "trashed-legacy")

		out, err := runInteractiveRemoveAndMutateAtPrompt(
			t, home,
			[]string{"HATCH_TEST_TERMINAL=1", "HATCH_TEST_TRASH_TARGET=" + trash},
			[]string{"remove", "legacy", "--trust-legacy-directory"},
			func() {
				// While awaiting consent, other Hatch commands must not block on the lock.
				contains(t, run(t, home, true, nil, "list"), "legacy")
				run(t, home, true, nil, "new", "sibling")
			},
		)
		if err != nil {
			t.Fatalf("interactive legacy removal failed: %v\n%s", err, out)
		}
		contains(t, out, "legacy record", "Trashed to: "+trash, `Removed "legacy".`)
		absent(t, source)
		contains(t, run(t, home, true, nil, "list"), "sibling")
		contains(t, run(t, home, false, nil, "info", "legacy"), "unknown experimental project")
	})

	t.Run("legacy-removal-unwritable-stdout-aborts-before-trashing", func(t *testing.T) {
		home := resolvedTempDir(t)
		source := filepath.Join(home, "experiments", "2026-01-01-legacy")
		if err := os.MkdirAll(source, 0755); err != nil {
			t.Fatal(err)
		}
		seedLegacyRegistry(t, home, []struct{ name, date, status, location string }{
			{"legacy", "2026-01-01", "active", source},
		})
		trash := filepath.Join(home, "trashed-legacy")

		runUnwritableStdout(t, home, []string{"HATCH_TEST_TRASH_TARGET=" + trash}, "", "remove", "legacy", "--force", "--trust-legacy-directory")
		absent(t, trash)
		if info, err := os.Stat(source); err != nil || !info.IsDir() {
			t.Fatalf("legacy directory mutated on stdout failure: %v", err)
		}
		// Legacy record must remain tracked and unverified.
		contains(t, run(t, home, false, []string{"HATCH_TEST_TRASH_TARGET=" + trash}, "remove", "legacy", "--force"), "legacy record", "--trust-legacy-directory")
	})
}

func TestUnlockedInteractiveRemovalPreMoveRollbackAndIdentityGuard(t *testing.T) {
	for _, scenario := range []string{"unchanged-source-rolls-back", "replaced-source-blocks-conservatively"} {
		t.Run(scenario, func(t *testing.T) {
			home := resolvedTempDir(t)
			root := filepath.Join(home, "data")
			experiments := filepath.Join(home, "experiments")
			s, err := openStore(root, experiments, true)
			if err != nil {
				t.Fatal(err)
			}
			p, err := s.create("example", "2026-09-14")
			s.close()
			if err != nil {
				t.Fatal(err)
			}

			origStdout := os.Stdout
			origStdin := os.Stdin
			origTrash := trashDirectory
			origTerminal := terminalInput
			t.Cleanup(func() {
				os.Stdout = origStdout
				os.Stdin = origStdin
				trashDirectory = origTrash
				terminalInput = origTerminal
			})

			devNull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer devNull.Close()
			inR, inW, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer inR.Close()
			if _, err := io.WriteString(inW, "y\n"); err != nil {
				t.Fatal(err)
			}
			inW.Close()
			os.Stdout = devNull
			os.Stdin = inR
			terminalInput = func() bool { return true }

			trashDirectory = func(src string, record recordTrashPlan) (string, error) {
				if err := record(filepath.Join(home, "trash-files", "example"), "[Trash Info]\n"); err != nil {
					return "", err
				}
				if scenario == "replaced-source-blocks-conservatively" {
					replaceDirectory(t, src, filepath.Join(home, "saved"), "swapped-in-trash")
				}
				return "", preMoveTrashError{syscall.EACCES}
			}

			err = removeProject(root, experiments, "example", false, false)
			if err == nil {
				t.Fatal("expected remove failure")
			}

			st, openErr := openStore(root, experiments, false)
			if openErr != nil || st == nil {
				t.Fatalf("openStore: %v %v", st, openErr)
			}
			defer st.close()
			recErr := st.reconcile()
			if scenario == "unchanged-source-rolls-back" {
				if !errors.Is(err, syscall.EACCES) {
					t.Fatalf("expected EACCES wrapped error, got %v", err)
				}
				if strings.Contains(err.Error(), "uncertain interrupted removal") {
					t.Fatalf("unexpected conservative block: %v", err)
				}
				if recErr != nil {
					t.Fatalf("expected clean reconcile after pre-move rollback, got %v", recErr)
				}
				if _, infoErr := st.info("example"); infoErr != nil {
					t.Fatalf("expected project to stay tracked: %v", infoErr)
				}
				if info, statErr := os.Stat(p.Location); statErr != nil || !info.IsDir() {
					t.Fatalf("source directory missing: %v", statErr)
				}
			} else {
				contains(t, err.Error(), "uncertain interrupted removal", "mutations blocked")
				if recErr == nil {
					t.Fatal("expected conservative recovery block after source identity changed")
				}
				contains(t, recErr.Error(), "uncertain interrupted removal", "mutations blocked")
			}
		})
	}
}

func TestDanglingTrackedAliasUnicodeNormalizationAndCaseReservation(t *testing.T) {
	normInsensitive := hostTempNormalizationInsensitive(t)
	caseInsensitive := hostTempCaseInsensitive(t)

	home := resolvedTempDir(t)
	run(t, home, true, nil, "new", "first")
	run(t, home, true, nil, "new", "second")

	work := filepath.Join(home, "work")
	if err := os.Mkdir(work, 0700); err != nil {
		t.Fatal(err)
	}
	// Promote first to a slot, then replace that slot with a dangling symlink
	// pointing to a missing Unicode NFC target inside work.
	aliasDir := filepath.Join(home, "aliases")
	if err := os.Mkdir(aliasDir, 0700); err != nil {
		t.Fatal(err)
	}
	trackedAlias := filepath.Join(aliasDir, "tracked-link")
	run(t, home, true, nil, "promote", "first", trackedAlias)
	if err := os.Rename(trackedAlias, filepath.Join(home, "saved-first")); err != nil {
		t.Fatal(err)
	}
	missingNFC := filepath.Join(work, "caf\u00e9")
	if err := os.Symlink(missingNFC, trackedAlias); err != nil {
		t.Fatal(err)
	}

	altNFD := filepath.Join(work, "cafe\u0301")
	altUpperNFD := filepath.Join(work, "CAFE\u0301")
	disjoint := filepath.Join(work, "other")

	if normInsensitive {
		// On macOS (APFS/HFS+), alternate Unicode normalization of the dangling
		// alias's missing target must remain reserved.
		contains(t, run(t, home, false, nil, "promote", "second", altNFD), "tracked", "first", trackedAlias)
		absent(t, altNFD, missingNFC)
		if caseInsensitive {
			contains(t, run(t, home, false, nil, "promote", "second", altUpperNFD), "tracked", "first", trackedAlias)
			absent(t, altUpperNFD)
		}
		assertEmptyDirectory(t, work)
		contains(t, run(t, home, true, nil, "info", "second"), "Status: active")

		// A disjoint sibling in the same directory remains available.
		run(t, home, true, nil, "promote", "second", disjoint)
		contains(t, run(t, home, true, nil, "info", "second"), "Status: promoted", "Location: "+disjoint)
	} else {
		// On Linux byte-distinct filesystems, NFD is distinct from NFC and succeeds.
		run(t, home, true, nil, "promote", "second", altNFD)
		contains(t, run(t, home, true, nil, "info", "second"), "Status: promoted", "Location: "+altNFD)

		// Exact target spelling remains reserved through the dangling symlink.
		run(t, home, true, nil, "new", "third")
		contains(t, run(t, home, false, nil, "promote", "third", missingNFC), "tracked", "first", trackedAlias)
		absent(t, missingNFC)

		// Disjoint sibling also remains available.
		run(t, home, true, nil, "promote", "third", disjoint)
		contains(t, run(t, home, true, nil, "info", "third"), "Status: promoted", "Location: "+disjoint)
	}

	// Verify both macOS (normalization+case insensitive) and Linux (byte-distinct)
	// semantics deterministically through pathsOverlap on a dangling alias whose
	// target is guaranteed missing on every platform.
	origSem := dirFilenameSemantics
	t.Cleanup(func() { dirFilenameSemantics = origSem })

	probeWork := filepath.Join(home, "probe-work")
	if err := os.Mkdir(probeWork, 0700); err != nil {
		t.Fatal(err)
	}
	probeAlias := filepath.Join(aliasDir, "probe-link")
	if err := os.Symlink(filepath.Join(probeWork, "caf\u00e9"), probeAlias); err != nil {
		t.Fatal(err)
	}
	aliasPaths, err := inspectReservedPaths(probeAlias)
	if err != nil {
		t.Fatalf("inspectReservedPaths(%s): %v", probeAlias, err)
	}
	nfdPaths, err := inspectReservedPaths(filepath.Join(probeWork, "cafe\u0301"))
	if err != nil {
		t.Fatalf("inspectReservedPaths(NFD): %v", err)
	}
	upperNFDPaths, err := inspectReservedPaths(filepath.Join(probeWork, "CAFE\u0301"))
	if err != nil {
		t.Fatalf("inspectReservedPaths(upper-NFD): %v", err)
	}
	disjointPaths, err := inspectReservedPaths(filepath.Join(probeWork, "completely-other"))
	if err != nil {
		t.Fatalf("inspectReservedPaths(disjoint): %v", err)
	}

	dirFilenameSemantics = func(string) (filenameSemantics, error) {
		return filenameSemantics{caseInsensitive: true, normalizationInsensitive: true}, nil
	}
	if overlap, err := pathsOverlap(aliasPaths, nfdPaths); err != nil || !overlap {
		t.Fatalf("expected overlap for NFC/NFD on macOS semantics: overlap=%v err=%v", overlap, err)
	}
	if overlap, err := pathsOverlap(aliasPaths, upperNFDPaths); err != nil || !overlap {
		t.Fatalf("expected overlap for NFC/upper-NFD on macOS semantics: overlap=%v err=%v", overlap, err)
	}
	if overlap, err := pathsOverlap(aliasPaths, disjointPaths); err != nil || overlap {
		t.Fatalf("disjoint sibling should not overlap on macOS semantics: overlap=%v err=%v", overlap, err)
	}

	dirFilenameSemantics = func(string) (filenameSemantics, error) {
		return filenameSemantics{caseInsensitive: false, normalizationInsensitive: false}, nil
	}
	if overlap, err := pathsOverlap(aliasPaths, nfdPaths); err != nil || overlap {
		t.Fatalf("expected byte-distinct NFC/NFD to stay available on Linux semantics: overlap=%v err=%v", overlap, err)
	}
	if overlap, err := pathsOverlap(aliasPaths, upperNFDPaths); err != nil || overlap {
		t.Fatalf("expected byte-distinct NFC/upper-NFD to stay available on Linux semantics: overlap=%v err=%v", overlap, err)
	}
}
