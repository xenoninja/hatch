package hatch

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDarwinStoredDirectoryIdentity(t *testing.T) {
	for _, mode := range []string{"volume UUID", "different volume UUID", "old numeric device", "different numeric device"} {
		t.Run(mode, func(t *testing.T) {
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			run(t, home, true, nil, "new", "example")
			source := filepath.Join(home, "experiments", "2026-09-14-example")
			live, err := readDirectoryIdentity(source, false)
			if err != nil {
				t.Fatal(err)
			}
			db := openRawDB(t, home)
			var device, inode string
			if err := db.QueryRow(`SELECT device,inode FROM projects WHERE name='example'`).Scan(&device, &inode); err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(device, volumeUUIDPrefix) || len(device) != len(volumeUUIDPrefix)+32 || inode != live.inode {
				t.Fatalf("expected volume UUID and inode %s, got %q and %q", live.inode, device, inode)
			}
			wantSuccess := true
			switch mode {
			case "different volume UUID":
				device = volumeUUIDPrefix + "00000000000000000000000000000001"
				wantSuccess = false
			case "old numeric device":
				device = live.device
			case "different numeric device":
				device = "0"
				wantSuccess = false
			}
			if _, err := db.Exec(`UPDATE projects SET device=? WHERE name='example'`, device); err != nil {
				t.Fatal(err)
			}
			trash := filepath.Join(home, "trash")
			out := run(t, home, wantSuccess, []string{"HATCH_TEST_TRASH_TARGET=" + trash}, "remove", "example", "--force")
			if wantSuccess {
				contains(t, out, `Removed "example"`)
				absent(t, source)
				return
			}
			contains(t, out, "does not match recorded identity")
			if _, err := os.Stat(source); err != nil {
				t.Fatal(err)
			}
			absent(t, trash)
		})
	}
}
