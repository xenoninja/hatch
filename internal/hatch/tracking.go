package hatch

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

const maxSymlinkResolutions = 255

type filenameSemantics struct {
	caseInsensitive          bool
	normalizationInsensitive bool
}

var conservativeFilenameSemantics = filenameSemantics{
	caseInsensitive:          true,
	normalizationInsensitive: true,
}

var dirFilenameSemantics = directoryFilenameSemantics

type resolvedPath struct {
	path         string
	existing     string
	existingInfo os.FileInfo
	missing      []string
}

// inspectPath resolves path to its final target split into the deepest existing
// ancestor and any missing trailing components.
func inspectPath(path string) (resolvedPath, error) {
	paths, err := inspectReservedPaths(path)
	if err != nil {
		return resolvedPath{}, err
	}
	return paths[len(paths)-1], nil
}

// resolveReservedPaths returns the string form of all reserved paths for path.
func resolveReservedPaths(path string) ([]string, error) {
	reserved, err := inspectReservedPaths(path)
	if err != nil {
		return nil, err
	}
	paths := make([]string, len(reserved))
	for i, rp := range reserved {
		paths[i] = rp.path
	}
	return paths, nil
}

// Resolve existing ancestors and symlink targets conservatively, even when a
// symlink target or trailing path component does not exist. Meaningful
// recorded/intermediate paths and final targets are both kept reserved, each
// split into its deepest existing ancestor and remaining tail so containment
// checks can compare aliased parents by identity and missing components by
// volume filename semantics. Errors on cycles, inaccessible components, or
// non-directory prefixes are preserved.
func inspectReservedPaths(path string) ([]resolvedPath, error) {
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
	root := string(filepath.Separator)
	rootInfo, err := os.Lstat(root)
	if err != nil {
		return nil, err
	}
	var reserved []resolvedPath
	existing := root
	existingInfo := rootInfo
	existingIsDir := rootInfo.IsDir()
	var missing []string
	linksWalked := 0
	queue := splitPathComponents(path)
	for len(queue) > 0 {
		comp := queue[0]
		queue = queue[1:]
		if comp == "." {
			if len(missing) == 0 && !existingIsDir {
				return nil, &os.PathError{Op: "lstat", Path: existing + string(filepath.Separator) + comp, Err: syscall.ENOTDIR}
			}
			continue
		}
		if comp == ".." {
			if len(missing) == 0 {
				if !existingIsDir {
					return nil, &os.PathError{Op: "lstat", Path: existing + string(filepath.Separator) + comp, Err: syscall.ENOTDIR}
				}
				parent := filepath.Dir(existing)
				if parent != existing {
					info, err := os.Lstat(parent)
					if err != nil {
						return nil, err
					}
					existing = parent
					existingInfo = info
					existingIsDir = info.IsDir()
				}
			} else {
				missing = missing[:len(missing)-1]
			}
			continue
		}
		if len(missing) > 0 {
			missing = append(missing, comp)
			continue
		}
		if !existingIsDir {
			return nil, &os.PathError{Op: "lstat", Path: existing + string(filepath.Separator) + comp, Err: syscall.ENOTDIR}
		}
		next := filepath.Join(existing, comp)
		info, err := os.Lstat(next)
		if errors.Is(err, os.ErrNotExist) {
			missing = append(missing, comp)
			continue
		}
		if err != nil {
			return nil, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			if !containsParentRef(queue) {
				aliasTail := make([]string, 0, 1+len(queue))
				aliasTail = append(aliasTail, comp)
				for _, q := range queue {
					if q != "." {
						aliasTail = append(aliasTail, q)
					}
				}
				reserved = appendUniqueResolvedPath(reserved, resolvedPath{
					path:         joinResolvedPath(existing, aliasTail),
					existing:     existing,
					existingInfo: existingInfo,
					missing:      aliasTail,
				})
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
				existing = root
				existingInfo = rootInfo
				existingIsDir = rootInfo.IsDir()
			}
			queue = append(targetComps, queue...)
			continue
		}
		existing = next
		existingInfo = info
		existingIsDir = info.IsDir()
	}
	finalMissing := append([]string(nil), missing...)
	reserved = appendUniqueResolvedPath(reserved, resolvedPath{
		path:         joinResolvedPath(existing, finalMissing),
		existing:     existing,
		existingInfo: existingInfo,
		missing:      finalMissing,
	})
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

func joinResolvedPath(existing string, missing []string) string {
	path := existing
	for _, comp := range missing {
		path = filepath.Join(path, comp)
	}
	return path
}

func appendUniqueResolvedPath(paths []resolvedPath, candidate resolvedPath) []resolvedPath {
	for _, existing := range paths {
		if existing.path == candidate.path && existing.existing == candidate.existing && slices.Equal(existing.missing, candidate.missing) {
			return paths
		}
	}
	return append(paths, candidate)
}

// Tracked locations must remain independent: moving or trashing one project
// must never move another project's files. Missing locations remain reserved.
// Call under the registry lock, before recording intent or changing files.
func (s *store) guardIndependentLocation(location, exceptName string) error {
	projects, err := s.list()
	if err != nil {
		return err
	}
	resolved, err := inspectReservedPaths(location)
	if err != nil {
		return fmt.Errorf("inspect project location %s: %w", location, err)
	}
	for _, p := range projects {
		if p.Name == exceptName {
			continue
		}
		other, err := inspectReservedPaths(p.Location)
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

func pathsOverlap(a, b []resolvedPath) (bool, error) {
	for _, left := range a {
		for _, right := range b {
			overlap, err := pathWithin(left, right)
			if err != nil {
				return false, err
			}
			if overlap {
				return true, nil
			}
			overlap, err = pathWithin(right, left)
			if err != nil {
				return false, err
			}
			if overlap {
				return true, nil
			}
		}
	}
	return false, nil
}

// pathWithin reports whether a is equal to or inside b, accounting for symlink,
// case, and normalization-aliased existing parents as well as volume filename
// semantics for missing path components.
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
		if !componentsMatch(got, want, conservativeFilenameSemantics) {
			return false, nil
		}
	}
	if exact {
		return true, nil
	}
	sem, err := dirFilenameSemantics(a.existing)
	if err != nil {
		return false, err
	}
	for i, want := range b.missing {
		if !componentsMatch(a.missing[i], want, sem) {
			return false, nil
		}
	}
	return true, nil
}

func componentsMatch(a, b string, sem filenameSemantics) bool {
	if a == b {
		return true
	}
	if !sem.caseInsensitive && !sem.normalizationInsensitive {
		return false
	}
	if !utf8.ValidString(a) || !utf8.ValidString(b) {
		if !sem.caseInsensitive {
			return false
		}
		return equalFoldASCII(a, b)
	}
	if sem.normalizationInsensitive {
		a = norm.NFD.String(a)
		b = norm.NFD.String(b)
		if a == b {
			return true
		}
	}
	if sem.caseInsensitive {
		// Unicode Standard D145 canonical caseless matching when
		// normalization-insensitive: NFD(toCasefold(NFD(x))). Full case
		// folding covers multi-character mappings such as ß <-> ss.
		folder := cases.Fold()
		a = folder.String(a)
		b = folder.String(b)
		if sem.normalizationInsensitive {
			a = norm.NFD.String(a)
			b = norm.NFD.String(b)
		}
		return a == b
	}
	return false
}

func equalFoldASCII(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range len(a) {
		ca, cb := a[i], b[i]
		if ca >= 'A' && ca <= 'Z' {
			ca += 'a' - 'A'
		}
		if cb >= 'A' && cb <= 'Z' {
			cb += 'a' - 'A'
		}
		if ca != cb {
			return false
		}
	}
	return true
}

// probeDirectoryEquivalence performs a strictly read-only probe of existing
// entries on the same filesystem to infer whether transform(name) resolves to
// the same entry as name. It never creates, modifies, or deletes files.
func probeDirectoryEquivalence(dir string, transform func(string) (string, bool)) (equivalent bool, known bool, err error) {
	dirInfo, err := os.Lstat(dir)
	if err != nil {
		return false, false, fmt.Errorf("inspect %s: %w", dir, err)
	}
	if result, ok, err := probeEntriesEquivalence(dir, transform); err != nil {
		return false, false, err
	} else if ok {
		return result, true, nil
	}
	for current, currentInfo := dir, dirInfo; ; {
		parent := filepath.Dir(current)
		if parent == current {
			return false, false, nil
		}
		parentInfo, err := os.Lstat(parent)
		if err != nil {
			if errors.Is(err, os.ErrPermission) {
				return false, false, nil
			}
			return false, false, fmt.Errorf("inspect %s: %w", parent, err)
		}
		if !sameDevice(currentInfo, parentInfo) {
			return false, false, nil
		}
		if alt, ok := transform(filepath.Base(current)); ok {
			altPath := filepath.Join(parent, alt)
			altInfo, err := os.Lstat(altPath)
			if err == nil {
				// Directories cannot be hard-linked on POSIX filesystems,
				// and Lstat does not follow symlinks.
				return os.SameFile(currentInfo, altInfo), true, nil
			}
			if errors.Is(err, os.ErrNotExist) {
				return false, true, nil
			}
			if errors.Is(err, os.ErrPermission) {
				return false, false, nil
			}
			return false, false, fmt.Errorf("inspect %s: %w", altPath, err)
		}
		current, currentInfo = parent, parentInfo
	}
}

func probeEntriesEquivalence(dir string, transform func(string) (string, bool)) (equivalent bool, known bool, err error) {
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
			alt, ok := transform(name)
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

func toggleNameNormalization(name string) (string, bool) {
	if !utf8.ValidString(name) {
		return "", false
	}
	if nfd := norm.NFD.String(name); nfd != name {
		return nfd, true
	}
	if nfc := norm.NFC.String(name); nfc != name {
		return nfc, true
	}
	return "", false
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
