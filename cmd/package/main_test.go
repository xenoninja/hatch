package main

import (
	"archive/zip"
	"bytes"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestArchiveContentsAndTimestamp(t *testing.T) {
	t.Chdir("../..")

	dir := t.TempDir()
	fakeBinary := filepath.Join(dir, "hatch")
	wantBinary := []byte("fake-hatch-binary\n")
	if err := os.WriteFile(fakeBinary, wantBinary, 0755); err != nil {
		t.Fatal(err)
	}
	wantReadme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	wantReference, err := os.ReadFile(filepath.Join("docs", "reference.md"))
	if err != nil {
		t.Fatal(err)
	}

	first := filepath.Join(dir, "first.zip")
	second := filepath.Join(dir, "second.zip")
	if err := archive(first, fakeBinary); err != nil {
		t.Fatal(err)
	}
	if err := archive(second, fakeBinary); err != nil {
		t.Fatal(err)
	}

	firstBytes, err := os.ReadFile(first)
	if err != nil {
		t.Fatal(err)
	}
	secondBytes, err := os.ReadFile(second)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(firstBytes, secondBytes) {
		t.Fatal("archive output is not deterministic")
	}

	r, err := zip.OpenReader(first)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	want := []struct {
		name string
		mode os.FileMode
		data []byte
	}{
		{"hatch", 0755, wantBinary},
		{"README.md", 0644, wantReadme},
		{"docs/reference.md", 0644, wantReference},
	}
	if len(r.File) != len(want) {
		t.Fatalf("entry count: got %d, want %d", len(r.File), len(want))
	}
	wantTime := time.Date(1980, time.January, 1, 0, 0, 0, 0, time.UTC)
	for i, w := range want {
		f := r.File[i]
		if f.Name != w.name {
			t.Fatalf("entry %d name: got %q, want %q", i, f.Name, w.name)
		}
		if f.Method != zip.Store {
			t.Fatalf("entry %q method: got %d, want %d", f.Name, f.Method, zip.Store)
		}
		if f.Mode().Perm() != w.mode {
			t.Fatalf("entry %q mode: got %#o, want %#o", f.Name, f.Mode().Perm(), w.mode)
		}
		if !f.Modified.Equal(wantTime) {
			t.Fatalf("entry %q modified: got %s, want %s", f.Name, f.Modified.UTC(), wantTime)
		}
		// Ensure MS-DOS calendar fields encode a valid date (1980-01-01 00:00:00).
		year := 1980 + int(f.ModifiedDate>>9)
		month := int((f.ModifiedDate >> 5) & 0x0f)
		day := int(f.ModifiedDate & 0x1f)
		if year != 1980 || month != 1 || day != 1 || f.ModifiedTime != 0 {
			t.Fatalf("entry %q MS-DOS timestamp: date=%04d-%02d-%02d (0x%04x) time=0x%04x", f.Name, year, month, day, f.ModifiedDate, f.ModifiedTime)
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		gotData, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(gotData, w.data) {
			t.Fatalf("entry %q contents mismatch", f.Name)
		}
	}
}
