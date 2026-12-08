package hatch

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

const maxSymlinkResolutions = 255

// Tracked locations must remain independent: moving or trashing one project
// must never move another project's files. Missing locations remain reserved.
// Call under the registry lock, before recording intent or changing files.
func (s *store) guardIndependentLocation(location, exceptName string) error {
	projects, err := s.list()
	if err != nil {
		return err
	}
	resolved, err := resolveReservedPaths(location)
	if err != nil {
		return fmt.Errorf("inspect project location %s: %w", location, err)
	}
	for _, p := range projects {
		if p.Name == exceptName {
			continue
		}
		other, err := resolveReservedPaths(p.Location)
		if err != nil {
			return fmt.Errorf("inspect tracked experimental project %q at %s: %w", p.Name, p.Location, err)
		}
		overlap, err := pathsOverlap(resolved, other)
		if err != nil {
			return err
		}
		if overlap {
			return fmt.Errorf("location %s overlaps already tracked experimental project %q at %s", location, p.Name, p.Location)
		}
	}
	return nil
}

func pathsOverlap(a, b []string) (bool, error) {
	for _, left := range a {
		for _, right := range b {
			if within(left, right) || within(right, left) {
				return true, nil
			}
		}
	}
	// EvalSymlinks preserves case spelling on case-insensitive volumes.
	for _, left := range a {
		for _, right := range b {
			for _, pair := range [][2]string{{left, right}, {right, left}} {
				inside, err := withinByDirectoryIdentity(pair[0], pair[1])
				if err != nil {
					return false, err
				}
				if inside {
					return true, nil
				}
			}
		}
	}
	return false, nil
}

// Resolve existing ancestors and symlink targets conservatively, even when a
// symlink target or trailing path component does not exist. Meaningful
// recorded/intermediate paths and final targets are both kept reserved so
// neither the recorded slot nor its alias can overlap another project. Errors
// on cycles, inaccessible components, or non-directory prefixes are preserved.
func resolveReservedPaths(path string) ([]string, error) {
	if path == "" {
		return nil, os.ErrNotExist
	}
	if !filepath.IsAbs(path) {
		cwd, err := os.Getwd()
		if err != nil {
			return nil, err
		}
		path = cwd + string(filepath.Separator) + path
	}
	var reserved []string
	current := string(filepath.Separator)
	currentIsDir := true
	missingDepth := 0
	linksWalked := 0
	queue := splitPathComponents(path)
	for len(queue) > 0 {
		comp := queue[0]
		queue = queue[1:]
		if comp == "." {
			if missingDepth == 0 && !currentIsDir {
				return nil, &os.PathError{Op: "lstat", Path: current + string(filepath.Separator) + comp, Err: syscall.ENOTDIR}
			}
			continue
		}
		if comp == ".." {
			if missingDepth == 0 && !currentIsDir {
				return nil, &os.PathError{Op: "lstat", Path: current + string(filepath.Separator) + comp, Err: syscall.ENOTDIR}
			}
			current = filepath.Dir(current)
			if missingDepth > 0 {
				missingDepth--
			}
			currentIsDir = true
			continue
		}
		if missingDepth > 0 {
			current = filepath.Join(current, comp)
			missingDepth++
			continue
		}
		if !currentIsDir {
			return nil, &os.PathError{Op: "lstat", Path: current + string(filepath.Separator) + comp, Err: syscall.ENOTDIR}
		}
		next := filepath.Join(current, comp)
		info, err := os.Lstat(next)
		if errors.Is(err, os.ErrNotExist) {
			current = next
			missingDepth = 1
			continue
		}
		if err != nil {
			return nil, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			if !containsParentRef(queue) {
				reserved = appendUniquePath(reserved, joinPathComponents(next, queue))
			}
			linksWalked++
			if linksWalked > maxSymlinkResolutions {
				return nil, &os.PathError{Op: "evalsymlinks", Path: path, Err: syscall.ELOOP}
			}
			target, err := os.Readlink(next)
			if err != nil {
				return nil, err
			}
			targetComps := splitPathComponents(target)
			if filepath.IsAbs(target) {
				current = string(filepath.Separator)
				currentIsDir = true
			}
			queue = append(targetComps, queue...)
			continue
		}
		current = next
		currentIsDir = info.IsDir()
	}
	reserved = appendUniquePath(reserved, current)
	return reserved, nil
}

func splitPathComponents(path string) []string {
	var comps []string
	for _, comp := range strings.Split(path, string(filepath.Separator)) {
		if comp != "" {
			comps = append(comps, comp)
		}
	}
	if len(comps) > 0 && strings.HasSuffix(path, string(filepath.Separator)) {
		comps = append(comps, ".")
	}
	return comps
}

func containsParentRef(comps []string) bool {
	for _, comp := range comps {
		if comp == ".." {
			return true
		}
	}
	return false
}

func joinPathComponents(base string, rest []string) string {
	path := base
	for _, comp := range rest {
		if comp == "." {
			continue
		}
		path = filepath.Join(path, comp)
	}
	return path
}

func appendUniquePath(paths []string, candidate string) []string {
	for _, existing := range paths {
		if existing == candidate {
			return paths
		}
	}
	return append(paths, candidate)
}

func withinByDirectoryIdentity(path, directory string) (bool, error) {
	expected, err := os.Stat(directory)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("inspect %s: %w", directory, err)
	}
	for current := path; ; current = filepath.Dir(current) {
		actual, err := os.Stat(current)
		if err == nil && os.SameFile(expected, actual) {
			return true, nil
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, fmt.Errorf("inspect %s: %w", current, err)
		}
		if current == filepath.Dir(current) {
			return false, nil
		}
	}
}
