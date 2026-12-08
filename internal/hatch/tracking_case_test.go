package hatch

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// hostTempEquivalent independently checks whether two spellings resolve to the
// same entry on t.TempDir() without calling the production detector under test.
func hostTempEquivalent(t *testing.T, first, second string) bool {
	t.Helper()
	dir := t.TempDir()
	probe := filepath.Join(dir, first)
	if err := os.Mkdir(probe, 0700); err != nil {
		t.Fatal(err)
	}
	origInfo, err := os.Lstat(probe)
	if err != nil {
		t.Fatal(err)
	}
	altInfo, err := os.Lstat(filepath.Join(dir, second))
	if errors.Is(err, os.ErrNotExist) {
		return false
	}
	if err != nil {
		t.Fatal(err)
	}
	return os.SameFile(origInfo, altInfo)
}

func hostTempCaseInsensitive(t *testing.T) bool {
	t.Helper()
	return hostTempEquivalent(t, "CaseProbe", "caseprobe")
}

func hostTempNormalizationInsensitive(t *testing.T) bool {
	t.Helper()
	return hostTempEquivalent(t, "Caf\u00e9", "Cafe\u0301")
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

func TestPromotionNormalizationAwareMissingReservation(t *testing.T) {
	normInsensitive := hostTempNormalizationInsensitive(t)
	caseInsensitive := hostTempCaseInsensitive(t)

	t.Run("nfc-tracked-nfd-reused", func(t *testing.T) {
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
		nfcTarget := filepath.Join(work, "Caf\u00e9")
		nfdTarget := filepath.Join(work, "Cafe\u0301")

		run(t, home, true, nil, "promote", "first", nfcTarget)
		if err := os.Rename(nfcTarget, filepath.Join(home, "saved")); err != nil {
			t.Fatal(err)
		}

		if !normInsensitive {
			// Filesystems that distinguish NFC and NFD spellings allow both.
			run(t, home, true, nil, "promote", "second", nfdTarget)
			contains(t, run(t, home, true, nil, "info", "first"), "Status: promoted", "Location: "+nfcTarget, "warning:")
			contains(t, run(t, home, true, nil, "info", "second"), "Status: promoted", "Location: "+nfdTarget)
			return
		}

		contains(t, run(t, home, false, nil, "promote", "second", nfdTarget), "tracked", "first", nfcTarget)
		absent(t, nfdTarget, nfcTarget)
		assertEmptyDirectory(t, work)
		contains(t, run(t, home, true, nil, "info", "first"), "Status: promoted", "Location: "+nfcTarget, "warning:")
		contains(t, run(t, home, true, nil, "info", "second"), "Status: active")

		if caseInsensitive {
			// Combined case + normalization difference (e.g. CAFE + combining acute).
			contains(t, run(t, home, false, nil, "promote", "second", filepath.Join(home, "work", "CAFE\u0301")), "tracked", "first", nfcTarget)
			assertEmptyDirectory(t, work)
		}
	})

	t.Run("nfd-tracked-nfc-reused", func(t *testing.T) {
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
		nfdTarget := filepath.Join(work, "Cafe\u0301")
		nfcTarget := filepath.Join(work, "Caf\u00e9")

		run(t, home, true, nil, "promote", "first", nfdTarget)
		if err := os.Rename(nfdTarget, filepath.Join(home, "saved")); err != nil {
			t.Fatal(err)
		}

		if !normInsensitive {
			run(t, home, true, nil, "promote", "second", nfcTarget)
			contains(t, run(t, home, true, nil, "info", "second"), "Status: promoted", "Location: "+nfcTarget)
			return
		}

		contains(t, run(t, home, false, nil, "promote", "second", nfcTarget), "tracked", "first", nfdTarget)
		absent(t, nfcTarget, nfdTarget)
		assertEmptyDirectory(t, work)
	})

	t.Run("normalization-aliased-parent-and-containment", func(t *testing.T) {
		if !normInsensitive {
			t.Skip("normalization-sensitive filesystem")
		}
		home, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		run(t, home, true, nil, "new", "first")
		run(t, home, true, nil, "new", "second")

		parentNFC := filepath.Join(home, "Caf\u00e9")
		parentNFD := filepath.Join(home, "Cafe\u0301")
		if err := os.Mkdir(parentNFC, 0700); err != nil {
			t.Fatal(err)
		}
		tracked := filepath.Join(parentNFC, "Graduated")
		run(t, home, true, nil, "promote", "first", tracked)
		if err := os.Rename(tracked, filepath.Join(home, "saved")); err != nil {
			t.Fatal(err)
		}

		// Same final name via NFD-aliased existing parent.
		contains(t, run(t, home, false, nil, "promote", "second", filepath.Join(parentNFD, "Graduated")), "tracked", "first", tracked)
		if caseInsensitive {
			contains(t, run(t, home, false, nil, "promote", "second", filepath.Join(parentNFD, "graduated")), "tracked", "first", tracked)
		}
		assertEmptyDirectory(t, parentNFC)

		// Missing descendant under NFC blocked by promotion to NFD ancestor.
		dest := filepath.Join(home, "Dest")
		nested := filepath.Join(dest, "Caf\u00e9")
		if err := os.MkdirAll(nested, 0700); err != nil {
			t.Fatal(err)
		}
		run(t, home, true, nil, "new", "third")
		run(t, home, true, nil, "promote", "third", filepath.Join(nested, "Sub"))
		if err := os.Rename(nested, filepath.Join(home, "saved-nested")); err != nil {
			t.Fatal(err)
		}
		contains(t, run(t, home, false, nil, "promote", "second", filepath.Join(dest, "Cafe\u0301")), "tracked", "third")
		assertEmptyDirectory(t, dest)

		// Missing configured experiments_dir spelled NFC blocks NFD promotion target.
		writeConfig(t, filepath.Join(home, ".config"), "experiments_dir = '"+filepath.Join(dest, "Caf\u00e9")+"'")
		contains(t, run(t, home, false, nil, "promote", "second", filepath.Join(dest, "Cafe\u0301")), "outside")
		assertEmptyDirectory(t, dest)
	})

	t.Run("full-unicode-case-folding", func(t *testing.T) {
		fullFold := hostTempEquivalent(t, "stra\u00dfe", "STRASSE")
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
		tracked := filepath.Join(work, "stra\u00dfe")
		run(t, home, true, nil, "promote", "first", tracked)
		if err := os.Rename(tracked, filepath.Join(home, "saved")); err != nil {
			t.Fatal(err)
		}

		upper := filepath.Join(work, "STRASSE")
		if !fullFold {
			run(t, home, true, nil, "promote", "second", upper)
			contains(t, run(t, home, true, nil, "info", "second"), "Status: promoted", "Location: "+upper)
			return
		}
		contains(t, run(t, home, false, nil, "promote", "second", upper), "tracked", "first", tracked)
		contains(t, run(t, home, false, nil, "promote", "second", filepath.Join(work, "STRA\u1e9eE")), "tracked", "first", tracked)
		assertEmptyDirectory(t, work)
	})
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

func TestPathWithinFilenameSemantics(t *testing.T) {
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

	origDetector := dirFilenameSemantics
	t.Cleanup(func() { dirFilenameSemantics = origDetector })

	modes := []struct {
		name string
		sem  filenameSemantics
	}{
		{"byte-exact", filenameSemantics{caseInsensitive: false, normalizationInsensitive: false}},
		{"case-sensitive-norm-insensitive", filenameSemantics{caseInsensitive: false, normalizationInsensitive: true}},
		{"case-insensitive-norm-sensitive", filenameSemantics{caseInsensitive: true, normalizationInsensitive: false}},
		{"case-and-norm-insensitive", filenameSemantics{caseInsensitive: true, normalizationInsensitive: true}},
	}

	for _, mode := range modes {
		t.Run(mode.name, func(t *testing.T) {
			calls := 0
			dirFilenameSemantics = func(dir string) (filenameSemantics, error) {
				calls++
				return mode.sem, nil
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
					want:      mode.sem.caseInsensitive,
					wantCalls: true,
				},
				{
					name:      "missing-descendant-different-case",
					a:         filepath.Join(work, "graduated", "nested"),
					b:         filepath.Join(work, "Graduated"),
					want:      mode.sem.caseInsensitive,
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
					name:      "nfc-vs-nfd-missing-equal",
					a:         filepath.Join(work, "Cafe\u0301"),
					b:         filepath.Join(work, "Caf\u00e9"),
					want:      mode.sem.normalizationInsensitive,
					wantCalls: true,
				},
				{
					name:      "nfc-vs-nfd-missing-containment",
					a:         filepath.Join(work, "Cafe\u0301", "sub"),
					b:         filepath.Join(work, "Caf\u00e9"),
					want:      mode.sem.normalizationInsensitive,
					wantCalls: true,
				},
				{
					name:      "nfc-vs-nfd-and-case-difference",
					a:         filepath.Join(work, "CAFE\u0301"),
					b:         filepath.Join(work, "Caf\u00e9"),
					want:      mode.sem.caseInsensitive && mode.sem.normalizationInsensitive,
					wantCalls: true,
				},
				{
					name:      "full-unicode-case-fold-sharp-s",
					a:         filepath.Join(work, "STRASSE"),
					b:         filepath.Join(work, "stra\u00dfe"),
					want:      mode.sem.caseInsensitive,
					wantCalls: true,
				},
				{
					name:      "full-unicode-case-fold-capital-sharp-s",
					a:         filepath.Join(work, "STRA\u1e9eE"),
					b:         filepath.Join(work, "stra\u00dfe"),
					want:      mode.sem.caseInsensitive,
					wantCalls: true,
				},
				{
					name:      "greek-final-sigma",
					a:         filepath.Join(work, "\u03c2"),
					b:         filepath.Join(work, "\u03a3"),
					want:      mode.sem.caseInsensitive,
					wantCalls: true,
				},
				{
					name:      "turkish-dotless-i-distinct",
					a:         filepath.Join(work, "\u0131"),
					b:         filepath.Join(work, "I"),
					want:      false,
					wantCalls: false,
				},
				{
					name:      "turkish-dotted-I-distinct-from-ascii-i",
					a:         filepath.Join(work, "\u0130"),
					b:         filepath.Join(work, "i"),
					want:      false,
					wantCalls: false,
				},
				{
					name:      "turkish-dotted-I-matches-i-dot-above",
					a:         filepath.Join(work, "\u0130"),
					b:         filepath.Join(work, "i\u0307"),
					want:      mode.sem.caseInsensitive,
					wantCalls: true,
				},
				{
					name:      "symlink-aliased-parent-different-case",
					a:         filepath.Join(alias, "graduated"),
					b:         filepath.Join(work, "Graduated"),
					want:      mode.sem.caseInsensitive,
					wantCalls: true,
				},
				{
					name:      "symlink-aliased-parent-nfc-vs-nfd",
					a:         filepath.Join(alias, "Cafe\u0301"),
					b:         filepath.Join(work, "Caf\u00e9"),
					want:      mode.sem.normalizationInsensitive,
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
						t.Fatalf("expected volume filename semantics check for %s", tc.name)
					}
					if !tc.wantCalls && calls != 0 {
						t.Fatalf("unexpected volume filename semantics check (%d calls) for %s", calls, tc.name)
					}
				})
			}
		})
	}

	t.Run("invalid-utf8-distinct-bytes-do-not-collide", func(t *testing.T) {
		if componentsMatch("\xff", "\xfe", conservativeFilenameSemantics) {
			t.Fatal("distinct invalid UTF-8 bytes must not match")
		}
		if !componentsMatch("Foo\xff", "foo\xff", conservativeFilenameSemantics) {
			t.Fatal("ASCII case difference with identical trailing invalid byte should match when case-insensitive")
		}
		if componentsMatch("Foo\xff", "foo\xff", filenameSemantics{caseInsensitive: false, normalizationInsensitive: true}) {
			t.Fatal("case-sensitive semantics must not fold ASCII with invalid UTF-8")
		}
	})

	t.Run("detector-error-propagates", func(t *testing.T) {
		boom := errors.New("probe failed")
		dirFilenameSemantics = func(string) (filenameSemantics, error) {
			return filenameSemantics{}, boom
		}
		_, err := pathWithin(mustInspect(filepath.Join(work, "graduated")), mustInspect(filepath.Join(work, "Graduated")))
		if !errors.Is(err, boom) {
			t.Fatalf("expected %v, got %v", boom, err)
		}
	})
}

func TestDirectoryFilenameSemanticsAndProbe(t *testing.T) {
	want := filenameSemantics{
		caseInsensitive:          hostTempCaseInsensitive(t),
		normalizationInsensitive: hostTempNormalizationInsensitive(t),
	}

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
	withUnicodeDir := filepath.Join(root, "WithUnicode")
	if err := os.Mkdir(withUnicodeDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(withUnicodeDir, "Caf\u00e9.txt"), []byte("ok"), 0600); err != nil {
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
		{"with-unicode", withUnicodeDir},
		{"read-only", readOnlyDir},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := directoryFilenameSemantics(tc.dir)
			if err != nil {
				t.Fatalf("directoryFilenameSemantics(%s): %v", tc.dir, err)
			}
			if got != want {
				t.Fatalf("directoryFilenameSemantics(%s) = %+v, want %+v", tc.dir, got, want)
			}
			probedCase, knownCase, err := probeDirectoryEquivalence(tc.dir, toggleNameCase)
			if err != nil {
				t.Fatalf("probeDirectoryEquivalence(case, %s): %v", tc.dir, err)
			}
			if !knownCase || probedCase != want.caseInsensitive {
				t.Fatalf("probeDirectoryEquivalence(case, %s) = (%v, %v), want (%v, true)", tc.dir, probedCase, knownCase, want.caseInsensitive)
			}
		})
	}

	t.Run("normalization-probe-known-and-unknown", func(t *testing.T) {
		probedNorm, knownNorm, err := probeDirectoryEquivalence(withUnicodeDir, toggleNameNormalization)
		if err != nil {
			t.Fatalf("probeDirectoryEquivalence(norm, %s): %v", withUnicodeDir, err)
		}
		if !knownNorm || probedNorm != want.normalizationInsensitive {
			t.Fatalf("probeDirectoryEquivalence(norm, %s) = (%v, %v), want (%v, true)", withUnicodeDir, probedNorm, knownNorm, want.normalizationInsensitive)
		}

		// ASCII-only directory cannot prove normalization sensitivity by probing alone,
		// so probeDirectoryEquivalence reports known=false (callers default conservatively).
		_, knownASCII, err := probeDirectoryEquivalence(emptyDir, toggleNameNormalization)
		if err != nil {
			t.Fatalf("probeDirectoryEquivalence(norm, %s): %v", emptyDir, err)
		}
		if knownASCII {
			t.Fatalf("expected known=false for ASCII-only directory %s", emptyDir)
		}
	})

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
			got, err := directoryFilenameSemantics("/dev")
			if err != nil {
				t.Fatalf("directoryFilenameSemantics(/dev): %v", err)
			}
			if got != (filenameSemantics{caseInsensitive: false, normalizationInsensitive: false}) {
				t.Fatalf("expected /dev on macOS to report byte-exact semantics, got %+v", got)
			}
		})

		t.Run("macos-unreadable-directory", func(t *testing.T) {
			unreadable := filepath.Join(root, "NoAccess")
			if err := os.Mkdir(unreadable, 0000); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(unreadable, 0700) })

			got, err := directoryFilenameSemantics(unreadable)
			if err != nil {
				t.Fatalf("directoryFilenameSemantics(%s): %v", unreadable, err)
			}
			if got != want {
				t.Fatalf("directoryFilenameSemantics(%s) = %+v, want %+v", unreadable, got, want)
			}
		})
	}
}
