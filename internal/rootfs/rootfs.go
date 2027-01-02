package rootfs

import (
	"path/filepath"
	"sort"
)

func Glob(root, pattern string) ([]string, error) {
	matches, err := filepath.Glob(filepath.Join(root, filepath.FromSlash(pattern)))
	if err != nil {
		return nil, err
	}

	var paths []string
	for _, m := range matches {
		if rel, err := filepath.Rel(root, m); err == nil {
			paths = append(paths, "/"+filepath.ToSlash(rel))
		}
	}
	sort.Strings(paths)

	return paths, nil
}
