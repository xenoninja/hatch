package hatch

import (
	"bytes"
	"database/sql"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func openRawDB(t *testing.T, home string) *sql.DB {
	t.Helper()
	dir := filepath.Join(home, ".local", "share", "hatch")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	uri := url.URL{Scheme: "file", Path: filepath.Join(dir, "hatch.db")}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func seedLegacyRegistry(t *testing.T, home string, projects []struct {
	name, date, status, location string
}) {
	t.Helper()
	db := openRawDB(t, home)
	_, err := db.Exec(`
		CREATE TABLE projects (
			sequence INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT NOT NULL UNIQUE,
			created_date TEXT NOT NULL,
			status TEXT NOT NULL,
			location TEXT NOT NULL UNIQUE
		);
		CREATE TABLE pending_creation (
			singleton INTEGER PRIMARY KEY CHECK(singleton=1),
			name TEXT NOT NULL,
			created_date TEXT NOT NULL,
			location TEXT NOT NULL,
			device TEXT,
			inode TEXT
		);
	`)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range projects {
		if _, err := db.Exec(`INSERT INTO projects(name,created_date,status,location) VALUES(?,?,?,?)`, p.name, p.date, p.status, p.location); err != nil {
			t.Fatal(err)
		}
	}
}

func replaceDirectory(t *testing.T, path, backup, sentinel string) {
	t.Helper()
	if err := os.Rename(path, backup); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "replacement.txt"), []byte(sentinel), 0600); err != nil {
		t.Fatal(err)
	}
}

func assertReplacementUntouched(t *testing.T, path, sentinel string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(path, "replacement.txt"))
	if err != nil || string(data) != sentinel {
		t.Fatalf("replacement directory changed at %s: got %q, err %v", path, data, err)
	}
}

func TestReplacementDirectoryRejectedBeforePromoteAndRemove(t *testing.T) {
	for _, mode := range []string{"normal-create", "recovered-create"} {
		t.Run(mode, func(t *testing.T) {
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if mode == "recovered-create" {
				run(t, home, false, []string{"HATCH_TEST_INTERRUPT=before-registry"}, "new", "example")
				contains(t, run(t, home, true, nil, "info", "example"), "Status: active")
			} else {
				run(t, home, true, nil, "new", "example")
			}
			source := filepath.Join(home, "experiments", "2026-09-14-example")
			if err := os.WriteFile(filepath.Join(source, "original.txt"), []byte("original"), 0600); err != nil {
				t.Fatal(err)
			}
			backup := filepath.Join(home, "original-backup")
			replaceDirectory(t, source, backup, "do not touch")

			target := filepath.Join(home, "promoted")
			trash := filepath.Join(home, "trashed")

			// Promotion must refuse both with and without --trust-legacy-directory.
			contains(t, run(t, home, false, nil, "promote", "example", target), "does not match recorded identity", "replacement")
			contains(t, run(t, home, false, nil, "promote", "example", target, "--trust-legacy-directory"), "does not match recorded identity", "replacement")
			absent(t, target)
			assertReplacementUntouched(t, source, "do not touch")

			// Removal must refuse before prompting, with --force, and with --trust-legacy-directory.
			cmd := command(home, []string{"HATCH_TEST_TERMINAL=1", "HATCH_TEST_TRASH_TARGET=" + trash}, "remove", "example")
			cmd.Stdin = strings.NewReader("y\n")
			out, err := cmd.CombinedOutput()
			if err == nil {
				t.Fatalf("interactive remove succeeded on replacement: %s", out)
			}
			contains(t, string(out), "does not match recorded identity", "replacement")
			if strings.Contains(string(out), "Continue? [y/N]") {
				t.Fatalf("remove prompted before rejecting replacement: %s", out)
			}
			contains(t, run(t, home, false, []string{"HATCH_TEST_TRASH_TARGET=" + trash}, "remove", "example", "--force"), "does not match recorded identity", "replacement")
			contains(t, run(t, home, false, []string{"HATCH_TEST_TRASH_TARGET=" + trash}, "remove", "example", "--force", "--trust-legacy-directory"), "does not match recorded identity", "replacement")
			absent(t, trash)
			assertReplacementUntouched(t, source, "do not touch")
			contains(t, run(t, home, true, nil, "info", "example"), "Status: active", "Location: "+source)

			// Restoring the original directory allows promotion to succeed.
			if err := os.RemoveAll(source); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(backup, source); err != nil {
				t.Fatal(err)
			}
			run(t, home, true, nil, "promote", "example", target)
			data, err := os.ReadFile(filepath.Join(target, "original.txt"))
			if err != nil || string(data) != "original" {
				t.Fatalf("promoted original contents: %q %v", data, err)
			}
		})
	}
}

func runInteractiveRemoveAndMutateAtPrompt(t *testing.T, home string, controls []string, args []string, mutate func()) (string, error) {
	t.Helper()
	cmd := command(home, controls, args...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	promptSeen := make(chan bool, 1)
	var outBuf bytes.Buffer
	readDone := make(chan error, 1)
	go func() {
		buf := make([]byte, 256)
		signaled := false
		for {
			n, rerr := stdout.Read(buf)
			if n > 0 {
				outBuf.Write(buf[:n])
				if !signaled && strings.Contains(outBuf.String(), "Continue? [y/N]") {
					signaled = true
					promptSeen <- true
				}
			}
			if rerr != nil {
				if rerr == io.EOF {
					rerr = nil
				}
				if !signaled {
					promptSeen <- false
				}
				readDone <- rerr
				return
			}
		}
	}()

	var seen bool
	select {
	case seen = <-promptSeen:
	case <-time.After(5 * time.Second):
		_ = cmd.Process.Kill()
		<-readDone
		t.Fatalf("timed out waiting for confirmation prompt; stdout=%q stderr=%q", outBuf.String(), stderr.String())
	}

	if !seen {
		_ = stdin.Close()
		waitErr := cmd.Wait()
		<-readDone
		t.Fatalf("prompt never appeared; stdout=%q stderr=%q err=%v", outBuf.String(), stderr.String(), waitErr)
	}

	mutate()
	if _, err := io.WriteString(stdin, "y\n"); err != nil {
		t.Fatal(err)
	}
	if err := stdin.Close(); err != nil {
		t.Fatal(err)
	}
	waitErr := cmd.Wait()
	if rerr := <-readDone; rerr != nil {
		t.Fatal(rerr)
	}
	return outBuf.String() + stderr.String(), waitErr
}

func TestRemoveRejectsReplacementDuringConfirmation(t *testing.T) {
	t.Run("present-replaced", func(t *testing.T) {
		home := t.TempDir()
		run(t, home, true, nil, "new", "example")
		source := filepath.Join(home, "experiments", "2026-09-14-example")
		backup := filepath.Join(home, "backup")
		trash := filepath.Join(home, "trashed")

		out, err := runInteractiveRemoveAndMutateAtPrompt(
			t, home,
			[]string{"HATCH_TEST_TERMINAL=1", "HATCH_TEST_TRASH_TARGET=" + trash},
			[]string{"remove", "example"},
			func() { replaceDirectory(t, source, backup, "swapped during confirm") },
		)
		if err == nil {
			t.Fatalf("expected failure when replaced during confirmation: %s", out)
		}
		contains(t, out, "removal path changed", "replacement")
		absent(t, trash)
		assertReplacementUntouched(t, source, "swapped during confirm")
		contains(t, run(t, home, true, nil, "info", "example"), "Status: active")
	})

	t.Run("present-disappeared", func(t *testing.T) {
		home := t.TempDir()
		run(t, home, true, nil, "new", "example")
		source := filepath.Join(home, "experiments", "2026-09-14-example")
		trash := filepath.Join(home, "trashed")

		out, err := runInteractiveRemoveAndMutateAtPrompt(
			t, home,
			[]string{"HATCH_TEST_TERMINAL=1", "HATCH_TEST_TRASH_TARGET=" + trash},
			[]string{"remove", "example"},
			func() {
				if err := os.Remove(source); err != nil {
					t.Error(err)
				}
			},
		)
		if err == nil {
			t.Fatalf("expected failure when directory vanished during confirmation: %s", out)
		}
		contains(t, out, "removal path changed")
		absent(t, trash)
		contains(t, run(t, home, true, nil, "info", "example"), "Status: active")
	})

	t.Run("missing-replaced", func(t *testing.T) {
		home := t.TempDir()
		run(t, home, true, nil, "new", "example")
		source := filepath.Join(home, "experiments", "2026-09-14-example")
		if err := os.Remove(source); err != nil {
			t.Fatal(err)
		}
		trash := filepath.Join(home, "trashed")

		out, err := runInteractiveRemoveAndMutateAtPrompt(
			t, home,
			[]string{"HATCH_TEST_TERMINAL=1", "HATCH_TEST_TRASH_TARGET=" + trash},
			[]string{"remove", "example"},
			func() {
				if err := os.Mkdir(source, 0755); err != nil {
					t.Error(err)
					return
				}
				if err := os.WriteFile(filepath.Join(source, "replacement.txt"), []byte("appeared during confirm"), 0600); err != nil {
					t.Error(err)
				}
			},
		)
		if err == nil {
			t.Fatalf("expected failure when directory appeared during record-only confirmation: %s", out)
		}
		contains(t, out, "record-only", "removal path changed")
		absent(t, trash)
		assertReplacementUntouched(t, source, "appeared during confirm")
		contains(t, run(t, home, true, nil, "info", "example"), "Status: active")
	})

	t.Run("legacy-replaced-during-confirmation", func(t *testing.T) {
		home := t.TempDir()
		source := filepath.Join(home, "experiments", "2026-01-01-legacy")
		if err := os.MkdirAll(source, 0755); err != nil {
			t.Fatal(err)
		}
		seedLegacyRegistry(t, home, []struct{ name, date, status, location string }{
			{"legacy", "2026-01-01", "active", source},
		})
		backup := filepath.Join(home, "backup")
		trash := filepath.Join(home, "trashed")

		out, err := runInteractiveRemoveAndMutateAtPrompt(
			t, home,
			[]string{"HATCH_TEST_TERMINAL=1", "HATCH_TEST_TRASH_TARGET=" + trash},
			[]string{"remove", "legacy", "--trust-legacy-directory"},
			func() { replaceDirectory(t, source, backup, "legacy swapped") },
		)
		if err == nil {
			t.Fatalf("expected failure when legacy dir replaced during confirmation: %s", out)
		}
		contains(t, out, "legacy record", "removal path changed", "replacement")
		absent(t, trash)
		assertReplacementUntouched(t, source, "legacy swapped")
		// One-time trust must not have been persisted.
		contains(t, run(t, home, false, []string{"HATCH_TEST_TRASH_TARGET=" + trash}, "remove", "legacy", "--force"), "legacy record", "--trust-legacy-directory")
	})
}

func TestLegacySchemaUpgradeAndOneTimeTrustPath(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	promoteSrc := filepath.Join(home, "experiments", "2026-01-01-promote-me")
	removeSrc := filepath.Join(home, "experiments", "2026-01-02-remove-me")
	declineSrc := filepath.Join(home, "experiments", "2026-01-03-decline-me")
	missingSrc := filepath.Join(home, "experiments", "2026-01-04-missing-me")
	for _, dir := range []string{promoteSrc, removeSrc, declineSrc} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "keep.txt"), []byte(filepath.Base(dir)), 0600); err != nil {
			t.Fatal(err)
		}
	}
	seedLegacyRegistry(t, home, []struct{ name, date, status, location string }{
		{"promote-me", "2026-01-01", "active", promoteSrc},
		{"remove-me", "2026-01-02", "completed", removeSrc},
		{"decline-me", "2026-01-03", "abandoned", declineSrc},
		{"missing-me", "2026-01-04", "active", missingSrc},
	})

	// Inspection, status, path, and creating new projects work seamlessly on upgraded DB.
	contains(t, run(t, home, true, nil, "list"), "promote-me", "remove-me", "decline-me", "missing-me")
	contains(t, run(t, home, true, nil, "info", "promote-me"), "Status: active", "Location: "+promoteSrc)
	assertPath(t, home, nil, promoteSrc+"\n", "", "path", "promote-me")
	contains(t, run(t, home, true, nil, "status", "promote-me", "completed"), "Status: completed")

	// New projects in the upgraded registry persist their directory identity.
	run(t, home, true, nil, "new", "modern")
	modernSrc := filepath.Join(home, "experiments", "2026-09-14-modern")
	replaceDirectory(t, modernSrc, filepath.Join(home, "modern-backup"), "modern replacement")
	contains(t, run(t, home, false, nil, "promote", "modern", filepath.Join(home, "modern-dst")), "does not match recorded identity")
	assertReplacementUntouched(t, modernSrc, "modern replacement")

	// Missing legacy record keeps record-only removal semantics without needing --trust-legacy-directory.
	contains(t, run(t, home, false, nil, "remove", "missing-me"), "record-only", "--force")
	contains(t, run(t, home, true, nil, "remove", "missing-me", "--force"), "record-only", "Removed")
	run(t, home, false, nil, "info", "missing-me")

	// Legacy promotion refuses by default; failed one-time trust does not persist; explicit trust succeeds.
	promoteDst := filepath.Join(home, "graduated")
	contains(t, run(t, home, false, nil, "promote", "promote-me", promoteDst), "legacy record", "--trust-legacy-directory")
	absent(t, promoteDst)
	contains(t, run(t, home, false, []string{"HATCH_TEST_RENAME_EXDEV=1"}, "promote", "promote-me", promoteDst, "--trust-legacy-directory"), "filesystem")
	contains(t, run(t, home, false, nil, "promote", "promote-me", promoteDst), "legacy record", "--trust-legacy-directory")
	run(t, home, true, nil, "promote", "--trust-legacy-directory", "promote-me", promoteDst)
	contains(t, run(t, home, true, nil, "info", "promote-me"), "Status: promoted", "Location: "+promoteDst)
	data, err := os.ReadFile(filepath.Join(promoteDst, "keep.txt"))
	if err != nil || string(data) != "2026-01-01-promote-me" {
		t.Fatalf("promoted legacy contents: %q %v", data, err)
	}

	// Legacy removal refuses by default (even with --force); decline and trash failure do not persist trust.
	trash := filepath.Join(home, "trashed-decline")
	contains(t, run(t, home, false, []string{"HATCH_TEST_TRASH_TARGET=" + trash}, "remove", "decline-me", "--force"), "legacy record", "--trust-legacy-directory")
	absent(t, trash)

	cmd := command(home, []string{"HATCH_TEST_TERMINAL=1", "HATCH_TEST_TRASH_TARGET=" + trash}, "remove", "decline-me", "--trust-legacy-directory")
	cmd.Stdin = strings.NewReader("n\n")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("declined legacy remove failed: %s %v", out, err)
	}
	contains(t, string(out), "legacy record", "Removal declined")
	absent(t, trash)
	contains(t, run(t, home, false, []string{"HATCH_TEST_TRASH_TARGET=" + trash}, "remove", "decline-me", "--force"), "legacy record", "--trust-legacy-directory")

	contains(t, run(t, home, false, []string{"HATCH_TEST_TRASH_FAIL=1"}, "remove", "decline-me", "--force", "--trust-legacy-directory"), "trash failed", "tracking retained")
	contains(t, run(t, home, false, []string{"HATCH_TEST_TRASH_TARGET=" + trash}, "remove", "decline-me", "--force"), "legacy record", "--trust-legacy-directory")

	// Noninteractive legacy removal still requires --force in addition to --trust-legacy-directory.
	trashRemove := filepath.Join(home, "trashed-remove")
	contains(t, run(t, home, false, []string{"HATCH_TEST_TRASH_TARGET=" + trashRemove}, "remove", "remove-me", "--trust-legacy-directory"), "--force")
	absent(t, trashRemove)

	// Interactive acceptance with --trust-legacy-directory trashes the legacy directory and ends tracking.
	cmd = command(home, []string{"HATCH_TEST_TERMINAL=1", "HATCH_TEST_TRASH_TARGET=" + trashRemove}, "remove", "remove-me", "--trust-legacy-directory")
	cmd.Stdin = strings.NewReader("yes\n")
	out, err = cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("accepted legacy remove failed: %s %v", out, err)
	}
	contains(t, string(out), "legacy record", "Trashed to: "+trashRemove, "Removed")
	absent(t, removeSrc)
	run(t, home, false, nil, "info", "remove-me")
	data, err = os.ReadFile(filepath.Join(trashRemove, "keep.txt"))
	if err != nil || string(data) != "2026-01-02-remove-me" {
		t.Fatalf("trashed legacy contents: %q %v", data, err)
	}

	// Noninteractive --force + --trust-legacy-directory succeeds cleanly in any flag order.
	run(t, home, true, []string{"HATCH_TEST_TRASH_TARGET=" + trash}, "remove", "--trust-legacy-directory", "--force", "decline-me")
	absent(t, declineSrc)
	run(t, home, false, nil, "info", "decline-me")
}

func TestTrustLegacyDirectoryFlagValidation(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	contains(t, run(t, home, true, nil, "promote", "--help"), "--trust-legacy-directory")
	contains(t, run(t, home, true, nil, "remove", "--help"), "--trust-legacy-directory")
	for _, args := range [][]string{
		{"promote", "--trust-legacy-directory", "--help"},
		{"promote", "example", "dst", "--trust-legacy-directory", "--trust-legacy-directory"},
		{"remove", "--trust-legacy-directory", "--help"},
		{"remove", "--force", "--trust-legacy-directory", "--help"},
		{"remove", "example", "--trust-legacy-directory", "--trust-legacy-directory"},
		{"remove", "example", "--force", "--force"},
	} {
		run(t, home, false, nil, args...)
	}
	entries, err := os.ReadDir(home)
	if err != nil || len(entries) != 0 {
		t.Fatalf("help/validation initialized home: %v %v", entries, err)
	}

	// Modern projects reject --trust-legacy-directory even when the directory matches or is missing.
	run(t, home, true, nil, "new", "modern")
	source := filepath.Join(home, "experiments", "2026-09-14-modern")
	target := filepath.Join(home, "target")
	trash := filepath.Join(home, "trashed")
	contains(t, run(t, home, false, nil, "promote", "modern", target, "--trust-legacy-directory"), "already has a recorded directory identity")
	contains(t, run(t, home, false, []string{"HATCH_TEST_TRASH_TARGET=" + trash}, "remove", "modern", "--force", "--trust-legacy-directory"), "already has a recorded directory identity")
	if err := os.Remove(source); err != nil {
		t.Fatal(err)
	}
	contains(t, run(t, home, false, nil, "remove", "modern", "--force", "--trust-legacy-directory"), "already has a recorded directory identity")
	contains(t, run(t, home, true, nil, "info", "modern"), "Status: active")
}

func TestRecoveryChecksPersistedAndLegacyIdentity(t *testing.T) {
	t.Run("legacy-pending-creation-persists-identity", func(t *testing.T) {
		home, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		source := filepath.Join(home, "experiments", "2026-09-14-recovered")
		if err := os.MkdirAll(source, 0755); err != nil {
			t.Fatal(err)
		}
		id, err := readDirectoryIdentity(source, false)
		if err != nil {
			t.Fatal(err)
		}
		seedLegacyRegistry(t, home, nil)
		db := openRawDB(t, home)
		if _, err := db.Exec(`INSERT INTO pending_creation(singleton,name,created_date,location,device,inode) VALUES(1,'recovered','2026-09-14',?,?,?)`, source, id.device, id.inode); err != nil {
			t.Fatal(err)
		}
		contains(t, run(t, home, true, nil, "info", "recovered"), "Status: active", "Location: "+source)
		replaceDirectory(t, source, filepath.Join(home, "backup"), "replacement after legacy create recovery")
		contains(t, run(t, home, false, nil, "promote", "recovered", filepath.Join(home, "dst")), "does not match recorded identity")
		contains(t, run(t, home, false, nil, "remove", "recovered", "--force"), "does not match recorded identity")
		assertReplacementUntouched(t, source, "replacement after legacy create recovery")
	})

	t.Run("legacy-promote-recovery", func(t *testing.T) {
		for _, point := range []string{"before-promotion-move", "before-promotion-move-replaced", "after-promotion-move"} {
			t.Run(point, func(t *testing.T) {
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				source := filepath.Join(home, "experiments", "2026-01-01-legacy")
				if err := os.MkdirAll(source, 0755); err != nil {
					t.Fatal(err)
				}
				seedLegacyRegistry(t, home, []struct{ name, date, status, location string }{
					{"legacy", "2026-01-01", "active", source},
				})
				target := filepath.Join(home, "graduated")
				interruptPoint := point
				if point == "before-promotion-move-replaced" {
					interruptPoint = "before-promotion-move"
				}
				run(t, home, false, []string{"HATCH_TEST_INTERRUPT=" + interruptPoint}, "promote", "legacy", target, "--trust-legacy-directory")
				switch point {
				case "before-promotion-move":
					contains(t, run(t, home, true, nil, "info", "legacy"), "Status: active", "Location: "+source)
					// Still legacy after clearing unexecuted intent.
					contains(t, run(t, home, false, nil, "promote", "legacy", target), "legacy record", "--trust-legacy-directory")
				case "before-promotion-move-replaced":
					replaceDirectory(t, source, filepath.Join(home, "backup"), "replaced pending legacy promote")
					contains(t, run(t, home, false, nil, "list"), "uncertain interrupted promotion", "mutations blocked")
					assertReplacementUntouched(t, source, "replaced pending legacy promote")
				case "after-promotion-move":
					contains(t, run(t, home, true, nil, "info", "legacy"), "Status: promoted", "Location: "+target)
				}
			})
		}
	})

	t.Run("legacy-remove-recovery", func(t *testing.T) {
		for _, point := range []string{"before-trash", "before-trash-replaced", "after-trash-receipt"} {
			t.Run(point, func(t *testing.T) {
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				source := filepath.Join(home, "experiments", "2026-01-01-legacy")
				if err := os.MkdirAll(source, 0755); err != nil {
					t.Fatal(err)
				}
				seedLegacyRegistry(t, home, []struct{ name, date, status, location string }{
					{"legacy", "2026-01-01", "active", source},
				})
				trash := filepath.Join(home, "trashed")
				interruptPoint := point
				if point == "before-trash-replaced" {
					interruptPoint = "before-trash"
				}
				run(t, home, false, []string{"HATCH_TEST_TRASH_TARGET=" + trash, "HATCH_TEST_INTERRUPT=" + interruptPoint}, "remove", "legacy", "--force", "--trust-legacy-directory")
				switch point {
				case "before-trash":
					contains(t, run(t, home, true, nil, "info", "legacy"), "Status: active", "Location: "+source)
					// Still legacy after clearing unexecuted intent.
					contains(t, run(t, home, false, []string{"HATCH_TEST_TRASH_TARGET=" + trash}, "remove", "legacy", "--force"), "legacy record", "--trust-legacy-directory")
				case "before-trash-replaced":
					replaceDirectory(t, source, filepath.Join(home, "backup"), "replaced pending legacy remove")
					contains(t, run(t, home, false, nil, "list"), "uncertain interrupted removal", "mutations blocked")
					assertReplacementUntouched(t, source, "replaced pending legacy remove")
				case "after-trash-receipt":
					contains(t, run(t, home, true, nil, "list"), "No experimental projects")
					absent(t, source)
				}
			})
		}
	})

	t.Run("pending-disagrees-with-persisted-project-identity", func(t *testing.T) {
		for _, op := range []string{"promotion", "removal"} {
			t.Run(op, func(t *testing.T) {
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				run(t, home, true, nil, "new", "example")
				source := filepath.Join(home, "experiments", "2026-09-14-example")
				replaceDirectory(t, source, filepath.Join(home, "backup"), "mismatched pending")
				replID, err := directoryIdentity(source)
				if err != nil {
					t.Fatal(err)
				}
				db := openRawDB(t, home)
				if op == "promotion" {
					target := filepath.Join(home, "target")
					if _, err := db.Exec(`INSERT INTO pending_promotion(singleton,name,source,target,device,inode) VALUES(1,'example',?,?,?,?)`, source, target, replID.device, replID.inode); err != nil {
						t.Fatal(err)
					}
					contains(t, run(t, home, false, nil, "list"), "uncertain interrupted promotion", "mutations blocked")
					// Even if the replacement were moved to target, recovery must refuse because projects recorded a different identity.
					if err := os.Rename(source, target); err != nil {
						t.Fatal(err)
					}
					contains(t, run(t, home, false, nil, "list"), "uncertain interrupted promotion", "mutations blocked")
					assertReplacementUntouched(t, target, "mismatched pending")
				} else {
					trash := filepath.Join(home, "trashed")
					if _, err := db.Exec(`INSERT INTO pending_removal(singleton,name,source,target,device,inode,in_flight,trash_info) VALUES(1,'example',?,'',?,?,0,'')`, source, replID.device, replID.inode); err != nil {
						t.Fatal(err)
					}
					contains(t, run(t, home, false, nil, "list"), "uncertain interrupted removal", "mutations blocked")
					if err := os.Rename(source, trash); err != nil {
						t.Fatal(err)
					}
					if _, err := db.Exec(`UPDATE pending_removal SET target=? WHERE singleton=1`, trash); err != nil {
						t.Fatal(err)
					}
					contains(t, run(t, home, false, nil, "list"), "uncertain interrupted removal", "mutations blocked")
					assertReplacementUntouched(t, trash, "mismatched pending")
				}
			})
		}
	})

	t.Run("incomplete-recorded-identity-refused", func(t *testing.T) {
		home := t.TempDir()
		run(t, home, true, nil, "new", "broken")
		db := openRawDB(t, home)
		if _, err := db.Exec(`UPDATE projects SET inode=NULL WHERE name='broken'`); err != nil {
			t.Fatal(err)
		}
		contains(t, run(t, home, false, nil, "promote", "broken", filepath.Join(home, "dst")), "incomplete recorded directory identity")
		contains(t, run(t, home, false, nil, "promote", "broken", filepath.Join(home, "dst"), "--trust-legacy-directory"), "incomplete recorded directory identity")
		contains(t, run(t, home, false, nil, "remove", "broken", "--force"), "incomplete recorded directory identity")
		contains(t, run(t, home, false, nil, "remove", "broken", "--force", "--trust-legacy-directory"), "incomplete recorded directory identity")
	})
}

func TestRecoveryChecksNumericPendingIdentity(t *testing.T) {
	for _, op := range []struct {
		name, point, targetName, result string
	}{
		{"creation", "before-registry", "", "active"},
		{"promotion", "after-promotion-move", "promoted", "promoted"},
		{"removal", "after-trash-receipt", "trashed", "No experimental projects"},
	} {
		t.Run(op.name, func(t *testing.T) {
			home := resolvedTempDir(t)
			source := filepath.Join(home, "experiments", "2026-09-14-example")
			controls := []string{"HATCH_TEST_INTERRUPT=" + op.point}
			current := source
			if op.targetName != "" {
				run(t, home, true, nil, "new", "example")
				current = filepath.Join(home, op.targetName)
			}
			switch op.name {
			case "creation":
				run(t, home, false, controls, "new", "example")
			case "promotion":
				run(t, home, false, controls, "promote", "example", current)
			case "removal":
				controls = append(controls, "HATCH_TEST_TRASH_TARGET="+current)
				run(t, home, false, controls, "remove", "example", "--force")
			}
			id, err := readDirectoryIdentity(current, false)
			if err != nil {
				t.Fatal(err)
			}
			db := openRawDB(t, home)
			setDevice := func(device string) {
				t.Helper()
				if _, err := db.Exec(`UPDATE pending_`+op.name+` SET device=? WHERE singleton=1`, device); err != nil {
					t.Fatal(err)
				}
				// A pre-upgrade project and its pending move stored the same device.
				if _, err := db.Exec(`UPDATE projects SET device=? WHERE name='example'`, device); err != nil {
					t.Fatal(err)
				}
			}
			wrongDevice := "0"
			if id.device == wrongDevice {
				wrongDevice = "1"
			}
			setDevice(wrongDevice)
			contains(t, run(t, home, false, nil, "list"), "uncertain interrupted "+op.name)
			setDevice(id.device)
			contains(t, run(t, home, true, nil, "list"), op.result)
		})
	}
}
