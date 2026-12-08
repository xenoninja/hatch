package hatch

import (
	"bufio"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/mattn/go-isatty"
)

var trashDirectory = nativeTrash

var terminalInput = func() bool { return isatty.IsTerminal(os.Stdin.Fd()) }

func confirmRemoval(p project, missing, force bool) (bool, error) {
	if missing {
		fmt.Printf("Files are missing at %s; record-only removal of %q.\n", p.Location, p.Name)
	} else {
		fmt.Printf("Move %s to trash and end tracking of %q.\n", p.Location, p.Name)
	}
	if force {
		return true, nil
	}
	if !terminalInput() {
		return false, fmt.Errorf("noninteractive removal requires --force (confirmation only)")
	}
	fmt.Print("Continue? [y/N] ")
	answer, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil {
		return false, fmt.Errorf("confirmation not received: %w", err)
	}
	answer = strings.ToLower(strings.TrimSpace(answer))
	return answer == "y" || answer == "yes", nil
}

// Deleting the record and its intent is atomic, including record-only removal.
func (s *store) completeRemoval(name, source string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.Exec(`DELETE FROM projects WHERE name=? AND location=? AND status IN ('active','completed','abandoned')`, name, source)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return fmt.Errorf("removal registry identity changed for %q; pending evidence preserved", name)
	}
	if _, err := tx.Exec(`DELETE FROM pending_removal WHERE singleton=1`); err != nil {
		return err
	}
	interrupt("during-removal-registry")
	return tx.Commit()
}

func (s *store) reconcileRemoval() error {
	var name, source, target, trashInfo string
	var expected directoryID
	var inFlight bool
	err := s.db.QueryRow(`SELECT name,source,target,device,inode,in_flight,trash_info FROM pending_removal WHERE singleton=1`).Scan(&name, &source, &target, &expected.device, &expected.inode, &inFlight, &trashInfo)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	actual, sourceErr := directoryIdentity(source)
	if !inFlight && target == "" && sourceErr == nil && actual == expected {
		_, err := s.db.Exec(`DELETE FROM pending_removal WHERE singleton=1`)
		return err
	}
	if target != "" && errors.Is(sourceErr, os.ErrNotExist) {
		trashed, err := directoryIdentity(target)
		if err == nil && trashed == expected {
			if receiptErr := syncTrashInfo(target, trashInfo); receiptErr != nil {
				return fmt.Errorf("%s: %w", uncertainRemoval(name, source, target, trashInfo), receiptErr)
			}
			if err := syncTrashParents(source, target); err != nil {
				return err
			}
			return s.completeRemoval(name, source)
		}
	}
	return errors.New(uncertainRemoval(name, source, target, trashInfo))
}

type removalSnapshot struct {
	project  project
	sequence int64
	missing  bool
	identity directoryID
	registry directoryID
}

func (s *store) inspectRemoval(name string) (removalSnapshot, error) {
	var snap removalSnapshot
	err := s.db.QueryRow(`SELECT sequence,name,created_date,status,location FROM projects WHERE name=?`, name).
		Scan(&snap.sequence, &snap.project.Name, &snap.project.Date, &snap.project.Status, &snap.project.Location)
	if errors.Is(err, sql.ErrNoRows) {
		return snap, fmt.Errorf("unknown experimental project %q", name)
	}
	if err != nil {
		return snap, err
	}
	if err := guardUnpromoted(snap.project); err != nil {
		return snap, err
	}
	if err := s.guardIndependentLocation(snap.project.Location, name); err != nil {
		return snap, err
	}
	identity, err := directoryIdentity(snap.project.Location)
	missing := errors.Is(err, os.ErrNotExist)
	if err != nil && !missing {
		return snap, err
	}
	snap.missing = missing
	snap.identity = identity
	return snap, nil
}

// Inspect the project under the registry lock, then close both database and
// advisory lock before awaiting interactive confirmation.
func prepareRemoval(root, experiments, name string) (removalSnapshot, error) {
	s, err := openStore(root, experiments, false)
	if err != nil {
		return removalSnapshot{}, err
	}
	if s == nil {
		return removalSnapshot{}, fmt.Errorf("unknown experimental project %q", name)
	}
	defer s.close()
	if err := s.reconcile(); err != nil {
		return removalSnapshot{}, err
	}
	snapshot, err := s.inspectRemoval(name)
	if err != nil {
		return removalSnapshot{}, err
	}
	snapshot.registry, err = fileIdentity(filepath.Join(root, "hatch.db"))
	if err != nil {
		return removalSnapshot{}, err
	}
	return snapshot, nil
}

func (s *store) revalidateRemoval(snapshot removalSnapshot) error {
	var current removalSnapshot
	err := s.db.QueryRow(`SELECT sequence,name,created_date,status,location FROM projects WHERE name=?`, snapshot.project.Name).
		Scan(&current.sequence, &current.project.Name, &current.project.Date, &current.project.Status, &current.project.Location)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("removal target %q changed while awaiting confirmation: project is no longer tracked; confirmation rejected", snapshot.project.Name)
	}
	if err != nil {
		return err
	}
	if current.sequence != snapshot.sequence {
		return fmt.Errorf("removal target %q changed while awaiting confirmation: project was replaced; confirmation rejected", snapshot.project.Name)
	}
	if err := guardUnpromoted(current.project); err != nil {
		return fmt.Errorf("removal target %q changed while awaiting confirmation: %w", snapshot.project.Name, err)
	}
	if current.project.Location != snapshot.project.Location || current.project.Date != snapshot.project.Date {
		return fmt.Errorf("removal target %q changed while awaiting confirmation: project location changed; confirmation rejected", snapshot.project.Name)
	}
	if current.project.Status != snapshot.project.Status {
		return fmt.Errorf("removal target %q changed while awaiting confirmation: status changed from %s to %s; confirmation rejected", snapshot.project.Name, snapshot.project.Status, current.project.Status)
	}
	if snapshot.missing {
		if _, err := os.Lstat(snapshot.project.Location); !errors.Is(err, os.ErrNotExist) {
			if err != nil {
				return fmt.Errorf("removal path changed while awaiting confirmation: %s: %w", snapshot.project.Location, err)
			}
			return fmt.Errorf("removal path changed while awaiting confirmation: %s", snapshot.project.Location)
		}
	} else {
		actual, err := directoryIdentity(snapshot.project.Location)
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("removal path changed while awaiting confirmation (files are now missing): %s", snapshot.project.Location)
		}
		if err != nil {
			return fmt.Errorf("removal path changed while awaiting confirmation: %s: %w", snapshot.project.Location, err)
		}
		if actual != snapshot.identity {
			return fmt.Errorf("removal path changed while awaiting confirmation (directory identity changed): %s", snapshot.project.Location)
		}
	}
	if err := s.guardIndependentLocation(current.project.Location, current.project.Name); err != nil {
		return err
	}
	return nil
}

func commitInteractiveRemoval(root, experiments string, snapshot removalSnapshot) error {
	s, err := openStore(root, experiments, false)
	if err != nil {
		return err
	}
	if s == nil {
		return fmt.Errorf("removal target %q changed while awaiting confirmation: registry is no longer present; confirmation rejected", snapshot.project.Name)
	}
	defer s.close()
	registry, err := fileIdentity(filepath.Join(root, "hatch.db"))
	if err != nil {
		return err
	}
	if registry != snapshot.registry {
		return fmt.Errorf("removal target %q changed while awaiting confirmation: registry changed; confirmation rejected", snapshot.project.Name)
	}
	if err := s.reconcile(); err != nil {
		return err
	}
	if err := s.revalidateRemoval(snapshot); err != nil {
		return err
	}
	return s.executeRemoval(snapshot)
}

func removeProject(root, experiments, name string, force bool) error {
	if force {
		s, err := openStore(root, experiments, false)
		if err != nil {
			return err
		}
		if s == nil {
			return fmt.Errorf("unknown experimental project %q", name)
		}
		defer s.close()
		if err := s.reconcile(); err != nil {
			return err
		}
		target, err := s.inspectRemoval(name)
		if err != nil {
			return err
		}
		if _, err := confirmRemoval(target.project, target.missing, true); err != nil {
			return err
		}
		return s.executeRemoval(target)
	}
	snapshot, err := prepareRemoval(root, experiments, name)
	if err != nil {
		return err
	}
	consent, err := confirmRemoval(snapshot.project, snapshot.missing, false)
	if err != nil {
		return err
	}
	if !consent {
		fmt.Println("Removal declined; tracking and files unchanged.")
		return nil
	}
	return commitInteractiveRemoval(root, experiments, snapshot)
}

func (s *store) executeRemoval(target removalSnapshot) error {
	p := target.project
	name := p.Name
	if target.missing {
		if _, err := os.Lstat(p.Location); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("removal path changed: %s", p.Location)
		}
		if err := s.completeRemoval(name, p.Location); err != nil {
			return err
		}
	} else {
		actual, err := directoryIdentity(p.Location)
		if err != nil || actual != target.identity {
			return fmt.Errorf("removal path changed: %s", p.Location)
		}
		if _, err := s.db.Exec(`INSERT INTO pending_removal(singleton,name,source,device,inode) VALUES(1,?,?,?,?)`, name, p.Location, target.identity.device, target.identity.inode); err != nil {
			return err
		}
		interrupt("before-trash")
		// The native helper can outlive a killed Hatch process. Until it returns,
		// even an unchanged source cannot prove that the effect will not happen.
		if _, err := s.db.Exec(`UPDATE pending_removal SET in_flight=1 WHERE singleton=1`); err != nil {
			return err
		}
		interrupt("trash-in-flight")
		trashedTarget, err := trashDirectory(p.Location, func(target, info string) error {
			_, err := s.db.Exec(`UPDATE pending_removal SET target=?,trash_info=? WHERE singleton=1`, target, info)
			return err
		})
		if err != nil {
			if _, dbErr := s.db.Exec(`UPDATE pending_removal SET in_flight=0 WHERE singleton=1`); dbErr != nil {
				return fmt.Errorf("trash failed: %w; could not record helper completion: %v; pending evidence retained", err, dbErr)
			}
			if recoveryErr := s.reconcileRemoval(); recoveryErr != nil {
				return fmt.Errorf("trash failed: %w; %v", err, recoveryErr)
			}
			return fmt.Errorf("trash failed; tracking retained: %w", err)
		}
		interrupt("after-trash")
		if _, err := s.db.Exec(`UPDATE pending_removal SET target=? WHERE singleton=1`, trashedTarget); err != nil {
			return err
		}
		interrupt("after-trash-receipt")
		if err := s.reconcileRemoval(); err != nil {
			return err
		}
		fmt.Printf("Trashed to: %s\n", trashedTarget)
	}
	interrupt("after-removal-registry")
	fmt.Printf("Removed %q.\n", name)
	return nil
}
