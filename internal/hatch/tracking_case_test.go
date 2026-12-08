package hatch

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// hostTempCaseInsensitive independently checks whether t.TempDir() resides on a
// case-insensitive volume without calling the production detector under test.
func hostTempCaseInsensitive(t *testing.T) bool {
	t.Helper()
	dir := t.TempDir()
	probe := filepath.Join(dir, "CaseProbe")
	if err := os.Mkdir(probe, 0700); err != nil {
		t.Fatal(err)
	}
	origInfo, err := os.Lstat(probe)
	if err != nil {
		t.Fatal(err)
	}
	altInfo, err := os.Lstat(filepath.Join(dir, "caseprobe"))
	if errors.Is(err, os.ErrNotExist) {
		return false
	}
	if err != nil {
		t.Fatal(err)
	}
	return os.SameFile(origInfo, altInfo)
}

func assertEmptyDirectory(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected %s to remain empty, found %d entries", dir, len(entries))
	}
}

func TestPromotionCaseAwareMissingReservation(t *testing.T) {
	caseInsensitive := hostTempCaseInsensitive(t)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	run(t, home, true, nil, "new", "first")
	run(t, home, true, nil, "new", "second")

	work := filepath.Join(home, "Work")
	if err := os.Mkdir(work, 0700); err != nil {
		t.Fatal(err)
	}
	tracked := filepath.Join(work, "Graduated")
	run(t, home, true, nil, "promote", "first", tracked)
	if err := os.Rename(tracked, filepath.Join(home, "saved")); err != nil {
		t.Fatal(err)
	}

	lower := filepath.Join(work, "graduated")
	if !caseInsensitive {
		// Legitimately distinct case-sensitive paths remain usable.
		run(t, home, true, nil, "promote", "second", lower)
		contains(t, run(t, home, true, nil, "info", "first"), "Status: promoted", "Location: "+tracked, "warning:")
		contains(t, run(t, home, true, nil, "info", "second"), "Status: promoted", "Location: "+lower)
		return
	}

	// Same parent, case-different missing target.
	contains(t, run(t, home, false, nil, "promote", "second", lower), "tracked", "first", tracked)
	absent(t, lower, tracked)
	assertEmptyDirectory(t, work)

	// Case-aliased existing parent with both exact and case-different basenames.
	aliasParent := filepath.Join(home, "work")
	contains(t, run(t, home, false, nil, "promote", "second", filepath.Join(aliasParent, "Graduated")), "tracked", "first", tracked)
	contains(t, run(t, home, false, nil, "promote", "second", filepath.Join(aliasParent, "graduated")), "tracked", "first", tracked)

	// Symlink pointing to the case-aliased existing parent.
	linkParent := filepath.Join(home, "link-to-work")
	if err := os.Symlink(aliasParent, linkParent); err != nil {
		t.Fatal(err)
	}
	contains(t, run(t, home, false, nil, "promote", "second", filepath.Join(linkParent, "graduated")), "tracked", "first", tracked)
	assertEmptyDirectory(t, work)

	contains(t, run(t, home, true, nil, "info", "first"), "Status: promoted", "Location: "+tracked, "warning:")
	contains(t, run(t, home, true, nil, "info", "second"), "Status: active")

	// A legitimately distinct sibling in the same directory still succeeds.
	sibling := filepath.Join(work, "other")
	run(t, home, true, nil, "promote", "second", sibling)
	contains(t, run(t, home, true, nil, "info", "second"), "Status: promoted", "Location: "+sibling)
}

func TestMissingPathContainmentCaseAware(t *testing.T) {
	caseInsensitive := hostTempCaseInsensitive(t)

	t.Run("promotion-contains-missing-descendant", func(t *testing.T) {
		home, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		run(t, home, true, nil, "new", "first")
		run(t, home, true, nil, "new", "second")
		dest := filepath.Join(home, "Dest")
		if err := os.Mkdir(dest, 0700); err != nil {
			t.Fatal(err)
		}
		run(t, home, true, nil, "promote", "first", filepath.Join(dest, "Graduated"))
		if err := os.Rename(dest, filepath.Join(home, "moved")); err != nil {
			t.Fatal(err)
		}

		lowerDest := filepath.Join(home, "dest")
		if caseInsensitive {
			contains(t, run(t, home, false, nil, "promote", "second", lowerDest), "tracked", "first")
			absent(t, lowerDest, dest)
			contains(t, run(t, home, true, nil, "info", "second"), "Status: active")
		} else {
			run(t, home, true, nil, "promote", "second", lowerDest)
			contains(t, run(t, home, true, nil, "info", "second"), "Status: promoted", "Location: "+lowerDest)
		}
	})

	t.Run("creation-inside-missing-tracked-project", func(t *testing.T) {
		home, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		run(t, home, true, nil, "new", "first")
		work := filepath.Join(home, "Work")
		if err := os.Mkdir(work, 0700); err != nil {
			t.Fatal(err)
		}
		tracked := filepath.Join(work, "Graduated")
		run(t, home, true, nil, "promote", "first", tracked)
		if err := os.Rename(tracked, filepath.Join(home, "moved")); err != nil {
			t.Fatal(err)
		}

		parent := work
		if caseInsensitive {
			parent = filepath.Join(home, "work")
		}
		nested := filepath.Join(parent, "graduated", "nested")
		writeConfig(t, filepath.Join(home, ".config"), "experiments_dir = '"+nested+"'")

		if caseInsensitive {
			contains(t, run(t, home, false, nil, "new", "second"), "tracked", "first", tracked)
			assertEmptyDirectory(t, work)
			contains(t, run(t, home, false, nil, "info", "second"), "unknown")
		} else {
			run(t, home, true, nil, "new", "second")
			contains(t, run(t, home, true, nil, "info", "second"), "Location: "+filepath.Join(nested, "2026-09-14-second"))
		}
	})

	t.Run("creation-matches-missing-tracked-target", func(t *testing.T) {
		home, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		run(t, home, true, nil, "new", "first")
		work := filepath.Join(home, "Work")
		if err := os.Mkdir(work, 0700); err != nil {
			t.Fatal(err)
		}
		tracked := filepath.Join(work, "2026-09-14-Second")
		run(t, home, true, nil, "promote", "first", tracked)
		if err := os.Rename(tracked, filepath.Join(home, "moved")); err != nil {
			t.Fatal(err)
		}

		parent := work
		if caseInsensitive {
			parent = filepath.Join(home, "work")
		}
		writeConfig(t, filepath.Join(home, ".config"), "experiments_dir = '"+parent+"'")

		if caseInsensitive {
			contains(t, run(t, home, false, nil, "new", "second"), "tracked", "first", tracked)
			assertEmptyDirectory(t, work)
		} else {
			run(t, home, true, nil, "new", "second")
			contains(t, run(t, home, true, nil, "info", "second"), "Location: "+filepath.Join(parent, "2026-09-14-second"))
		}
	})

	t.Run("promotion-rejects-missing-experiments-case-alias", func(t *testing.T) {
		home, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		run(t, home, true, nil, "new", "example")
		work := filepath.Join(home, "Work")
		if err := os.Mkdir(work, 0700); err != nil {
			t.Fatal(err)
		}
		writeConfig(t, filepath.Join(home, ".config"), "experiments_dir = '"+filepath.Join(work, "Experiments")+"'")

		parent := work
		if caseInsensitive {
			parent = filepath.Join(home, "work")
		}
		target := filepath.Join(parent, "experiments")

		if caseInsensitive {
			contains(t, run(t, home, false, nil, "promote", "example", target), "outside")
			assertEmptyDirectory(t, work)
			contains(t, run(t, home, true, nil, "info", "example"), "Status: active")
		} else {
			run(t, home, true, nil, "promote", "example", target)
			contains(t, run(t, home, true, nil, "info", "example"), "Status: promoted", "Location: "+target)
		}
	})
}

func TestCaseAwareReservationReadOnlyParentNoSideEffects(t *testing.T) {
	if !hostTempCaseInsensitive(t) {
		t.Skip("case-sensitive filesystem")
	}
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	run(t, home, true, nil, "new", "first")
	run(t, home, true, nil, "new", "second")

	work := filepath.Join(home, "Work")
	if err := os.Mkdir(work, 0700); err != nil {
		t.Fatal(err)
	}
	tracked := filepath.Join(work, "Graduated")
	run(t, home, true, nil, "promote", "first", tracked)
	if err := os.Rename(tracked, filepath.Join(home, "saved")); err != nil {
		t.Fatal(err)
	}

	if err := os.Chmod(work, 0555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(work, 0700) })

	beforeStat, err := os.Stat(work)
	if err != nil {
		t.Fatal(err)
	}

	// Overlapping missing target must be rejected by the reservation check
	// without creating any probe files in the read-only parent.
	contains(t, run(t, home, false, nil, "promote", "second", filepath.Join(work, "graduated")), "tracked", "first", tracked)

	afterStat, err := os.Stat(work)
	if err != nil {
		t.Fatal(err)
	}
	if !beforeStat.ModTime().Equal(afterStat.ModTime()) {
		t.Fatalf("read-only parent mtime changed: %v -> %v", beforeStat.ModTime(), afterStat.ModTime())
	}
	assertEmptyDirectory(t, work)
}

func TestPathWithinCaseSemantics(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(root, "Work")
	otherDir := filepath.Join(root, "Other")
	if err := os.Mkdir(work, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(otherDir, 0700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "alias")
	if err := os.Symlink(work, alias); err != nil {
		t.Fatal(err)
	}

	mustInspect := func(path string) resolvedPath {
		t.Helper()
		rp, err := inspectPath(path)
		if err != nil {
			t.Fatalf("inspectPath(%q): %v", path, err)
		}
		return rp
	}

	origDetector := isCaseInsensitiveDir
	t.Cleanup(func() { isCaseInsensitiveDir = origDetector })

	for _, caseInsensitive := range []bool{false, true} {
		mode := "case-sensitive"
		if caseInsensitive {
			mode = "case-insensitive"
		}
		t.Run(mode, func(t *testing.T) {
			calls := 0
			isCaseInsensitiveDir = func(dir string) (bool, error) {
				calls++
				return caseInsensitive, nil
			}

			cases := []struct {
				name      string
				a, b      string
				want      bool
				wantCalls bool
			}{
				{
					name:      "missing-equal-different-case",
					a:         filepath.Join(work, "graduated"),
					b:         filepath.Join(work, "Graduated"),
					want:      caseInsensitive,
					wantCalls: true,
				},
				{
					name:      "missing-descendant-different-case",
					a:         filepath.Join(work, "graduated", "nested"),
					b:         filepath.Join(work, "Graduated"),
					want:      caseInsensitive,
					wantCalls: true,
				},
				{
					name:      "missing-ancestor-cannot-be-within-descendant",
					a:         filepath.Join(work, "graduated"),
					b:         filepath.Join(work, "Graduated", "nested"),
					want:      false,
					wantCalls: false,
				},
				{
					name:      "symlink-aliased-parent-different-case",
					a:         filepath.Join(alias, "graduated"),
					b:         filepath.Join(work, "Graduated"),
					want:      caseInsensitive,
					wantCalls: true,
				},
				{
					name:      "symlink-aliased-parent-exact-case",
					a:         filepath.Join(alias, "Graduated"),
					b:         filepath.Join(work, "Graduated"),
					want:      true,
					wantCalls: false,
				},
				{
					name:      "distinct-missing-names",
					a:         filepath.Join(work, "Alpha"),
					b:         filepath.Join(work, "Beta"),
					want:      false,
					wantCalls: false,
				},
				{
					name:      "different-existing-parents",
					a:         filepath.Join(otherDir, "graduated"),
					b:         filepath.Join(work, "Graduated"),
					want:      false,
					wantCalls: false,
				},
				{
					name:      "missing-within-existing-parent",
					a:         filepath.Join(alias, "Graduated"),
					b:         work,
					want:      true,
					wantCalls: false,
				},
				{
					name:      "existing-not-within-missing",
					a:         work,
					b:         filepath.Join(work, "Graduated"),
					want:      false,
					wantCalls: false,
				},
			}

			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					calls = 0
					got, err := pathWithin(mustInspect(tc.a), mustInspect(tc.b))
					if err != nil {
						t.Fatalf("pathWithin(%q, %q): %v", tc.a, tc.b, err)
					}
					if got != tc.want {
						t.Fatalf("pathWithin(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
					}
					if tc.wantCalls && calls == 0 {
						t.Fatalf("expected volume case-sensitivity check for %s", tc.name)
					}
					if !tc.wantCalls && calls != 0 {
						t.Fatalf("unexpected volume case-sensitivity check (%d calls) for %s", calls, tc.name)
					}
				})
			}
		})
	}

	t.Run("detector-error-propagates", func(t *testing.T) {
		boom := errors.New("probe failed")
		isCaseInsensitiveDir = func(string) (bool, error) {
			return false, boom
		}
		_, err := pathWithin(mustInspect(filepath.Join(work, "graduated")), mustInspect(filepath.Join(work, "Graduated")))
		if !errors.Is(err, boom) {
			t.Fatalf("expected %v, got %v", boom, err)
		}
	})
}

func TestDirectoryCaseInsensitiveAndProbe(t *testing.T) {
	want := hostTempCaseInsensitive(t)

	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	emptyDir := filepath.Join(root, "EmptyDir")
	if err := os.Mkdir(emptyDir, 0700); err != nil {
		t.Fatal(err)
	}
	numericDir := filepath.Join(root, "2026", "09")
	if err := os.MkdirAll(numericDir, 0700); err != nil {
		t.Fatal(err)
	}
	withEntryDir := filepath.Join(root, "WithEntry")
	if err := os.Mkdir(withEntryDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(withEntryDir, "Sample.txt"), []byte("ok"), 0600); err != nil {
		t.Fatal(err)
	}
	readOnlyDir := filepath.Join(root, "ReadOnly")
	if err := os.Mkdir(readOnlyDir, 0555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(readOnlyDir, 0700) })

	beforeEmptyStat, err := os.Stat(emptyDir)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		dir  string
	}{
		{"empty", emptyDir},
		{"numeric", numericDir},
		{"with-entry", withEntryDir},
		{"read-only", readOnlyDir},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := directoryCaseInsensitive(tc.dir)
			if err != nil {
				t.Fatalf("directoryCaseInsensitive(%s): %v", tc.dir, err)
			}
			if got != want {
				t.Fatalf("directoryCaseInsensitive(%s) = %v, want %v", tc.dir, got, want)
			}
			probed, err := probeDirectoryCaseInsensitive(tc.dir)
			if err != nil {
				t.Fatalf("probeDirectoryCaseInsensitive(%s): %v", tc.dir, err)
			}
			if probed != want {
				t.Fatalf("probeDirectoryCaseInsensitive(%s) = %v, want %v", tc.dir, probed, want)
			}
		})
	}

	afterEmptyStat, err := os.Stat(emptyDir)
	if err != nil {
		t.Fatal(err)
	}
	if !beforeEmptyStat.ModTime().Equal(afterEmptyStat.ModTime()) {
		t.Fatalf("empty directory mtime changed during detection: %v -> %v", beforeEmptyStat.ModTime(), afterEmptyStat.ModTime())
	}
	assertEmptyDirectory(t, emptyDir)

	if runtime.GOOS == "darwin" {
		t.Run("macos-case-sensitive-devfs", func(t *testing.T) {
			got, err := directoryCaseInsensitive("/dev")
			if err != nil {
				t.Fatalf("directoryCaseInsensitive(/dev): %v", err)
			}
			if got {
				t.Fatalf("expected /dev on macOS to report case-sensitive, got case-insensitive")
			}
		})

		t.Run("macos-unreadable-directory", func(t *testing.T) {
			unreadable := filepath.Join(root, "NoAccess")
			if err := os.Mkdir(unreadable, 0000); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(unreadable, 0700) })

			got, err := directoryCaseInsensitive(unreadable)
			if err != nil {
				t.Fatalf("directoryCaseInsensitive(%s): %v", unreadable, err)
			}
			if got != want {
				t.Fatalf("directoryCaseInsensitive(%s) = %v, want %v", unreadable, got, want)
			}
		})
	}
}
