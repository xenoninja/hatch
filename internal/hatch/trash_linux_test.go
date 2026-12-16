package hatch

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLinuxTrashResolvesXDGParentAfterSymlink(t *testing.T) {
	home := resolvedTempDir(t)
	real := filepath.Join(home, "real")
	if err := os.MkdirAll(filepath.Join(real, "nested"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real/nested", filepath.Join(home, "alias")); err != nil {
		t.Fatal(err)
	}
	env := []string{"XDG_DATA_HOME=" + home + "/alias/../data"}
	run(t, home, true, env, "new", "example")
	target := trashPath(t, run(t, home, true, env, "remove", "example", "--force"))
	if filepath.Dir(target) != filepath.Join(real, "data", "Trash", "files") {
		t.Fatalf("unexpected trash location: %s", target)
	}
	absent(t, filepath.Join(home, "data"))
}

func TestLinuxTrashMetadataAndNameReuse(t *testing.T) {
	home := filepath.Join(t.TempDir(), "home with % space")
	run(t, home, true, nil, "new", "example")
	source := filepath.Join(home, "experiments", "2026-09-14-example")
	if err := os.WriteFile(filepath.Join(source, "keep.txt"), []byte("precious contents"), 0600); err != nil {
		t.Fatal(err)
	}
	out := run(t, home, true, nil, "remove", "example", "--force")
	target := trashPath(t, out)
	data, err := os.ReadFile(filepath.Join(target, "keep.txt"))
	if err != nil || string(data) != "precious contents" {
		t.Fatalf("payload: %q %v", data, err)
	}
	info := filepath.Join(home, ".local", "share", "Trash", "info", filepath.Base(target)+".trashinfo")
	data, err = os.ReadFile(info)
	if err != nil {
		t.Fatal(err)
	}
	contains(t, string(data), "[Trash Info]\nPath=", "/home%20with%20%25%20space/experiments/2026-09-14-example\n", "DeletionDate=2026-09-14T18:30:00\n")
	absent(t, source)
	run(t, home, false, nil, "info", "example")
	run(t, home, true, nil, "new", "example")
	second := trashPath(t, run(t, home, true, nil, "remove", "example", "--force"))
	if second == target {
		t.Fatal("reused existing trash entry")
	}
	data, err = os.ReadFile(filepath.Join(target, "keep.txt"))
	if err != nil || string(data) != "precious contents" {
		t.Fatalf("original trash changed: %q %v", data, err)
	}
}
