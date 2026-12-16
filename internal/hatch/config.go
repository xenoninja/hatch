package hatch

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

// Resolve the same configured locations for commands and browser snapshots,
// without opening or initializing storage.
func storageDirectories() (root, experiments string, err error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", "", err
	}
	home, err = filepath.Abs(home)
	if err != nil {
		return "", "", err
	}
	experiments, err = experimentsDirectory(home)
	if err != nil {
		return "", "", err
	}
	data, err := xdgHome("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	if err != nil {
		return "", "", err
	}
	return filepath.Join(data, "hatch"), experiments, nil
}

func experimentsDirectory(home string) (string, error) {
	configHome, err := xdgHome("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	if err != nil {
		return "", err
	}
	path := filepath.Join(configHome, "hatch", "config.toml")
	directory := filepath.Join(home, "experiments")
	configured := false

	info, err := os.Lstat(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("read configuration %s: %w", path, err)
	}
	if err == nil {
		data, err := os.ReadFile(path)
		if err != nil {
			if info.Mode()&os.ModeSymlink != 0 && errors.Is(err, os.ErrNotExist) {
				return "", fmt.Errorf("read configuration %s: dangling symlink: %w", path, err)
			}
			return "", fmt.Errorf("read configuration %s: %w", path, err)
		}
		var config struct {
			ExperimentsDir *string `toml:"experiments_dir"`
		}
		if err := toml.Unmarshal(data, &config); err != nil {
			return "", fmt.Errorf("configuration %s: %w", path, err)
		}
		if config.ExperimentsDir != nil {
			configured = true
			directory = *config.ExperimentsDir
			if strings.HasPrefix(directory, "~/") {
				directory = home + string(filepath.Separator) + directory[2:]
			}
			if !filepath.IsAbs(directory) {
				return "", fmt.Errorf("configuration %s: experiments_dir must be absolute or begin with ~/", path)
			}
		}
	}

	directory, err = resolveConfiguredDirectory(directory)
	if err != nil {
		if configured {
			return "", fmt.Errorf("configuration %s: invalid experiments_dir: %w", path, err)
		}
		return "", fmt.Errorf("invalid default experiments directory: %w", err)
	}
	return directory, nil
}

// Resolve components before processing later ".." entries: lexical cleaning
// would discard symlinks (and invalid existing components). Missing directories
// remain valid without being created until a mutation needs them.
func resolveConfiguredDirectory(path string) (string, error) {
	current := string(filepath.Separator)
	for _, component := range strings.Split(path, string(filepath.Separator)) {
		if component == "" || component == "." {
			continue
		}
		if component == ".." {
			current = filepath.Dir(current)
			continue
		}
		current = filepath.Join(current, component)
		info, err := os.Lstat(current)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			current, err = filepath.EvalSymlinks(current)
			if err != nil {
				return "", err
			}
			info, err = os.Stat(current)
			if err != nil {
				return "", err
			}
		}
		if !info.IsDir() {
			return "", fmt.Errorf("not a directory: %s", current)
		}
	}
	return current, nil
}

// XDG homes must be absolute; empty and relative values use the defaults.
func xdgHome(name, fallback string) (string, error) {
	value := os.Getenv(name)
	if !filepath.IsAbs(value) {
		return fallback, nil
	}
	// Join would otherwise discard symlinks before resolving "..".
	if !containsParentRef(splitPathComponents(value)) {
		return filepath.Clean(value), nil
	}
	dir, err := resolveConfiguredDirectory(value)
	if err != nil {
		return "", fmt.Errorf("invalid %s: %w", name, err)
	}
	return dir, nil
}
