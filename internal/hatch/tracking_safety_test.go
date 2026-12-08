package hatch

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestPromotionCannotNestTrackedProjects(t *testing.T) {
	home := t.TempDir()
	run(t, home, true, nil, "new", "outer")
	run(t, home, true, nil, "new", "inner")
	outer := filepath.Join(home, "experiments", "2026-09-14-outer")
	writeConfig(t, filepath.Join(home, ".config"), "experiments_dir = '"+filepath.Join(home, "elsewhere")+"'")
	target := filepath.Join(outer, "graduated")
	contains(t, run(t, home, false, nil, "promote", "inner", target), "tracked", "outer", outer)
	absent(t, target)
	contains(t, run(t, home, true, nil, "info", "inner"), "active")
	run(t, home, true, nil, "list")
}

func TestCreationCannotNestInTrackedProject(t *testing.T) {
	home := t.TempDir()
	run(t, home, true, nil, "new", "outer")
	outer := filepath.Join(home, "experiments", "2026-09-14-outer")
	alias := filepath.Join(home, "alias")
	if err := os.Symlink(outer, alias); err != nil {
		t.Fatal(err)
	}
	writeConfig(t, filepath.Join(home, ".config"), "experiments_dir = '"+alias+"'")
	contains(t, run(t, home, false, nil, "new", "inner"), "tracked", "outer")
	absent(t, filepath.Join(outer, "2026-09-14-inner"))
	run(t, home, true, nil, "list")
}

func TestPromotionCannotContainMissingTrackedProject(t *testing.T) {
	home := t.TempDir()
	run(t, home, true, nil, "new", "first")
	run(t, home, true, nil, "new", "second")
	root := filepath.Join(home, "destination")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	run(t, home, true, nil, "promote", "first", filepath.Join(root, "graduated"))
	if err := os.Rename(root, filepath.Join(home, "moved")); err != nil {
		t.Fatal(err)
	}
	contains(t, run(t, home, false, nil, "promote", "second", root), "tracked", "first")
	absent(t, root)
	contains(t, run(t, home, true, nil, "info", "second"), "active")
}

func TestMutationsProtectExistingTrackedDescendants(t *testing.T) {
	for _, operation := range []string{"promote", "remove"} {
		t.Run(operation, func(t *testing.T) {
			home := t.TempDir()
			run(t, home, true, nil, "new", "outer")
			outer := filepath.Join(home, "experiments", "2026-09-14-outer")
			run(t, home, true, nil, "new", "inner")
			root := filepath.Join(home, "independent")
			if err := os.Mkdir(root, 0700); err != nil {
				t.Fatal(err)
			}
			run(t, home, true, nil, "promote", "inner", filepath.Join(root, "graduated"))
			// Simulate pre-existing nesting/external rearrangement without seeding
			// private registry state. The recorded parent now aliases outer/nested.
			nested := filepath.Join(outer, "nested")
			if err := os.Rename(root, nested); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(nested, root); err != nil {
				t.Fatal(err)
			}
			before := run(t, home, true, nil, "info", "inner")
			args := []string{"remove", "outer", "--force"}
			if operation == "promote" {
				args = []string{"promote", "outer", filepath.Join(home, "destination")}
			}
			contains(t, run(t, home, false, nil, args...), "tracked", "inner")
			if _, err := os.Stat(filepath.Join(nested, "graduated")); err != nil {
				t.Fatal(err)
			}
			if got := run(t, home, true, nil, "info", "inner"); got != before {
				t.Fatalf("changed descendant: %s", got)
			}
			contains(t, run(t, home, true, nil, "info", "outer"), "active")
		})
	}
}

func TestCreationRejectsMissingTrackedLocation(t *testing.T) {
	home := t.TempDir()
	run(t, home, true, nil, "new", "first")
	root := filepath.Join(home, "destination")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	var err error
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "2026-09-14-second")
	run(t, home, true, nil, "promote", "first", target)
	if err := os.Rename(target, filepath.Join(root, "moved")); err != nil {
		t.Fatal(err)
	}
	writeConfig(t, filepath.Join(home, ".config"), "experiments_dir = '"+root+"'")
	contains(t, run(t, home, false, nil, "new", "second"), "tracked", "first", target)
	absent(t, target)
	contains(t, run(t, home, true, nil, "list"), "first", "promoted")
	run(t, home, true, nil, "new", "third")
}

func TestDanglingTrackedSymlinkAllowsDisjointProjects(t *testing.T) {
	for _, kind := range []string{"absolute", "relative", "dangling-ancestor"} {
		t.Run(kind, func(t *testing.T) {
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			run(t, home, true, nil, "new", "broken")
			location := filepath.Join(home, "experiments", "2026-09-14-broken")
			switch kind {
			case "absolute":
				if err := os.Remove(location); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Join(home, "elsewhere", "missing"), location); err != nil {
					t.Fatal(err)
				}
			case "relative":
				if err := os.Remove(location); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Join("..", "elsewhere", "missing"), location); err != nil {
					t.Fatal(err)
				}
			case "dangling-ancestor":
				root := filepath.Join(home, "promoted-root")
				if err := os.Mkdir(root, 0700); err != nil {
					t.Fatal(err)
				}
				run(t, home, true, nil, "promote", "broken", filepath.Join(root, "graduated"))
				if err := os.RemoveAll(root); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Join("elsewhere", "missing-root"), root); err != nil {
					t.Fatal(err)
				}
			}

			// Creating in both the default experiments directory (sibling) and a
			// disjoint configured directory, plus promoting and removing unrelated
			// projects, must succeed even when another tracked path is dangling.
			run(t, home, true, nil, "new", "sibling")
			disjoint := filepath.Join(home, "disjoint-experiments")
			writeConfig(t, filepath.Join(home, ".config"), "experiments_dir = '"+disjoint+"'")
			run(t, home, true, nil, "new", "unrelated")
			run(t, home, true, nil, "new", "disposable")
			promotedTarget := filepath.Join(home, "graduated-unrelated")
			run(t, home, true, nil, "promote", "unrelated", promotedTarget)
			contains(t, run(t, home, true, nil, "info", "unrelated"), "Status: promoted", "Location: "+promotedTarget)
			run(t, home, true, []string{"HATCH_TEST_TRASH_TARGET=" + filepath.Join(home, "trashed")}, "remove", "disposable", "--force")
		})
	}
}

func TestDanglingTrackedSymlinkReservesAliasAndRecordedPath(t *testing.T) {
	t.Run("relative-alias-overlap-rejected", func(t *testing.T) {
		home, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		run(t, home, true, nil, "new", "broken")
		run(t, home, true, nil, "new", "other")
		location := filepath.Join(home, "experiments", "2026-09-14-broken")
		if err := os.Remove(location); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join("..", "target-root", "2026-09-14-clash"), location); err != nil {
			t.Fatal(err)
		}

		// Creating directly at the relative dangling target must be rejected.
		targetRoot := filepath.Join(home, "target-root")
		writeConfig(t, filepath.Join(home, ".config"), "experiments_dir = '"+targetRoot+"'")
		contains(t, run(t, home, false, nil, "new", "clash"), "tracked", "broken")
		absent(t, filepath.Join(targetRoot, "2026-09-14-clash"))

		// Creating nested beneath the relative dangling target must be rejected.
		nestedExperiments := filepath.Join(targetRoot, "2026-09-14-clash", "sub")
		writeConfig(t, filepath.Join(home, ".config"), "experiments_dir = '"+nestedExperiments+"'")
		contains(t, run(t, home, false, nil, "new", "nested"), "tracked", "broken")
		absent(t, filepath.Join(targetRoot, "2026-09-14-clash"))

		// Promoting to an ancestor of the dangling target must be rejected.
		contains(t, run(t, home, false, nil, "promote", "other", targetRoot), "tracked", "broken")
		absent(t, targetRoot)
		contains(t, run(t, home, true, nil, "info", "other"), "Status: active")

		// Sibling inside target-root does not overlap and must succeed.
		writeConfig(t, filepath.Join(home, ".config"), "experiments_dir = '"+targetRoot+"'")
		run(t, home, true, nil, "new", "sibling")
	})

	t.Run("recorded-path-stays-reserved", func(t *testing.T) {
		for _, operation := range []string{"promote", "remove"} {
			t.Run(operation, func(t *testing.T) {
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				run(t, home, true, nil, "new", "outer")
				outer := filepath.Join(home, "experiments", "2026-09-14-outer")
				run(t, home, true, nil, "new", "inner")
				root := filepath.Join(home, "independent")
				if err := os.Mkdir(root, 0700); err != nil {
					t.Fatal(err)
				}
				run(t, home, true, nil, "promote", "inner", filepath.Join(root, "graduated"))
				nested := filepath.Join(outer, "nested")
				if err := os.Rename(root, nested); err != nil {
					t.Fatal(err)
				}
				// Replace the moved directory with a dangling symlink pointing outside outer,
				// while inner's recorded location still traverses outer/nested/graduated.
				if err := os.Remove(filepath.Join(nested, "graduated")); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Join(home, "outside-missing"), filepath.Join(nested, "graduated")); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(nested, root); err != nil {
					t.Fatal(err)
				}
				args := []string{"remove", "outer", "--force"}
				if operation == "promote" {
					args = []string{"promote", "outer", filepath.Join(home, "destination")}
				}
				contains(t, run(t, home, false, nil, args...), "tracked", "inner")
				contains(t, run(t, home, true, nil, "info", "outer"), "Status: active")
				// The dangling target alias itself also stays reserved.
				contains(t, run(t, home, false, nil, "promote", "outer", filepath.Join(home, "outside-missing")), "tracked", "inner")
				absent(t, filepath.Join(home, "outside-missing"))
			})
		}
	})

	t.Run("symlink-before-parent-ref-in-dangling-target", func(t *testing.T) {
		home, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(home, "real", "nested"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(home, "real", "nested"), filepath.Join(home, "alias")); err != nil {
			t.Fatal(err)
		}
		run(t, home, true, nil, "new", "broken")
		run(t, home, true, nil, "new", "other")
		location := filepath.Join(home, "experiments", "2026-09-14-broken")
		if err := os.Remove(location); err != nil {
			t.Fatal(err)
		}
		// ../alias/../missing resolves through alias -> real/nested, then .. -> real/missing,
		// NOT lexically to home/missing. Avoid filepath.Join, which would clean "alias/..".
		if err := os.Symlink("../alias/../missing", location); err != nil {
			t.Fatal(err)
		}
		contains(t, run(t, home, false, nil, "promote", "other", filepath.Join(home, "real", "missing")), "tracked", "broken")
		absent(t, filepath.Join(home, "real", "missing"))
		run(t, home, true, nil, "promote", "other", filepath.Join(home, "missing"))
	})
}

func TestDanglingTrackedSymlinkPreservesMutationSourceChecks(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	run(t, home, true, nil, "new", "broken")
	location := filepath.Join(home, "experiments", "2026-09-14-broken")
	if err := os.Remove(location); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, "missing"), location); err != nil {
		t.Fatal(err)
	}

	target := filepath.Join(home, "promoted")
	contains(t, run(t, home, false, nil, "promote", "broken", target), "not a directory")
	absent(t, target)
	contains(t, run(t, home, true, nil, "info", "broken"), "Status: active")

	trashTarget := filepath.Join(home, "trashed")
	contains(t, run(t, home, false, []string{"HATCH_TEST_TRASH_TARGET=" + trashTarget}, "remove", "broken", "--force"), "not a directory")
	absent(t, trashTarget)
	contains(t, run(t, home, true, nil, "info", "broken"), "Status: active")
	info, err := os.Lstat(location)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("expected dangling symlink preserved at %s: %v", location, err)
	}
}

func TestTrackedPathResolutionPreservesErrors(t *testing.T) {
	t.Run("symlink-cycle", func(t *testing.T) {
		home, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		run(t, home, true, nil, "new", "looped")
		location := filepath.Join(home, "experiments", "2026-09-14-looped")
		if err := os.Remove(location); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("2026-09-14-looped", location); err != nil {
			t.Fatal(err)
		}
		disjoint := filepath.Join(home, "disjoint")
		writeConfig(t, filepath.Join(home, ".config"), "experiments_dir = '"+disjoint+"'")
		contains(t, run(t, home, false, nil, "new", "unrelated"), "inspect tracked experimental project", "looped")
		absent(t, filepath.Join(disjoint, "2026-09-14-unrelated"))
	})

	t.Run("inaccessible-component", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root bypasses directory permissions")
		}
		home, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		locked := filepath.Join(home, "locked")
		if err := os.Mkdir(locked, 0700); err != nil {
			t.Fatal(err)
		}
		run(t, home, true, nil, "new", "blocked")
		location := filepath.Join(home, "experiments", "2026-09-14-blocked")
		if err := os.Remove(location); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(locked, "missing"), location); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(locked, 0000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := os.Chmod(locked, 0700); err != nil {
				t.Error(err)
			}
		})
		disjoint := filepath.Join(home, "disjoint")
		writeConfig(t, filepath.Join(home, ".config"), "experiments_dir = '"+disjoint+"'")
		contains(t, run(t, home, false, nil, "new", "unrelated"), "inspect tracked experimental project", "blocked", "permission denied")
		absent(t, filepath.Join(disjoint, "2026-09-14-unrelated"))
	})
}

func TestResolveReservedPathsEdgeCases(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	// Chained relative dangling symlinks preserve each alias and the final target.
	hopDir := filepath.Join(root, "hops")
	if err := os.Mkdir(hopDir, 0700); err != nil {
		t.Fatal(err)
	}
	link1 := filepath.Join(root, "link1")
	link2 := filepath.Join(hopDir, "link2")
	if err := os.Symlink(filepath.Join("hops", "link2"), link1); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..", "final-missing"), link2); err != nil {
		t.Fatal(err)
	}
	got, err := resolveReservedPaths(link1)
	if err != nil {
		t.Fatalf("resolveReservedPaths(%s): %v", link1, err)
	}
	want := []string{link1, link2, filepath.Join(root, "final-missing")}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got[%d] = %q, want %q (all: %v)", i, got[i], want[i], got)
		}
	}

	// Non-directory intermediate components preserve ENOTDIR.
	regularFile := filepath.Join(root, "regular")
	if err := os.WriteFile(regularFile, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		filepath.Join(regularFile, "child"),
		regularFile + "/..",
		regularFile + "/",
	} {
		if _, err := resolveReservedPaths(bad); !errors.Is(err, syscall.ENOTDIR) {
			t.Fatalf("resolveReservedPaths(%q): got %v, want ENOTDIR", bad, err)
		}
	}

	// Mutual symlink cycle preserves ELOOP.
	cycleA := filepath.Join(root, "cycle-a")
	cycleB := filepath.Join(root, "cycle-b")
	if err := os.Symlink("cycle-b", cycleA); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("cycle-a", cycleB); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveReservedPaths(cycleA); !errors.Is(err, syscall.ELOOP) {
		t.Fatalf("resolveReservedPaths(%q): got %v, want ELOOP", cycleA, err)
	}
}
