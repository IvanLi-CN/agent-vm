package observe

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// ImagePoolPath is the stable mountpoint label for the Incus image pool. On a
// provisioned host the path is a symlink into the pool's custom volume
// directory, so the label is part of the observability contract independently
// of which filesystem the probe can read.
const ImagePoolPath = "/var/lib/incus/images"

// Filesystems samples host filesystems separately from guest disk reservations.
// Failed reads retain an explicit health signal without invented capacity.
func Filesystems(paths ...string) []map[string]any {
	result := []map[string]any{}
	seen := map[string]bool{}
	for _, path := range paths {
		if path == "" || seen[path] {
			continue
		}
		seen[path] = true
		result = append(result, filesystemRow(path))
	}
	return result
}

// filesystemRow measures the filesystem behind path and always reports path as
// mountpoint, so a label pinned by the dashboard and the observability contract
// cannot disappear when the probe has to look at an ancestor.
func filesystemRow(path string) map[string]any {
	row := map[string]any{"mountpoint": path, "up": false}
	value, ok := filesystemStat(path)
	if !ok {
		return row
	}
	block := uint64(value.Bsize)
	if value.Blocks > math.MaxInt64/block {
		return row
	}
	row["up"] = true
	row["size_bytes"] = int64(value.Blocks * block)
	row["used_bytes"] = int64((value.Blocks - value.Bfree) * block)
	row["available_bytes"] = int64(uint64(value.Bavail) * block)
	return row
}

// filesystemStat returns a sane statfs sample for path. A root-only directory
// such as the Incus image pool still sits on a measurable filesystem: an
// ancestor the service account can read reports the same capacity, so that
// sample is used instead of degrading the row to down. A missing path stays
// failed, and a symlink whose target leaves the configured parent tree stays
// failed, so the row never invents capacity it could not observe.
func filesystemStat(path string) (unix.Statfs_t, bool) {
	if value, ok := saneStatfs(path); ok {
		return value, true
	}
	if !needsAncestorProbe(path) {
		return unix.Statfs_t{}, false
	}
	target, ok := resolveLinkTarget(path, filepath.Dir(path))
	if !ok {
		// The link target itself may sit behind a directory the account cannot
		// traverse (the Incus custom volume tree is 0700 root). The path's own
		// parent is then the last place the probe can read, and its filesystem
		// is the one the row is about.
		target = filepath.Dir(path)
	}
	for directory := filepath.Dir(target); ; directory = filepath.Dir(directory) {
		if info, err := os.Lstat(directory); err == nil && info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
			if value, ok := saneStatfs(directory); ok {
				return value, true
			}
		}
		parent := filepath.Dir(directory)
		if parent == directory {
			return unix.Statfs_t{}, false
		}
	}
}

// resolveLinkTarget follows a symlink chain without traversing the target, so a
// root-only destination does not hide the path's identity. The resolved path
// must stay inside root; a link that escapes the expected tree is refused
// rather than measured through an unrelated ancestor.
func resolveLinkTarget(path, root string) (string, bool) {
	target := path
	for hops := 0; hops < 16; hops++ {
		info, err := os.Lstat(target)
		if err != nil {
			return "", false
		}
		if info.Mode()&os.ModeSymlink == 0 {
			if !withinTree(target, root) {
				return "", false
			}
			return target, true
		}
		resolved, err := os.Readlink(target)
		if err != nil {
			return "", false
		}
		if !filepath.IsAbs(resolved) {
			resolved = filepath.Join(filepath.Dir(target), resolved)
		}
		target = filepath.Clean(resolved)
	}
	return "", false
}

func saneStatfs(path string) (unix.Statfs_t, bool) {
	var value unix.Statfs_t
	if err := unix.Statfs(path, &value); err != nil {
		return unix.Statfs_t{}, false
	}
	if value.Bsize <= 0 || value.Blocks == 0 || value.Bfree > value.Blocks || value.Bavail < 0 || uint64(value.Bavail) > value.Blocks {
		return unix.Statfs_t{}, false
	}
	return value, true
}

// needsAncestorProbe restricts the ancestor fallback to permission failures.
// A missing path is a genuine failed observation and must stay down.
func needsAncestorProbe(path string) bool {
	var value unix.Statfs_t
	err := unix.Statfs(path, &value)
	return errors.Is(err, unix.EACCES) || errors.Is(err, unix.EPERM)
}

func withinTree(path, root string) bool {
	cleanRoot := filepath.Clean(root)
	cleanPath := filepath.Clean(path)
	return cleanPath == cleanRoot || strings.HasPrefix(cleanPath, cleanRoot+string(filepath.Separator))
}
