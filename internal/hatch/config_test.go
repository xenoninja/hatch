package hatch

import (
	"os"
	"path/filepath"
	"testing"
)

func writeConfig(t *testing.T, root, content string) {
	t.Helper()
	path := filepath.Join(root, "hatch", "config.toml")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func absent(t *testing.T, paths ...string) {
	t.Helper()
	for _, path := range paths {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("expected absent %s: %v", path, err)
		}
	}
}

func TestConfiguredExperiments(t *testing.T) {
	for _, kind := range []string{"default-config", "xdg-config", "tilde"} {
		t.Run(kind, func(t *testing.T) {
			home, outside := t.TempDir(), t.TempDir()
			root, configured, want := filepath.Join(home, ".config"), filepath.Join(outside, "new", "nested", "experiments"), filepath.Join(outside, "new", "nested", "experiments")
			var env []string
			if kind == "xdg-config" {
				root = filepath.Join(outside, "config")
				env = []string{"XDG_CONFIG_HOME=" + root}
				writeConfig(t, filepath.Join(home, ".config"), "invalid TOML")
			}
			if kind == "tilde" {
				configured = "~/custom experiments"
				want = filepath.Join(home, "custom experiments")
			}
			writeConfig(t, root, "# Project storage\nexperiments_dir = '"+configured+"'\n")
			contains(t, run(t, home, false, env, "info", "first"), "unknown")
			absent(t, want, filepath.Join(home, ".local"))
			contains(t, run(t, home, true, env, "new", "first"), filepath.Join(want, "2026-09-14-first"))
			contains(t, run(t, home, true, env, "info", "first"), filepath.Join(want, "2026-09-14-first"))
			absent(t, filepath.Join(home, "experiments"))
		})
	}
}

func TestConfiguredExperimentsResolveSymlinkBeforeParent(t *testing.T) {
	for _, kind := range []string{"absolute", "tilde"} {
		t.Run(kind, func(t *testing.T) {
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(home, "real", "nested"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("real/nested", filepath.Join(home, "alias")); err != nil {
				t.Fatal(err)
			}
			configured := home + "/alias/../experiments"
			if kind == "tilde" {
				configured = "~/alias/../experiments"
			}
			writeConfig(t, filepath.Join(home, ".config"), "experiments_dir = '"+configured+"'")
			want := filepath.Join(home, "real", "experiments")
			lexical := filepath.Join(home, "experiments")
			contains(t, run(t, home, false, nil, "info", "first"), "unknown")
			absent(t, want, lexical, filepath.Join(home, ".local"))
			location := filepath.Join(want, "2026-09-14-first")
			contains(t, run(t, home, true, nil, "new", "first"), location)
			contains(t, run(t, home, true, nil, "info", "first"), location)
			if info, err := os.Stat(location); err != nil || !info.IsDir() {
				t.Fatalf("expected project directory %s: %v", location, err)
			}
			absent(t, lexical)
		})
	}
}

func TestInvalidConfiguration(t *testing.T) {
	for _, value := range []string{"experiments_dir = [", "experiments_dir = 42", "experiments_dir = ''", "experiments_dir = 'relative/path'", "experiments_dir = '~other/path'", "experiments_dir = '~'", "experiments_dir = \"/bad\\u0000path\"", "file", "file-parent", "file-before-parent", "dangling-link", "dangling-link-before-parent"} {
		t.Run(value, func(t *testing.T) {
			home := t.TempDir()
			if value == "file" || value == "file-parent" || value == "file-before-parent" || value == "dangling-link" || value == "dangling-link-before-parent" {
				path := filepath.Join(home, "not-directory")
				if value == "dangling-link" || value == "dangling-link-before-parent" {
					if err := os.Symlink("missing", path); err != nil {
						t.Fatal(err)
					}
				} else if err := os.WriteFile(path, []byte("keep"), 0600); err != nil {
					t.Fatal(err)
				}
				if value == "file-parent" {
					path = filepath.Join(path, "child")
				}
				if value == "file-before-parent" || value == "dangling-link-before-parent" {
					path += "/../experiments"
				}
				value = "experiments_dir = '" + path + "'"
			}
			writeConfig(t, filepath.Join(home, ".config"), value)
			for _, command := range []string{"new", "info"} {
				contains(t, run(t, home, false, nil, command, "first"), "configuration")
			}
			absent(t, filepath.Join(home, ".local"), filepath.Join(home, "experiments"))
			run(t, home, true, nil, "--help")
		})
	}
}

func TestConfigurationChangesPreserveLocationsAndRecovery(t *testing.T) {
	for _, point := range []string{"", "before-directory", "after-directory", "before-registry", "during-registry", "after-registry"} {
		t.Run(point, func(t *testing.T) {
			home, outside := t.TempDir(), t.TempDir()
			config, oldRoot, newRoot := filepath.Join(home, ".config"), filepath.Join(outside, "old"), filepath.Join(outside, "new")
			env := []string{"XDG_DATA_HOME=" + filepath.Join(outside, "data")}
			writeConfig(t, config, "experiments_dir = '"+oldRoot+"'")
			controls := append(append([]string{}, env...), "HATCH_TEST_INTERRUPT="+point)
			run(t, home, point == "", controls, "new", "first")
			writeConfig(t, config, "experiments_dir = '"+newRoot+"'")
			location := filepath.Join(oldRoot, "2026-09-14-first")
			switch point {
			case "before-directory":
				contains(t, run(t, home, false, env, "info", "first"), "unknown")
				absent(t, location, newRoot)
				contains(t, run(t, home, true, env, "new", "first"), filepath.Join(newRoot, "2026-09-14-first"))
			case "after-directory":
				sentinel := filepath.Join(location, "valuable.txt")
				if err := os.WriteFile(sentinel, []byte("keep"), 0600); err != nil {
					t.Fatal(err)
				}
				contains(t, run(t, home, false, env, "info", "first"), "uncertain", location)
				contains(t, run(t, home, false, env, "new", "second"), "mutations blocked", location)
				if data, err := os.ReadFile(sentinel); err != nil || string(data) != "keep" {
					t.Fatal("files changed", err)
				}
				absent(t, newRoot)
			default:
				contains(t, run(t, home, true, env, "info", "first"), location, "Status: active")
				absent(t, newRoot)
				contains(t, run(t, home, false, env, "new", "first"), "already tracked")
				contains(t, run(t, home, true, env, "new", "second"), filepath.Join(newRoot, "2026-09-14-second"))
				if _, err := os.Stat(location); err != nil {
					t.Fatal(err)
				}
				absent(t, filepath.Join(newRoot, "2026-09-14-first"))
			}
		})
	}
}

func TestConfigurationDefaults(t *testing.T) {
	for _, kind := range []string{"empty-config", "unset-key", "empty-xdg", "relative-xdg"} {
		t.Run(kind, func(t *testing.T) {
			home := t.TempDir()
			var env []string
			switch kind {
			case "empty-config":
				writeConfig(t, filepath.Join(home, ".config"), "")
			case "unset-key":
				writeConfig(t, filepath.Join(home, ".config"), "# No settings yet\n")
			case "empty-xdg":
				env = []string{"XDG_CONFIG_HOME=", "XDG_DATA_HOME="}
			case "relative-xdg":
				env = []string{"XDG_CONFIG_HOME=relative", "XDG_DATA_HOME=relative"}
			}
			contains(t, run(t, home, true, env, "new", "first"), filepath.Join(home, "experiments", "2026-09-14-first"))
			contains(t, run(t, home, true, env, "info", "first"), "Status: active")
			if _, err := os.Stat(filepath.Join(home, ".local", "share", "hatch", "hatch.db")); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestStorageBelowExecuteOnlyAncestor(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory permissions")
	}
	home, ancestor := t.TempDir(), filepath.Join(t.TempDir(), "private")
	base := filepath.Join(ancestor, "usable")
	if err := os.MkdirAll(base, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(ancestor, 0100); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(ancestor, 0700); err != nil {
			t.Error(err)
		}
	})
	writeConfig(t, filepath.Join(home, ".config"), "experiments_dir = '"+filepath.Join(base, "experiments")+"'")
	env := []string{"XDG_DATA_HOME=" + filepath.Join(base, "data")}
	run(t, home, true, env, "new", "first")
	contains(t, run(t, home, true, env, "info", "first"), filepath.Join(base, "experiments", "2026-09-14-first"))
	// Retry storage initialization after interruption without reading the ancestor.
	interrupted := append(append([]string{}, env...), "HATCH_TEST_INTERRUPT=before-storage-sync")
	run(t, home, false, interrupted, "new", "second")
	run(t, home, true, env, "new", "second")
}

func TestXDGStorage(t *testing.T) {
	home, outside := t.TempDir(), t.TempDir()
	config, data := filepath.Join(outside, "config"), filepath.Join(outside, "nested", "data")
	env := []string{"XDG_CONFIG_HOME=" + config, "XDG_DATA_HOME=" + data}
	contains(t, run(t, home, false, env, "info", "unknown"), "unknown experimental project")
	absent(t, config, data, filepath.Join(home, "experiments"))
	contains(t, run(t, home, true, env, "new", "first"), filepath.Join(home, "experiments", "2026-09-14-first"))
	if _, err := os.Stat(filepath.Join(data, "hatch", "hatch.db")); err != nil {
		t.Fatal(err)
	}
	contains(t, run(t, home, true, env, "info", "first"), "Status: active")
	absent(t, config, filepath.Join(home, ".local"))
	contains(t, run(t, home, false, []string{"XDG_DATA_HOME=" + filepath.Join(outside, "other")}, "info", "first"), "unknown experimental project")
	absent(t, filepath.Join(outside, "other"))
}

func TestXDGPathsResolveSymlinkBeforeParent(t *testing.T) {
	home := resolvedTempDir(t)
	real := filepath.Join(home, "real")
	if err := os.MkdirAll(filepath.Join(real, "nested"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real/nested", filepath.Join(home, "alias")); err != nil {
		t.Fatal(err)
	}
	writeConfig(t, filepath.Join(real, "config"), "experiments_dir = '~/custom'")
	env := []string{"XDG_CONFIG_HOME=" + home + "/alias/../config", "XDG_DATA_HOME=" + home + "/alias/../data"}
	run(t, home, true, env, "list")
	absent(t, filepath.Join(real, "data"))
	want := filepath.Join(home, "custom", "2026-09-14-first")
	contains(t, run(t, home, true, env, "new", "first"), "Location: "+want)
	absent(t, filepath.Join(home, "data"), filepath.Join(home, "experiments"))
	assertPath(t, home, []string{"XDG_DATA_HOME=" + filepath.Join(real, "data")}, want+"\n", "", "path", "first")
}

func TestXDGPathsRejectFileBeforeParent(t *testing.T) {
	home := resolvedTempDir(t)
	if err := os.WriteFile(filepath.Join(home, "file"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME"} {
		env := []string{name + "=" + home + "/file/../other"}
		assertPath(t, home, env, "", name, "new", "first")
		absent(t, filepath.Join(home, "other"), filepath.Join(home, ".local"), filepath.Join(home, "experiments"))
	}
}

func TestDefaultExperimentsResolveSymlink(t *testing.T) {
	for _, kind := range []string{"no-config", "unset-key"} {
		t.Run(kind, func(t *testing.T) {
			home := resolvedTempDir(t)
			if kind == "unset-key" {
				writeConfig(t, filepath.Join(home, ".config"), "# Default experiments dir\n")
			}

			// Absent default experiments directory: inspection creates nothing.
			contains(t, run(t, home, false, nil, "info", "first"), "unknown experimental project")
			contains(t, run(t, home, true, nil, "list"), "No experimental projects tracked.")
			assertPath(t, home, nil, "", "unknown experimental project", "path", "first")
			absent(t, filepath.Join(home, "experiments"), filepath.Join(home, ".local"))

			realA := filepath.Join(home, "real-a")
			realB := filepath.Join(home, "real-b")
			for _, dir := range []string{realA, realB} {
				if err := os.Mkdir(dir, 0700); err != nil {
					t.Fatal(err)
				}
			}
			link := filepath.Join(home, "experiments")
			if err := os.Symlink(realA, link); err != nil {
				t.Fatal(err)
			}

			// Fresh inspection through a symlinked ~/experiments still creates nothing.
			contains(t, run(t, home, false, nil, "info", "first"), "unknown experimental project")
			absent(t, filepath.Join(home, ".local"))
			entries, err := os.ReadDir(realA)
			if err != nil || len(entries) != 0 {
				t.Fatalf("inspection modified real-a: %v %v", entries, err)
			}

			firstLocation := filepath.Join(realA, "2026-09-14-first")
			contains(t, run(t, home, true, nil, "new", "first"), "Location: "+firstLocation+"\n")
			assertPath(t, home, nil, firstLocation+"\n", "", "path", "first")

			// Retargeting ~/experiments must not redirect the already recorded project.
			if err := os.Remove(link); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(realB, link); err != nil {
				t.Fatal(err)
			}
			contains(t, run(t, home, true, nil, "info", "first"), "Location: "+firstLocation+"\n")
			assertPath(t, home, nil, firstLocation+"\n", "", "path", "first")
			secondLocation := filepath.Join(realB, "2026-09-14-second")
			contains(t, run(t, home, true, nil, "new", "second"), "Location: "+secondLocation+"\n")
			assertPath(t, home, nil, secondLocation+"\n", "", "path", "second")
			absent(t, filepath.Join(realB, "2026-09-14-first"))
		})
	}
}

func TestInvalidDefaultExperimentsDirectory(t *testing.T) {
	for _, kind := range []string{"file", "dangling-link"} {
		t.Run(kind, func(t *testing.T) {
			home := resolvedTempDir(t)
			target := filepath.Join(home, "experiments")
			if kind == "file" {
				if err := os.WriteFile(target, []byte("keep"), 0600); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := os.Symlink("missing", target); err != nil {
					t.Fatal(err)
				}
			}
			for _, args := range [][]string{{"new", "first"}, {"info", "first"}, {"list"}, {"path", "first"}} {
				contains(t, run(t, home, false, nil, args...), "default experiments directory")
			}
			absent(t, filepath.Join(home, ".local"))
			run(t, home, true, nil, "--help")
		})
	}
}

func TestDanglingConfigSymlink(t *testing.T) {
	for _, kind := range []string{"default-config", "xdg-config"} {
		t.Run(kind, func(t *testing.T) {
			home, outside := resolvedTempDir(t), resolvedTempDir(t)
			configRoot := filepath.Join(home, ".config")
			dataRoot := filepath.Join(home, ".local")
			var env []string
			if kind == "xdg-config" {
				configRoot = filepath.Join(outside, "config")
				dataRoot = filepath.Join(outside, "data")
				env = []string{"XDG_CONFIG_HOME=" + configRoot, "XDG_DATA_HOME=" + dataRoot}
			}
			configDir := filepath.Join(configRoot, "hatch")
			if err := os.MkdirAll(configDir, 0700); err != nil {
				t.Fatal(err)
			}
			configPath := filepath.Join(configDir, "config.toml")
			if err := os.Symlink(filepath.Join(outside, "missing.toml"), configPath); err != nil {
				t.Fatal(err)
			}
			for _, args := range [][]string{{"new", "first"}, {"info", "first"}, {"list"}, {"path", "first"}, {"status", "first", "active"}, {"remove", "first", "--force"}} {
				contains(t, run(t, home, false, env, args...), "configuration", "dangling symlink")
			}
			absent(t, dataRoot, filepath.Join(home, ".local"), filepath.Join(home, "experiments"))
			run(t, home, true, env, "--help")
			run(t, home, true, env, "--version")
			run(t, home, true, env, "shell-init", "bash")

			// A valid symlink target works normally.
			realTarget := filepath.Join(outside, "real-experiments")
			if err := os.WriteFile(filepath.Join(outside, "missing.toml"), []byte("experiments_dir = '"+realTarget+"'\n"), 0600); err != nil {
				t.Fatal(err)
			}
			contains(t, run(t, home, true, env, "new", "first"), "Location: "+filepath.Join(realTarget, "2026-09-14-first")+"\n")
		})
	}
}
