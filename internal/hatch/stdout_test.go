package hatch

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// runUnwritableStdout executes the CLI binary with stdout bound to a read-only
// descriptor (returning EBADF on write across macOS and Linux) and asserts
// exit status 1 with an error on stderr.
func runUnwritableStdout(t *testing.T, home string, controls []string, stdin string, args ...string) string {
	t.Helper()
	ro, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()

	cmd := command(home, controls, args...)
	cmd.Stdout = ro
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	err = cmd.Run()
	exit, ok := err.(*exec.ExitError)
	if !ok || exit.ExitCode() != 1 {
		t.Fatalf("%v with unwritable stdout: expected exit 1, got %v (stderr: %q)", args, err, stderr.String())
	}
	if !strings.Contains(stderr.String(), "hatch:") {
		t.Fatalf("%v with unwritable stdout: expected hatch diagnostic on stderr, got %q", args, stderr.String())
	}
	return stderr.String()
}

func TestStdoutWriteFailuresReadOnlyCommands(t *testing.T) {
	home := resolvedTempDir(t)
	for _, args := range [][]string{
		{"help"},
		{"--help"},
		{"-h"},
		{"info", "--help"},
		{"new", "-h"},
		{"version"},
		{"--version"},
		{"shell-init", "bash"},
		{"shell-init", "zsh"},
		{"shell-init", "fish"},
		{"shell-init", "--help"},
		{"cd", "--help"},
		{"list"},
	} {
		t.Run(strings.Join(args, "_"), func(t *testing.T) {
			runUnwritableStdout(t, home, nil, "", args...)
		})
	}
	entries, err := os.ReadDir(home)
	if err != nil || len(entries) != 0 {
		t.Fatalf("read-only commands initialized home: %v %v", entries, err)
	}
}

func TestStdoutWriteFailuresInspectAndMutate(t *testing.T) {
	home := resolvedTempDir(t)

	// new commits before printing; stdout failure exits nonzero while preserving the committed project.
	runUnwritableStdout(t, home, nil, "", "new", "alpha")
	location := filepath.Join(home, "experiments", "2026-09-14-alpha")
	contains(t, run(t, home, true, nil, "info", "alpha"), "Status: active", "Location: "+location+"\n")
	if info, err := os.Stat(location); err != nil || !info.IsDir() {
		t.Fatalf("committed project directory missing: %v", err)
	}

	// Non-empty list, info, and path propagate stdout write failures.
	for _, args := range [][]string{{"list"}, {"info", "alpha"}, {"path", "alpha"}} {
		runUnwritableStdout(t, home, nil, "", args...)
	}

	// status commits before printing; stdout failure exits nonzero while preserving the new status.
	runUnwritableStdout(t, home, nil, "", "status", "alpha", "completed")
	contains(t, run(t, home, true, nil, "info", "alpha"), "Status: completed", "Location: "+location+"\n")

	// Interactive and forced remove write confirmation/summary before mutating:
	// stdout failure aborts before trashing or untracking.
	trashTarget := filepath.Join(home, "trashed-alpha")
	runUnwritableStdout(t, home, []string{"HATCH_TEST_TERMINAL=1", "HATCH_TEST_TRASH_TARGET=" + trashTarget}, "yes\n", "remove", "alpha")
	contains(t, run(t, home, true, nil, "info", "alpha"), "Status: completed", "Location: "+location+"\n")
	absent(t, trashTarget)
	if info, err := os.Stat(location); err != nil || !info.IsDir() {
		t.Fatalf("interactive remove mutated files on stdout failure: %v", err)
	}

	runUnwritableStdout(t, home, []string{"HATCH_TEST_TRASH_TARGET=" + trashTarget}, "", "remove", "alpha", "--force")
	contains(t, run(t, home, true, nil, "info", "alpha"), "Status: completed", "Location: "+location+"\n")
	absent(t, trashTarget)
	if info, err := os.Stat(location); err != nil || !info.IsDir() {
		t.Fatalf("forced remove mutated files on stdout failure: %v", err)
	}

	// Record-only interactive removal also aborts on stdout failure before untracking.
	run(t, home, true, nil, "new", "missing-one")
	missingLocation := filepath.Join(home, "experiments", "2026-09-14-missing-one")
	if err := os.Remove(missingLocation); err != nil {
		t.Fatal(err)
	}
	runUnwritableStdout(t, home, []string{"HATCH_TEST_TERMINAL=1"}, "yes\n", "remove", "missing-one")
	contains(t, run(t, home, true, nil, "info", "missing-one"), "Status: active")

	// promote commits before printing; stdout failure exits nonzero while preserving the committed move.
	promotedTarget := filepath.Join(home, "promoted-alpha")
	runUnwritableStdout(t, home, nil, "", "promote", "alpha", promotedTarget)
	contains(t, run(t, home, true, nil, "info", "alpha"), "Status: promoted", "Location: "+promotedTarget+"\n")
	absent(t, location)
	if info, err := os.Stat(promotedTarget); err != nil || !info.IsDir() {
		t.Fatalf("committed promotion target missing: %v", err)
	}
}

func TestRemovePostCommitAndDeclineStdoutFailures(t *testing.T) {
	// Exercise stdout write failures that happen after initial output succeeds:
	// (1) on "Trashed to:", (2) on "Removed", (3) on "Continue? [y/N] ", and (4) on "Removal declined".
	for _, point := range []string{"trashed-line", "removed-line", "prompt-line", "declined-line"} {
		t.Run(point, func(t *testing.T) {
			home := resolvedTempDir(t)
			root := filepath.Join(home, "data")
			experiments := filepath.Join(home, "experiments")
			s, err := openStore(root, experiments, true)
			if err != nil {
				t.Fatal(err)
			}
			p, err := s.create("example", "2026-09-14")
			s.close()
			if err != nil {
				t.Fatal(err)
			}
			checkInfo := func(name string) (project, error) {
				st, err := openStore(root, experiments, false)
				if err != nil {
					t.Fatal(err)
				}
				if st == nil {
					t.Fatal("registry disappeared")
				}
				defer st.close()
				return st.info(name)
			}

			origStdout := os.Stdout
			origStdin := os.Stdin
			origTrash := trashDirectory
			origInterrupt := interrupt
			origTerminal := terminalInput
			t.Cleanup(func() {
				os.Stdout = origStdout
				os.Stdin = origStdin
				trashDirectory = origTrash
				interrupt = origInterrupt
				terminalInput = origTerminal
			})

			writable, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer writable.Close()
			unwritable, err := os.Open(os.DevNull)
			if err != nil {
				t.Fatal(err)
			}
			defer unwritable.Close()

			os.Stdout = writable
			target := filepath.Join(home, "trashed")
			switch point {
			case "trashed-line":
				trashDirectory = func(source string, _ recordTrashPlan) (string, error) {
					if err := renameExclusive(source, target); err != nil {
						return "", err
					}
					os.Stdout = unwritable
					return target, nil
				}
				if err := removeProject(root, experiments, "example", true, false); err == nil {
					t.Fatal("expected stdout write error on Trashed to line")
				}
				// Committed removal must remain intact.
				if _, err := checkInfo("example"); err == nil {
					t.Fatal("expected project to remain untracked after committed removal")
				}
				absent(t, p.Location)
				if info, err := os.Stat(target); err != nil || !info.IsDir() {
					t.Fatalf("expected trashed directory at %s: %v", target, err)
				}
			case "removed-line":
				trashDirectory = func(source string, _ recordTrashPlan) (string, error) {
					return target, renameExclusive(source, target)
				}
				interrupt = func(p string) {
					if p == "after-removal-registry" {
						os.Stdout = unwritable
					}
				}
				if err := removeProject(root, experiments, "example", true, false); err == nil {
					t.Fatal("expected stdout write error on Removed line")
				}
				if _, err := checkInfo("example"); err == nil {
					t.Fatal("expected project to remain untracked after committed removal")
				}
				absent(t, p.Location)
				if info, err := os.Stat(target); err != nil || !info.IsDir() {
					t.Fatalf("expected trashed directory at %s: %v", target, err)
				}
			case "prompt-line":
				r, w, err := os.Pipe()
				if err != nil {
					t.Fatal(err)
				}
				defer r.Close()
				if _, err := w.WriteString("yes\n"); err != nil {
					t.Fatal(err)
				}
				w.Close()
				os.Stdin = r
				terminalInput = func() bool {
					os.Stdout = unwritable
					return true
				}
				// Prompt write fails before reading stdin; project stays intact.
				if err := removeProject(root, experiments, "example", false, false); err == nil {
					t.Fatal("expected stdout write error on confirmation prompt")
				}
				if _, err := checkInfo("example"); err != nil {
					t.Fatalf("expected project to remain tracked: %v", err)
				}
			case "declined-line":
				outR, outW, err := os.Pipe()
				if err != nil {
					t.Fatal(err)
				}
				defer outR.Close()
				defer outW.Close()
				inR, inW, err := os.Pipe()
				if err != nil {
					t.Fatal(err)
				}
				defer inR.Close()
				defer inW.Close()
				os.Stdout = outW
				os.Stdin = inR
				terminalInput = func() bool { return true }
				go func() {
					buf := make([]byte, 4096)
					var seen strings.Builder
					for !strings.Contains(seen.String(), "Continue? [y/N] ") {
						n, err := outR.Read(buf)
						if n > 0 {
							seen.Write(buf[:n])
						}
						if err != nil {
							break
						}
					}
					outR.Close()
					inW.WriteString("n\n")
					inW.Close()
				}()
				if err := removeProject(root, experiments, "example", false, false); err == nil {
					t.Fatal("expected stdout write error on declined line")
				}
				if _, err := checkInfo("example"); err != nil {
					t.Fatalf("expected project to remain tracked after decline: %v", err)
				}
			}
		})
	}
}
