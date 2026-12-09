package hatch

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestLinuxTrashRenamePermissionFailureRollsBack(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory permissions")
	}
	for _, kind := range []string{"read-only-parent", "read-only-source"} {
		t.Run(kind, func(t *testing.T) {
			home := t.TempDir()
			run(t, home, true, nil, "new", "example")
			experiments := filepath.Join(home, "experiments")
			source := filepath.Join(experiments, "2026-09-14-example")
			if err := os.WriteFile(filepath.Join(source, "keep.txt"), []byte("precious contents"), 0600); err != nil {
				t.Fatal(err)
			}

			trashRoot := filepath.Join(home, ".local", "share", "Trash")
			filesDir := filepath.Join(trashRoot, "files")
			infoDir := filepath.Join(trashRoot, "info")
			for _, dir := range []string{trashRoot, filesDir, infoDir} {
				if err := os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
			}
			otherFile := filepath.Join(filesDir, "other-client")
			otherInfo := filepath.Join(infoDir, "other-client.trashinfo")
			if err := os.WriteFile(otherFile, []byte("other payload"), 0600); err != nil {
				t.Fatal(err)
			}
			otherMeta := "[Trash Info]\nPath=/tmp/other-client\nDeletionDate=2026-09-14T10:00:00\n"
			if err := os.WriteFile(otherInfo, []byte(otherMeta), 0600); err != nil {
				t.Fatal(err)
			}

			locked := experiments
			if kind == "read-only-source" {
				locked = source
			}
			if err := os.Chmod(locked, 0500); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_ = os.Chmod(locked, 0755)
			})

			out := run(t, home, false, nil, "remove", "example", "--force")
			contains(t, out, "trash failed", "tracking retained", "permission denied")
			if strings.Contains(out, "uncertain interrupted removal") || strings.Contains(out, "mutations blocked") {
				t.Fatalf("ordinary permission failure left conservative block: %s", out)
			}

			infoEntries, err := os.ReadDir(infoDir)
			if err != nil || len(infoEntries) != 1 || infoEntries[0].Name() != "other-client.trashinfo" {
				t.Fatalf("unexpected trash info entries after rollback: %v %v", infoEntries, err)
			}
			fileEntries, err := os.ReadDir(filesDir)
			if err != nil || len(fileEntries) != 1 || fileEntries[0].Name() != "other-client" {
				t.Fatalf("unexpected trash file entries after rollback: %v %v", fileEntries, err)
			}
			data, err := os.ReadFile(otherInfo)
			if err != nil || string(data) != otherMeta {
				t.Fatalf("other client metadata changed: %q %v", data, err)
			}
			data, err = os.ReadFile(otherFile)
			if err != nil || string(data) != "other payload" {
				t.Fatalf("other client payload changed: %q %v", data, err)
			}
			data, err = os.ReadFile(filepath.Join(source, "keep.txt"))
			if err != nil || string(data) != "precious contents" {
				t.Fatalf("source files changed: %q %v", data, err)
			}

			contains(t, run(t, home, true, nil, "list"), "example")
			contains(t, run(t, home, true, nil, "info", "example"), "Status: active")

			if err := os.Chmod(locked, 0755); err != nil {
				t.Fatal(err)
			}
			contains(t, run(t, home, true, nil, "list"), "example")

			out = run(t, home, true, nil, "remove", "example", "--force")
			target := trashPath(t, out)
			contains(t, run(t, home, true, nil, "list"), "No experimental projects")
			data, err = os.ReadFile(filepath.Join(target, "keep.txt"))
			if err != nil || string(data) != "precious contents" {
				t.Fatalf("trashed payload: %q %v", data, err)
			}
			data, err = os.ReadFile(otherInfo)
			if err != nil || string(data) != otherMeta {
				t.Fatalf("other client metadata lost after retry: %q %v", data, err)
			}
		})
	}
}

type linuxRollbackFixture struct {
	home        string
	root        string
	experiments string
	source      string
}

func (f linuxRollbackFixture) reconcile(t *testing.T) error {
	t.Helper()
	s, err := openStore(f.root, f.experiments, false)
	if err != nil {
		t.Fatal(err)
	}
	if s == nil {
		t.Fatal("registry disappeared")
	}
	defer s.close()
	return s.reconcile()
}

func (f linuxRollbackFixture) list(t *testing.T) ([]project, error) {
	t.Helper()
	s, err := openStore(f.root, f.experiments, false)
	if err != nil {
		t.Fatal(err)
	}
	if s == nil {
		t.Fatal("registry disappeared")
	}
	defer s.close()
	return s.list()
}

func setupLinuxRollbackFixture(t *testing.T) linuxRollbackFixture {
	t.Helper()
	home := t.TempDir()
	dataHome := filepath.Join(home, "data")
	root := filepath.Join(dataHome, "hatch")
	experiments := filepath.Join(home, "experiments")
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", dataHome)
	s, err := openStore(root, experiments, true)
	if err != nil {
		t.Fatal(err)
	}
	p, err := s.create("example", "2026-09-14")
	s.close()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.Location, "keep.txt"), []byte("project contents"), 0600); err != nil {
		t.Fatal(err)
	}
	return linuxRollbackFixture{
		home:        home,
		root:        root,
		experiments: experiments,
		source:      p.Location,
	}
}

func TestLinuxTrashPreMoveRollbackUnblocksStore(t *testing.T) {
	for _, kind := range []string{"metadata-collision", "payload-collision", "temporary-unsearchable-parent"} {
		t.Run(kind, func(t *testing.T) {
			if kind == "temporary-unsearchable-parent" && os.Geteuid() == 0 {
				t.Skip("root bypasses directory permissions")
			}
			f := setupLinuxRollbackFixture(t)
			origTrash := trashDirectory
			origMove := trashMove
			t.Cleanup(func() {
				trashDirectory = origTrash
				trashMove = origMove
			})

			var recordedTarget, recordedInfo, occupied string
			if kind == "metadata-collision" || kind == "payload-collision" {
				trashDirectory = func(src string, record recordTrashPlan) (string, error) {
					return nativeTrash(src, func(target, info string) error {
						if err := record(target, info); err != nil {
							return err
						}
						recordedTarget = target
						recordedInfo = trashInfoPath(target)
						if kind == "metadata-collision" {
							occupied = recordedInfo
						} else {
							if err := os.Mkdir(target, 0700); err != nil {
								return err
							}
							occupied = filepath.Join(target, "keep")
						}
						return os.WriteFile(occupied, []byte("other client's entry"), 0600)
					})
				}
			} else {
				experiments := filepath.Dir(f.source)
				t.Cleanup(func() {
					_ = os.Chmod(experiments, 0755)
				})
				trashMove = func(src, target string) error {
					recordedTarget = target
					recordedInfo = trashInfoPath(target)
					if err := os.Chmod(experiments, 0000); err != nil {
						return err
					}
					return renameExclusive(src, target)
				}
			}

			err := removeProject(f.root, f.experiments, "example", true, false)
			if err == nil {
				t.Fatal("expected remove failure")
			}
			if kind == "temporary-unsearchable-parent" {
				if !errors.Is(err, os.ErrPermission) {
					t.Fatalf("expected permission error, got %v", err)
				}
				absent(t, recordedInfo)
				if recErr := f.reconcile(t); recErr == nil || !strings.Contains(recErr.Error(), "uncertain interrupted removal") {
					t.Fatalf("expected conservative block while parent is unsearchable, got %v", recErr)
				}
				if err := os.Chmod(filepath.Dir(f.source), 0755); err != nil {
					t.Fatal(err)
				}
			} else {
				if !errors.Is(err, os.ErrExist) {
					t.Fatalf("expected collision error, got %v", err)
				}
				if strings.Contains(err.Error(), "uncertain interrupted removal") {
					t.Fatalf("collision should not leave uncertain removal: %v", err)
				}
				data, readErr := os.ReadFile(occupied)
				if readErr != nil || string(data) != "other client's entry" {
					t.Fatalf("other client entry damaged: %q %v", data, readErr)
				}
				if kind == "payload-collision" {
					absent(t, recordedInfo)
				}
				if recordedTarget == "" {
					t.Fatal("expected trash target to be recorded")
				}
			}

			if err := f.reconcile(t); err != nil {
				t.Fatalf("reconcile should succeed after rollback: %v", err)
			}
			projects, err := f.list(t)
			if err != nil || len(projects) != 1 || projects[0].Name != "example" {
				t.Fatalf("tracking not retained: %v %v", projects, err)
			}
			data, err := os.ReadFile(filepath.Join(f.source, "keep.txt"))
			if err != nil || string(data) != "project contents" {
				t.Fatalf("source damaged: %q %v", data, err)
			}
		})
	}
}

func TestLinuxTrashRollbackPreservesTamperedMetadataAndBlocksConservatively(t *testing.T) {
	for _, kind := range []string{"replaced-metadata", "symlinked-info-dir", "missing-source"} {
		t.Run(kind, func(t *testing.T) {
			f := setupLinuxRollbackFixture(t)
			origMove := trashMove
			t.Cleanup(func() {
				trashMove = origMove
			})

			var recordedInfo, savedInfoDir string
			trashMove = func(src, target string) error {
				recordedInfo = trashInfoPath(target)
				switch kind {
				case "replaced-metadata":
					if err := os.Remove(recordedInfo); err != nil {
						return err
					}
					if err := os.WriteFile(recordedInfo, []byte("other client's replacement"), 0600); err != nil {
						return err
					}
					return syscall.EACCES
				case "symlinked-info-dir":
					infoDir := filepath.Dir(recordedInfo)
					savedInfoDir = filepath.Join(f.home, "saved-info-dir")
					if err := os.Rename(infoDir, savedInfoDir); err != nil {
						return err
					}
					if err := os.Symlink(savedInfoDir, infoDir); err != nil {
						return err
					}
					return syscall.EACCES
				case "missing-source":
					if err := os.RemoveAll(src); err != nil {
						return err
					}
					return renameExclusive(src, target)
				}
				return nil
			}

			err := removeProject(f.root, f.experiments, "example", true, false)
			if err == nil {
				t.Fatal("expected remove failure")
			}
			contains(t, err.Error(), "uncertain interrupted removal", "mutations blocked")

			switch kind {
			case "replaced-metadata":
				contains(t, err.Error(), "metadata cleanup failed", recordedInfo)
				data, readErr := os.ReadFile(recordedInfo)
				if readErr != nil || string(data) != "other client's replacement" {
					t.Fatalf("deleted or modified replaced metadata: %q %v", data, readErr)
				}
				data, readErr = os.ReadFile(filepath.Join(f.source, "keep.txt"))
				if readErr != nil || string(data) != "project contents" {
					t.Fatalf("source damaged: %q %v", data, readErr)
				}
			case "symlinked-info-dir":
				contains(t, err.Error(), "metadata cleanup failed", recordedInfo)
				if _, statErr := os.Stat(filepath.Join(savedInfoDir, filepath.Base(recordedInfo))); statErr != nil {
					t.Fatalf("unlinked metadata through symlink: %v", statErr)
				}
				data, readErr := os.ReadFile(filepath.Join(f.source, "keep.txt"))
				if readErr != nil || string(data) != "project contents" {
					t.Fatalf("source damaged: %q %v", data, readErr)
				}
			case "missing-source":
				absent(t, recordedInfo)
				absent(t, f.source)
			}

			recErr := f.reconcile(t)
			if recErr == nil {
				t.Fatal("expected conservative recovery block")
			}
			contains(t, recErr.Error(), "uncertain interrupted removal", "mutations blocked")
			if kind != "missing-source" {
				contains(t, recErr.Error(), recordedInfo)
			}
		})
	}
}
