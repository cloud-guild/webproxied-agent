package sshd

import (
	"os"
	"path/filepath"
	"testing"
)

func FuzzCollect(f *testing.F) {
	for _, s := range []string{"", "Match all\nPermitRootLogin no\n", "Include \"", "PermitRootLogin=yes\n", "Include /etc/ssh/*\n", "Include [\n", "="} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		root := t.TempDir()
		os.MkdirAll(filepath.Join(root, "etc/ssh"), 0o755)
		os.WriteFile(filepath.Join(root, ConfigPath), data, 0o644)
		Collect(root, true)
	})
}
