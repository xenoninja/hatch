package hatch

import (
	"os"
	"path/filepath"
	"testing"
)

func TestUnknownStoredStatusPreventsMutation(t *testing.T) {
	for _, action := range []string{"promote", "remove", "status"} {
		t.Run(action, func(t *testing.T) {
			home := resolvedTempDir(t)
			run(t, home, true, nil, "new", "example")
			execRawSQLite(t, testDBPath(home), `UPDATE projects SET status='unexpected' WHERE name='example'`)
			before := run(t, home, true, nil, "info", "example")
			target := filepath.Join(home, "destination")
			arg := map[string]string{"promote": target, "remove": "--force", "status": "active"}[action]
			out := run(t, home, false, []string{"HATCH_TEST_TRASH_TARGET=" + target}, action, "example", arg)
			contains(t, out, "invalid stored status", "unexpected")
			absent(t, target)
			if got := run(t, home, true, nil, "info", "example"); got != before {
				t.Fatalf("project changed: %s", got)
			}
		})
	}
}

func TestPromotedStatusIsTerminal(t *testing.T) {
	home := t.TempDir()
	run(t, home, true, nil, "new", "graduated")
	source := filepath.Join(home, "experiments", "2026-09-14-graduated")
	if err := os.WriteFile(filepath.Join(source, "keep"), []byte("project contents"), 0600); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(home, "destination")
	run(t, home, true, nil, "promote", "graduated", destination)
	want := run(t, home, true, nil, "info", "graduated")
	for _, status := range []string{"active", "completed", "abandoned", "promoted"} {
		contains(t, run(t, home, false, nil, "status", "graduated", status), "promot")
		if got := run(t, home, true, nil, "info", "graduated"); got != want {
			t.Fatalf("changed promoted record: %s", got)
		}
		data, err := os.ReadFile(filepath.Join(destination, "keep"))
		if err != nil || string(data) != "project contents" {
			t.Fatalf("changed project files: %q %v", data, err)
		}
	}
}
