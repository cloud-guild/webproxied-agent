package rootfs

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestGlob(t *testing.T) {
	root := t.TempDir()
	for _, p := range []string{"etc/b.conf", "etc/a.conf", "etc/c.txt"} {
		if err := os.MkdirAll(filepath.Join(root, "etc"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, p), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	if got, err := Glob(root, "/etc/*.conf"); err != nil || !slices.Equal(got, []string{"/etc/a.conf", "/etc/b.conf"}) {
		t.Fatalf("got %v %v", got, err)
	}
	if got, err := Glob(root, "/none/*"); err != nil || len(got) != 0 {
		t.Fatalf("got %v %v", got, err)
	}
	if _, err := Glob(root, "/etc/["); err == nil {
		t.Fatal("壊れたパターンがエラーにならない")
	}
	if got, err := Glob("/", "/etc/host*"); err != nil || !slices.Contains(got, "/etc/hosts") {
		t.Fatalf("got %v %v", got, err)
	}
}
