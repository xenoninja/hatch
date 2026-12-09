package hatch

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"
)

type interactiveRemoval struct {
	t      *testing.T
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	mu     sync.Mutex
	output bytes.Buffer
	notify chan struct{}
	done   chan struct{}
	err    error
}

func startInteractiveRemoval(t *testing.T, home string, controls []string, args ...string) *interactiveRemoval {
	t.Helper()
	cmd := command(home, append([]string{"HATCH_TEST_TERMINAL=1"}, controls...), args...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	pr, pw, err := os.Pipe()
	if err != nil {
		stdin.Close()
		t.Fatal(err)
	}
	cmd.Stdout = pw
	cmd.Stderr = pw
	if err := cmd.Start(); err != nil {
		stdin.Close()
		pr.Close()
		pw.Close()
		t.Fatal(err)
	}
	pw.Close()
	r := &interactiveRemoval{
		t:      t,
		cmd:    cmd,
		stdin:  stdin,
		notify: make(chan struct{}, 1),
		done:   make(chan struct{}),
	}
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		defer pr.Close()
		buf := make([]byte, 4096)
		for {
			n, err := pr.Read(buf)
			if n > 0 {
				r.mu.Lock()
				r.output.Write(buf[:n])
				r.mu.Unlock()
				select {
				case r.notify <- struct{}{}:
				default:
				}
			}
			if err != nil {
				return
			}
		}
	}()
	go func() {
		waitErr := cmd.Wait()
		<-readDone
		r.err = waitErr
		close(r.done)
	}()
	t.Cleanup(func() {
		_ = stdin.Close()
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		select {
		case <-r.done:
		case <-time.After(2 * time.Second):
		}
	})
	return r
}

func (r *interactiveRemoval) text() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.output.String()
}

func (r *interactiveRemoval) waitPrompt() string {
	r.t.Helper()
	timer := time.NewTimer(8 * time.Second)
	defer timer.Stop()
	for {
		out := r.text()
		if strings.Contains(out, "Continue? [y/N] ") {
			return out
		}
		select {
		case <-r.notify:
		case <-r.done:
			r.t.Fatalf("interactive remove exited before prompt: %q (%v)", r.text(), r.err)
		case <-timer.C:
			r.t.Fatalf("timed out waiting for confirmation prompt: %q", r.text())
		}
	}
}

func (r *interactiveRemoval) sendAndClose(input string) {
	r.t.Helper()
	if input != "" {
		if _, err := io.WriteString(r.stdin, input); err != nil {
			r.t.Fatal(err)
		}
	}
	if err := r.stdin.Close(); err != nil {
		r.t.Fatal(err)
	}
}

func (r *interactiveRemoval) waitDone() (string, error) {
	r.t.Helper()
	select {
	case <-r.done:
		return r.text(), r.err
	case <-time.After(8 * time.Second):
		r.t.Fatalf("interactive remove timed out after response: %q", r.text())
		return "", nil
	}
}

func (r *interactiveRemoval) respond(input string) (string, error) {
	r.t.Helper()
	r.sendAndClose(input)
	return r.waitDone()
}

func runWhileConfirming(t *testing.T, home string, success bool, controls []string, args ...string) string {
	t.Helper()
	cmd := command(home, controls, args...)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if (err == nil) != success {
			t.Fatalf("%v: output %s, error %v", args, out.String(), err)
		}
	case <-time.After(4 * time.Second):
		_ = cmd.Process.Kill()
		<-done
		t.Fatalf("command %v blocked while interactive removal awaited confirmation: %s", args, out.String())
	}
	return out.String()
}

func assertRegistryLockFree(t *testing.T, home string) {
	t.Helper()
	lockPath := filepath.Join(home, ".local", "share", "hatch", "mutation.lock")
	f, err := os.OpenFile(lockPath, os.O_RDWR, 0600)
	if err != nil {
		t.Fatalf("open mutation.lock: %v", err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("mutation.lock still held while awaiting confirmation: %v", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatalf("unlock mutation.lock: %v", err)
	}
}

func TestInteractiveRemoveReleasesLockWhilePrompting(t *testing.T) {
	for _, recordOnly := range []bool{false, true} {
		t.Run(fmt.Sprintf("recordOnly=%t", recordOnly), func(t *testing.T) {
			home := promotionRaceHome(t)
			run(t, home, true, nil, "new", "example")
			run(t, home, true, nil, "new", "other")
			source := filepath.Join(home, "experiments", "2026-09-14-example")
			if recordOnly {
				if err := os.Remove(source); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := os.WriteFile(filepath.Join(source, "keep.txt"), []byte("payload"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			trashTarget := filepath.Join(home, "trashed-example")
			r := startInteractiveRemoval(t, home, []string{"HATCH_TEST_TRASH_TARGET=" + trashTarget}, "remove", "example")
			prompt := r.waitPrompt()
			if recordOnly {
				contains(t, prompt, "record-only")
			}

			// Lock and storage must be released before prompting.
			assertRegistryLockFree(t, home)
			contains(t, runWhileConfirming(t, home, true, nil, "list"), "example", "other")
			contains(t, runWhileConfirming(t, home, true, nil, "info", "example"), "Status: active")
			runWhileConfirming(t, home, true, nil, "new", "third")
			runWhileConfirming(t, home, true, nil, "status", "other", "completed")
			promotedTarget := filepath.Join(home, "promoted-other")
			runWhileConfirming(t, home, true, nil, "promote", "other", promotedTarget)
			runWhileConfirming(t, home, true, []string{"HATCH_TEST_TRASH_TARGET=" + filepath.Join(home, "trashed-third")}, "remove", "third", "--force")

			out, err := r.respond("y\n")
			if err != nil {
				t.Fatalf("confirmed removal failed: %s (%v)", out, err)
			}
			contains(t, out, `Removed "example".`)
			run(t, home, false, nil, "info", "example")
			if recordOnly {
				absent(t, trashTarget)
			} else {
				absent(t, source)
				data, err := os.ReadFile(filepath.Join(trashTarget, "keep.txt"))
				if err != nil || string(data) != "payload" {
					t.Fatalf("trashed payload: %q %v", data, err)
				}
			}
			contains(t, run(t, home, true, nil, "info", "other"), "Status: promoted", "Location: "+promotedTarget)
			run(t, home, false, nil, "info", "third")
		})
	}
}

func TestInteractiveRemoveDeclineAndEOFWhileLockReleased(t *testing.T) {
	for _, tc := range []struct {
		name     string
		input    string
		wantOK   bool
		wantText string
	}{
		{"decline-no", "n\n", true, "Removal declined"},
		{"decline-empty-line", "\n", true, "Removal declined"},
		{"eof-empty", "", false, "confirmation not received"},
		{"eof-partial-yes", "yes", false, "confirmation not received"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := promotionRaceHome(t)
			run(t, home, true, nil, "new", "example")
			run(t, home, true, nil, "new", "other")
			source := filepath.Join(home, "experiments", "2026-09-14-example")
			trashTarget := filepath.Join(home, "trashed")

			r := startInteractiveRemoval(t, home, []string{"HATCH_TEST_TRASH_TARGET=" + trashTarget}, "remove", "example")
			r.waitPrompt()
			assertRegistryLockFree(t, home)
			runWhileConfirming(t, home, true, nil, "status", "other", "completed")

			out, err := r.respond(tc.input)
			if (err == nil) != tc.wantOK {
				t.Fatalf("response %q: ok=%t want=%t; out=%q err=%v", tc.input, err == nil, tc.wantOK, out, err)
			}
			contains(t, out, tc.wantText)
			contains(t, run(t, home, true, nil, "info", "example"), "Status: active")
			contains(t, run(t, home, true, nil, "info", "other"), "Status: completed")
			if _, err := os.Stat(source); err != nil {
				t.Fatalf("source missing after %s: %v", tc.name, err)
			}
			absent(t, trashTarget)
		})
	}
}

func TestInteractiveRemoveReacquiresLockBeforeActing(t *testing.T) {
	home := promotionRaceHome(t)
	run(t, home, true, nil, "new", "example")
	source := filepath.Join(home, "experiments", "2026-09-14-example")
	trashTarget := filepath.Join(home, "trashed")

	r := startInteractiveRemoval(t, home, []string{"HATCH_TEST_TRASH_TARGET=" + trashTarget}, "remove", "example")
	r.waitPrompt()

	// Acquire the registry lock exclusively while the prompt is waiting.
	lockPath := filepath.Join(home, ".local", "share", "hatch", "mutation.lock")
	lockFile, err := os.OpenFile(lockPath, os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer lockFile.Close()
	if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("mutation.lock was not released during prompt: %v", err)
	}

	// Confirm while the test holds mutation.lock: removal must wait for the lock
	// before trashing files or finishing.
	r.sendAndClose("y\n")
	select {
	case <-r.done:
		t.Fatalf("removal completed while mutation.lock was exclusively held: %q (%v)", r.text(), r.err)
	case <-time.After(150 * time.Millisecond):
	}
	if _, err := os.Stat(source); err != nil {
		t.Fatalf("source was modified while mutation.lock was held: %v", err)
	}
	absent(t, trashTarget)

	// Releasing the lock allows removal to finish cleanly.
	if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	out, err := r.waitDone()
	if err != nil {
		t.Fatalf("removal failed after lock release: %s (%v)", out, err)
	}
	contains(t, out, `Removed "example".`)
	absent(t, source)
	if _, err := os.Stat(trashTarget); err != nil {
		t.Fatalf("expected trashed directory: %v", err)
	}
}

func TestInteractiveRemoveRejectsStaleConsent(t *testing.T) {
	cases := []struct {
		name       string
		recordOnly bool
		wantErr    []string
		mutate     func(t *testing.T, home, source string)
		verify     func(t *testing.T, home, source string)
	}{
		{
			name:    "removed",
			wantErr: []string{"changed while awaiting confirmation", "no longer tracked"},
			mutate: func(t *testing.T, home, source string) {
				runWhileConfirming(t, home, true, []string{"HATCH_TEST_TRASH_TARGET=" + filepath.Join(home, "other-trash")}, "remove", "example", "--force")
			},
			verify: func(t *testing.T, home, source string) {
				run(t, home, false, nil, "info", "example")
				absent(t, source)
			},
		},
		{
			name:    "replaced-same-path",
			wantErr: []string{"changed while awaiting confirmation", "replaced"},
			mutate: func(t *testing.T, home, source string) {
				if err := os.WriteFile(filepath.Join(source, "sentinel.txt"), []byte("v1"), 0600); err != nil {
					t.Fatal(err)
				}
				runWhileConfirming(t, home, true, []string{"HATCH_TEST_TRASH_TARGET=" + filepath.Join(home, "v1-trash")}, "remove", "example", "--force")
				// Same date creates a new project with the same name at the exact same path.
				runWhileConfirming(t, home, true, nil, "new", "example")
				if err := os.WriteFile(filepath.Join(source, "sentinel.txt"), []byte("v2"), 0600); err != nil {
					t.Fatal(err)
				}
			},
			verify: func(t *testing.T, home, source string) {
				contains(t, run(t, home, true, nil, "info", "example"), "Status: active", "Location: "+source)
				data, err := os.ReadFile(filepath.Join(source, "sentinel.txt"))
				if err != nil || string(data) != "v2" {
					t.Fatalf("replacement project damaged: %q %v", data, err)
				}
			},
		},
		{
			name:       "replaced-same-path-record-only",
			recordOnly: true,
			wantErr:    []string{"changed while awaiting confirmation", "replaced"},
			mutate: func(t *testing.T, home, source string) {
				runWhileConfirming(t, home, true, nil, "remove", "example", "--force")
				// Recreate at the exact same path on the same date, then delete files again so
				// path, date, status, and missing state all match — only sequence differs.
				runWhileConfirming(t, home, true, nil, "new", "example")
				if err := os.Remove(source); err != nil {
					t.Fatal(err)
				}
			},
			verify: func(t *testing.T, home, source string) {
				contains(t, run(t, home, true, nil, "info", "example"), "Status: active", "Location: "+source)
			},
		},
		{
			name:    "status-changed",
			wantErr: []string{"changed while awaiting confirmation", "status changed", "active", "completed"},
			mutate: func(t *testing.T, home, source string) {
				runWhileConfirming(t, home, true, nil, "status", "example", "completed")
			},
			verify: func(t *testing.T, home, source string) {
				contains(t, run(t, home, true, nil, "info", "example"), "Status: completed")
				if _, err := os.Stat(source); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name:       "status-changed-record-only",
			recordOnly: true,
			wantErr:    []string{"changed while awaiting confirmation", "status changed", "active", "abandoned"},
			mutate: func(t *testing.T, home, source string) {
				runWhileConfirming(t, home, true, nil, "status", "example", "abandoned")
			},
			verify: func(t *testing.T, home, source string) {
				contains(t, run(t, home, true, nil, "info", "example"), "Status: abandoned")
			},
		},
		{
			name:    "promoted",
			wantErr: []string{"changed while awaiting confirmation", "promoted", "terminal"},
			mutate: func(t *testing.T, home, source string) {
				runWhileConfirming(t, home, true, nil, "promote", "example", filepath.Join(home, "promoted"))
			},
			verify: func(t *testing.T, home, source string) {
				promoted := filepath.Join(home, "promoted")
				contains(t, run(t, home, true, nil, "info", "example"), "Status: promoted", "Location: "+promoted)
				if _, err := os.Stat(promoted); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name:    "present-became-missing",
			wantErr: []string{"removal path changed", "missing"},
			mutate: func(t *testing.T, home, source string) {
				if err := os.Remove(source); err != nil {
					t.Fatal(err)
				}
			},
			verify: func(t *testing.T, home, source string) {
				// Must not silently convert a trash confirmation into record-only removal.
				contains(t, run(t, home, true, nil, "info", "example"), "Status: active")
			},
		},
		{
			name:       "missing-became-present",
			recordOnly: true,
			wantErr:    []string{"removal path changed"},
			mutate: func(t *testing.T, home, source string) {
				if err := os.Mkdir(source, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(source, "restored.txt"), []byte("keep"), 0600); err != nil {
					t.Fatal(err)
				}
			},
			verify: func(t *testing.T, home, source string) {
				contains(t, run(t, home, true, nil, "info", "example"), "Status: active")
				data, err := os.ReadFile(filepath.Join(source, "restored.txt"))
				if err != nil || string(data) != "keep" {
					t.Fatalf("restored files damaged: %q %v", data, err)
				}
			},
		},
		{
			name:       "missing-became-dangling-symlink",
			recordOnly: true,
			wantErr:    []string{"removal path changed"},
			mutate: func(t *testing.T, home, source string) {
				if err := os.Symlink(filepath.Join(home, "nonexistent"), source); err != nil {
					t.Fatal(err)
				}
			},
			verify: func(t *testing.T, home, source string) {
				contains(t, run(t, home, true, nil, "info", "example"), "Status: active")
				if _, err := os.Lstat(source); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name:    "directory-replaced",
			wantErr: []string{"removal path changed", "directory identity"},
			mutate: func(t *testing.T, home, source string) {
				if err := os.Rename(source, source+"-saved"); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(source, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(source, "fresh.txt"), []byte("new-dir"), 0600); err != nil {
					t.Fatal(err)
				}
			},
			verify: func(t *testing.T, home, source string) {
				contains(t, run(t, home, true, nil, "info", "example"), "Status: active")
				data, err := os.ReadFile(filepath.Join(source, "fresh.txt"))
				if err != nil || string(data) != "new-dir" {
					t.Fatalf("replacement directory damaged: %q %v", data, err)
				}
			},
		},
		{
			name:    "directory-replaced-by-symlink",
			wantErr: []string{"removal path changed", "not a directory"},
			mutate: func(t *testing.T, home, source string) {
				if err := os.Rename(source, source+"-saved"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(source+"-saved", source); err != nil {
					t.Fatal(err)
				}
			},
			verify: func(t *testing.T, home, source string) {
				contains(t, run(t, home, true, nil, "info", "example"), "Status: active")
				if _, err := os.Stat(source + "-saved"); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name:    "overlapping-tracked-location",
			wantErr: []string{"overlaps", "inner"},
			mutate: func(t *testing.T, home, source string) {
				runWhileConfirming(t, home, true, nil, "new", "inner")
				root := filepath.Join(home, "independent")
				if err := os.Mkdir(root, 0700); err != nil {
					t.Fatal(err)
				}
				runWhileConfirming(t, home, true, nil, "promote", "inner", filepath.Join(root, "graduated"))
				nested := filepath.Join(source, "nested")
				if err := os.Rename(root, nested); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(nested, root); err != nil {
					t.Fatal(err)
				}
			},
			verify: func(t *testing.T, home, source string) {
				contains(t, run(t, home, true, nil, "info", "example"), "Status: active")
				contains(t, run(t, home, true, nil, "info", "inner"), "Status: promoted")
				if _, err := os.Stat(filepath.Join(source, "nested", "graduated")); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name:       "registry-replaced",
			recordOnly: true,
			wantErr:    []string{"changed while awaiting confirmation", "registry"},
			mutate: func(t *testing.T, home, source string) {
				db := filepath.Join(home, ".local", "share", "hatch", "hatch.db")
				// Keep the old file allocated so the recreated DB gets a distinct inode.
				if err := os.Rename(db, db+".old"); err != nil {
					t.Fatal(err)
				}
				runWhileConfirming(t, home, true, nil, "new", "example")
				if err := os.Remove(source); err != nil {
					t.Fatal(err)
				}
			},
			verify: func(t *testing.T, home, source string) {
				contains(t, run(t, home, true, nil, "info", "example"), "Status: active")
			},
		},
		{
			name:    "registry-removed",
			wantErr: []string{"changed while awaiting confirmation", "registry"},
			mutate: func(t *testing.T, home, source string) {
				db := filepath.Join(home, ".local", "share", "hatch", "hatch.db")
				if err := os.Remove(db); err != nil {
					t.Fatal(err)
				}
			},
			verify: func(t *testing.T, home, source string) {
				absent(t, filepath.Join(home, ".local", "share", "hatch", "hatch.db"))
				if _, err := os.Stat(source); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name:    "interrupted-uncertain-recovery",
			wantErr: []string{"uncertain", "manual investigation"},
			mutate: func(t *testing.T, home, source string) {
				runWhileConfirming(t, home, false, []string{"HATCH_TEST_INTERRUPT=after-directory"}, "new", "other")
			},
			verify: func(t *testing.T, home, source string) {
				if _, err := os.Stat(source); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name:    "interrupted-recoverable-promotion-same-project",
			wantErr: []string{"changed while awaiting confirmation", "promoted", "terminal"},
			mutate: func(t *testing.T, home, source string) {
				runWhileConfirming(t, home, false, []string{"HATCH_TEST_INTERRUPT=after-promotion-move"}, "promote", "example", filepath.Join(home, "promoted"))
			},
			verify: func(t *testing.T, home, source string) {
				promoted := filepath.Join(home, "promoted")
				contains(t, run(t, home, true, nil, "info", "example"), "Status: promoted", "Location: "+promoted)
				if _, err := os.Stat(promoted); err != nil {
					t.Fatal(err)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := promotionRaceHome(t)
			run(t, home, true, nil, "new", "example")
			source := filepath.Join(home, "experiments", "2026-09-14-example")
			if tc.recordOnly {
				if err := os.Remove(source); err != nil {
					t.Fatal(err)
				}
			}
			trashTarget := filepath.Join(home, "interactive-trash")
			r := startInteractiveRemoval(t, home, []string{"HATCH_TEST_TRASH_TARGET=" + trashTarget}, "remove", "example")
			r.waitPrompt()
			tc.mutate(t, home, source)

			out, err := r.respond("y\n")
			if err == nil {
				t.Fatalf("stale consent unexpectedly succeeded: %s", out)
			}
			contains(t, out, tc.wantErr...)
			absent(t, trashTarget)
			tc.verify(t, home, source)
		})
	}
}

func TestInteractiveRemoveReconcilesUnrelatedRecoveryAndSameRegistry(t *testing.T) {
	t.Run("recovers-unrelated-interrupted-creation", func(t *testing.T) {
		home := promotionRaceHome(t)
		run(t, home, true, nil, "new", "example")
		source := filepath.Join(home, "experiments", "2026-09-14-example")
		trashTarget := filepath.Join(home, "trashed")

		r := startInteractiveRemoval(t, home, []string{"HATCH_TEST_TRASH_TARGET=" + trashTarget}, "remove", "example")
		r.waitPrompt()
		runWhileConfirming(t, home, false, []string{"HATCH_TEST_INTERRUPT=before-registry"}, "new", "other")

		out, err := r.respond("y\n")
		if err != nil {
			t.Fatalf("interactive removal failed after unrelated recovery: %s (%v)", out, err)
		}
		contains(t, out, `Removed "example".`)
		absent(t, source)
		if _, err := os.Stat(trashTarget); err != nil {
			t.Fatal(err)
		}
		run(t, home, false, nil, "info", "example")
		contains(t, run(t, home, true, nil, "info", "other"), "Status: active")
	})

	t.Run("reopens-same-registry-after-config-change", func(t *testing.T) {
		home := promotionRaceHome(t)
		run(t, home, true, nil, "new", "example")
		source := filepath.Join(home, "experiments", "2026-09-14-example")
		trashTarget := filepath.Join(home, "trashed")

		r := startInteractiveRemoval(t, home, []string{"HATCH_TEST_TRASH_TARGET=" + trashTarget}, "remove", "example")
		r.waitPrompt()
		writeConfig(t, filepath.Join(home, ".config"), "invalid = [")

		out, err := r.respond("y\n")
		if err != nil {
			t.Fatalf("interactive removal failed after config change: %s (%v)", out, err)
		}
		contains(t, out, `Removed "example".`)
		absent(t, source)
		if _, err := os.Stat(trashTarget); err != nil {
			t.Fatal(err)
		}
	})
}

func TestInteractiveRemoveCompetingPrompts(t *testing.T) {
	home := promotionRaceHome(t)
	run(t, home, true, nil, "new", "example")
	source := filepath.Join(home, "experiments", "2026-09-14-example")
	if err := os.WriteFile(filepath.Join(source, "keep.txt"), []byte("one-winner"), 0600); err != nil {
		t.Fatal(err)
	}
	targets := []string{filepath.Join(home, "trashed-a"), filepath.Join(home, "trashed-b")}

	// Both prompts must appear without blocking each other.
	r1 := startInteractiveRemoval(t, home, []string{"HATCH_TEST_TRASH_TARGET=" + targets[0]}, "remove", "example")
	r1.waitPrompt()
	r2 := startInteractiveRemoval(t, home, []string{"HATCH_TEST_TRASH_TARGET=" + targets[1]}, "remove", "example")
	r2.waitPrompt()

	type result struct {
		out string
		err error
	}
	results := make([]result, 2)
	start := make(chan struct{})
	var ready, done sync.WaitGroup
	ready.Add(2)
	done.Add(2)
	for i, r := range []*interactiveRemoval{r1, r2} {
		go func(i int, r *interactiveRemoval) {
			defer done.Done()
			ready.Done()
			<-start
			results[i].out, results[i].err = r.respond("y\n")
		}(i, r)
	}
	ready.Wait()
	close(start)
	done.Wait()

	winner := -1
	for i, res := range results {
		if res.err == nil {
			if winner != -1 {
				t.Fatalf("multiple competing interactive removals succeeded: %+v", results)
			}
			winner = i
		}
	}
	if winner == -1 {
		t.Fatalf("no competing interactive removal succeeded: %+v", results)
	}
	loser := 1 - winner
	contains(t, results[loser].out, "changed while awaiting confirmation", "no longer tracked")
	absent(t, source, targets[loser])
	data, err := os.ReadFile(filepath.Join(targets[winner], "keep.txt"))
	if err != nil || string(data) != "one-winner" {
		t.Fatalf("winning trash payload: %q %v", data, err)
	}
	contains(t, run(t, home, true, nil, "list"), "No experimental projects")
}

func TestInteractiveRemoveRealTerminalReleasesLock(t *testing.T) {
	home := promotionRaceHome(t)
	run(t, home, true, nil, "new", "example")
	source := filepath.Join(home, "experiments", "2026-09-14-example")
	trashTarget := filepath.Join(home, "trashed")

	// Exercise the real TTY check (no HATCH_TEST_TERMINAL override).
	cmd := command(home, []string{"HATCH_TEST_TRASH_TARGET=" + trashTarget}, "remove", "example")
	ptmx, err := pty.Start(cmd)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = ptmx.Close()
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
	})

	var mu sync.Mutex
	var output bytes.Buffer
	notify := make(chan struct{}, 1)
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := ptmx.Read(buf)
			if n > 0 {
				mu.Lock()
				output.Write(buf[:n])
				mu.Unlock()
				select {
				case notify <- struct{}{}:
				default:
				}
			}
			if err != nil {
				return
			}
		}
	}()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	timer := time.NewTimer(8 * time.Second)
	defer timer.Stop()
	for {
		mu.Lock()
		text := output.String()
		mu.Unlock()
		if strings.Contains(text, "Continue? [y/N] ") {
			break
		}
		select {
		case <-notify:
		case err := <-done:
			t.Fatalf("TTY remove exited before prompt: %q (%v)", text, err)
		case <-timer.C:
			t.Fatalf("timed out waiting for TTY prompt: %q", text)
		}
	}

	assertRegistryLockFree(t, home)
	runWhileConfirming(t, home, true, nil, "new", "other")

	if _, err := io.WriteString(ptmx, "yes\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			mu.Lock()
			text := output.String()
			mu.Unlock()
			t.Fatalf("TTY remove failed: %q (%v)", text, err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("TTY remove timed out after confirmation")
	}
	absent(t, source)
	if _, err := os.Stat(trashTarget); err != nil {
		t.Fatal(err)
	}
	contains(t, run(t, home, true, nil, "info", "other"), "Status: active")
}
