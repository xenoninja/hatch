package hatch

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

var isCaseInsensitiveDir = directoryCaseInsensitive

type resolvedPath struct {
	path         string
	existing     string
	existingInfo os.FileInfo
	missing      []string
}

// Resolve existing ancestors even when the configured experiments directory or
// a tracked location is absent. Splitting into the deepest existing ancestor
// and its missing tail lets containment checks compare aliased parents by
// directory identity and missing components by volume filename semantics.
func inspectPath(path string) (resolvedPath, error) {
	if path == "" {
		return resolvedPath{}, os.ErrNotExist
	}
	trimmed := strings.TrimRight(path, string(filepath.Separator))
	if trimmed == "" {
		trimmed = string(filepath.Separator)
	}
	resolved, err := filepath.EvalSymlinks(trimmed)
	if err == nil {
		info, statErr := os.Stat(resolved)
		if statErr != nil {
			return resolvedPath{}, statErr
		}
		return resolvedPath{path: resolved, existing: resolved, existingInfo: info}, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return resolvedPath{}, err
	}
	if _, linkErr := os.Lstat(trimmed); !errors.Is(linkErr, os.ErrNotExist) {
		return resolvedPath{}, err
	}
	parent := filepath.Dir(trimmed)
	if parent == trimmed {
		return resolvedPath{}, err
	}
	rp, err := inspectPath(parent)
	if err != nil {
		return resolvedPath{}, err
	}
	base := filepath.Base(trimmed)
	rp.path = filepath.Join(rp.path, base)
	if base != "." {
		rp.missing = append(rp.missing, base)
	}
	return rp, nil
}

// Tracked locations must remain independent: moving or trashing one project
// must never move another project's files. Missing locations remain reserved.
// Call under the registry lock, before recording intent or changing files.
func (s *store) guardIndependentLocation(location, exceptName string) error {
	projects, err := s.list()
	if err != nil {
		return err
	}
	resolved, err := inspectPath(location)
	if err != nil {
		return fmt.Errorf("inspect project location %s: %w", location, err)
	}
	for _, p := range projects {
		if p.Name == exceptName {
			continue
		}
		other, err := inspectPath(p.Location)
		if err != nil {
			return fmt.Errorf("inspect tracked experimental project %q at %s: %w", p.Name, p.Location, err)
		}
		overlap, err := pathWithin(resolved, other)
		if err != nil {
			return err
		}
		if !overlap {
			overlap, err = pathWithin(other, resolved)
			if err != nil {
				return err
			}
		}
		if overlap {
			return fmt.Errorf("location %s overlaps already tracked experimental project %q at %s", location, p.Name, p.Location)
		}
	}
	return nil
}

// pathWithin reports whether a is equal to or inside b, accounting for symlink
// and case-aliased existing parents as well as volume case-sensitivity for
// missing path components.
func pathWithin(a, b resolvedPath) (bool, error) {
	if len(b.missing) == 0 {
		if within(a.existing, b.existing) {
			return true, nil
		}
		if os.SameFile(b.existingInfo, a.existingInfo) {
			return true, nil
		}
		for current := a.existing; ; {
			parent := filepath.Dir(current)
			if parent == current {
				return false, nil
			}
			current = parent
			actual, err := os.Stat(current)
			if err != nil {
				return false, fmt.Errorf("inspect %s: %w", current, err)
			}
			if os.SameFile(b.existingInfo, actual) {
				return true, nil
			}
		}
	}
	if len(a.missing) < len(b.missing) {
		return false, nil
	}
	if !os.SameFile(a.existingInfo, b.existingInfo) {
		return false, nil
	}
	exact := true
	for i, want := range b.missing {
		got := a.missing[i]
		if got == want {
			continue
		}
		exact = false
		if !strings.EqualFold(got, want) {
			return false, nil
		}
	}
	if exact {
		return true, nil
	}
	return isCaseInsensitiveDir(a.existing)
}

// probeDirectoryCaseInsensitive performs a strictly read-only probe of existing
// entries on the same filesystem to infer whether dir uses case-insensitive
// filename matching. It never creates, modifies, or deletes files.
func probeDirectoryCaseInsensitive(dir string) (bool, error) {
	dirInfo, err := os.Lstat(dir)
	if err != nil {
		return false, fmt.Errorf("inspect %s: %w", dir, err)
	}
	if result, ok, err := probeEntriesInDirectory(dir); err != nil {
		return false, err
	} else if ok {
		return result, nil
	}
	for current, currentInfo := dir, dirInfo; ; {
		parent := filepath.Dir(current)
		if parent == current {
			return false, nil
		}
		parentInfo, err := os.Lstat(parent)
		if err != nil {
			if errors.Is(err, os.ErrPermission) {
				return false, nil
			}
			return false, fmt.Errorf("inspect %s: %w", parent, err)
		}
		if !sameDevice(currentInfo, parentInfo) {
			return false, nil
		}
		if alt, ok := toggleNameCase(filepath.Base(current)); ok {
			altPath := filepath.Join(parent, alt)
			altInfo, err := os.Lstat(altPath)
			if err == nil {
				// Directories cannot be hard-linked on POSIX filesystems,
				// and Lstat does not follow symlinks.
				return os.SameFile(currentInfo, altInfo), nil
			}
			if errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) {
				return false, nil
			}
			return false, fmt.Errorf("inspect %s: %w", altPath, err)
		}
		current, currentInfo = parent, parentInfo
	}
}

func probeEntriesInDirectory(dir string) (caseInsensitive bool, known bool, err error) {
	f, err := os.Open(dir)
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			return false, false, nil
		}
		return false, false, fmt.Errorf("inspect %s: %w", dir, err)
	}
	defer f.Close()
	for {
		names, readErr := f.Readdirnames(64)
		for _, name := range names {
			alt, ok := toggleNameCase(name)
			if !ok {
				continue
			}
			origPath := filepath.Join(dir, name)
			origInfo, err := os.Lstat(origPath)
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					continue
				}
				return false, false, fmt.Errorf("inspect %s: %w", origPath, err)
			}
			altPath := filepath.Join(dir, alt)
			altInfo, err := os.Lstat(altPath)
			if errors.Is(err, os.ErrNotExist) {
				return false, true, nil
			}
			if err != nil {
				return false, false, fmt.Errorf("inspect %s: %w", altPath, err)
			}
			if !os.SameFile(origInfo, altInfo) {
				return false, true, nil
			}
			if origInfo.IsDir() || linkCount(origInfo) == 1 {
				return true, true, nil
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return false, false, nil
			}
			return false, false, fmt.Errorf("inspect %s: %w", dir, readErr)
		}
	}
}

func toggleNameCase(name string) (string, bool) {
	buf := []byte(name)
	changed := false
	for i, b := range buf {
		if b >= 'a' && b <= 'z' {
			buf[i] = b - ('a' - 'A')
			changed = true
		} else if b >= 'A' && b <= 'Z' {
			buf[i] = b + ('a' - 'A')
			changed = true
		}
	}
	if !changed {
		return "", false
	}
	return string(buf), true
}

func sameDevice(a, b os.FileInfo) bool {
	sa, okA := a.Sys().(*syscall.Stat_t)
	sb, okB := b.Sys().(*syscall.Stat_t)
	return okA && okB && sa.Dev == sb.Dev
}

func linkCount(info os.FileInfo) uint64 {
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		return uint64(stat.Nlink)
	}
	return 0
}
