package hatch

import (
	"bufio"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/mattn/go-isatty"
)

var trashDirectory = nativeTrash

var terminalInput = func() bool { return isatty.IsTerminal(os.Stdin.Fd()) }

func confirmRemoval(p project, missing, force, trustingLegacy bool) (bool, error) {
	if missing {
		if _, err := fmt.Fprintf(os.Stdout, "Files are missing at %s; record-only removal of %q.\n", p.Location, p.Name); err != nil {
			return false, err
		}
	} else if trustingLegacy {
		if _, err := fmt.Fprintf(os.Stdout, "Move %s to trash and end tracking of %q (legacy record: trusting current directory without stored identity).\n", p.Location, p.Name); err != nil {
			return false, err
		}
	} else {
		if _, err := fmt.Fprintf(os.Stdout, "Move %s to trash and end tracking of %q.\n", p.Location, p.Name); err != nil {
			return false, err
		}
	}
	if force {
		return true, nil
	}
	if !terminalInput() {
		return false, fmt.Errorf("noninteractive removal requires --force (confirmation only)")
	}
	if _, err := fmt.Fprint(os.Stdout, "Continue? [y/N] "); err != nil {
		return false, err
	}
	answer, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil {
		return false, fmt.Errorf("confirmation not received: %w", err)
	}
	answer = strings.ToLower(strings.TrimSpace(answer))
	return answer == "y" || answer == "yes", nil
}

// Deleting the record and its intent is atomic, including record-only removal.
func (s *store) completeRemoval(name, source string, expected directoryID) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.Exec(
		`DELETE FROM projects WHERE name=? AND location=? AND status IN ('active','completed','abandoned') AND ((device=? AND inode=?) OR (device IS NULL AND inode IS NULL))`,
		name, source, expected.device, expected.inode,
	)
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

func (s *store) completeRecordOnlyRemoval(name, source string, recorded *directoryID) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var result sql.Result
	if recorded != nil {
		result, err = tx.Exec(
			`DELETE FROM projects WHERE name=? AND location=? AND status IN ('active','completed','abandoned') AND device=? AND inode=?`,
			name, source, recorded.device, recorded.inode,
		)
	} else {
		result, err = tx.Exec(
			`DELETE FROM projects WHERE name=? AND location=? AND status IN ('active','completed','abandoned') AND device IS NULL AND inode IS NULL`,
			name, source,
		)
	}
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
	matches, err := s.pendingProjectMatches(name, source, expected)
	if err != nil {
		return err
	}
	if !matches {
		return errors.New(uncertainRemoval(name, source, target, trashInfo))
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
			return s.completeRemoval(name, source, expected)
		}
	}
	return errors.New(uncertainRemoval(name, source, target, trashInfo))
}

func (s *store) remove(name string, force, trustLegacy bool) error {
	p, err := s.info(name)
	if err != nil {
		return err
	}
	if err := guardUnpromoted(p); err != nil {
		return err
	}
	if err := s.guardIndependentLocation(p.Location, name); err != nil {
		return err
	}
	recorded, hasRecorded, err := p.recordedIdentity()
	if err != nil {
		return err
	}
	actual, err := directoryIdentity(p.Location)
	missing := errors.Is(err, os.ErrNotExist)
	if err != nil && !missing {
		return err
	}
	if hasRecorded {
		if !missing && actual != recorded {
			return fmt.Errorf("removal refused: directory at %s does not match recorded identity for %q (possible replacement directory); files and tracking unchanged", p.Location, p.Name)
		}
		if trustLegacy {
			return fmt.Errorf("project %q already has a recorded directory identity; --trust-legacy-directory applies only to legacy records", p.Name)
		}
	} else if !missing && !trustLegacy {
		return fmt.Errorf("removal refused: project %q is a legacy record without stored directory identity; inspect %s and re-run with --trust-legacy-directory to trust it for this removal", p.Name, p.Location)
	}
	identity := actual
	if hasRecorded {
		identity = recorded
	}
	consent, err := confirmRemoval(p, missing, force, !hasRecorded && !missing && trustLegacy)
	if err != nil {
		return err
	}
	if !consent {
		_, err := fmt.Fprintln(os.Stdout, "Removal declined; tracking and files unchanged.")
		return err
	}
	if missing {
		if _, err := os.Lstat(p.Location); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("removal path changed: %s; files and tracking unchanged", p.Location)
		}
		var recordedPtr *directoryID
		if hasRecorded {
			recordedPtr = &recorded
		}
		if err := s.completeRecordOnlyRemoval(name, p.Location, recordedPtr); err != nil {
			return err
		}
	} else {
		rechecked, err := directoryIdentity(p.Location)
		if err != nil {
			return fmt.Errorf("removal path changed: %s; files and tracking unchanged", p.Location)
		}
		if rechecked != identity {
			return fmt.Errorf("removal path changed (possible replacement directory): %s; files and tracking unchanged", p.Location)
		}
		if _, err := s.db.Exec(`INSERT INTO pending_removal(singleton,name,source,device,inode) VALUES(1,?,?,?,?)`, name, p.Location, identity.device, identity.inode); err != nil {
			return err
		}
		interrupt("before-trash")
		// The native helper can outlive a killed Hatch process. Until it returns,
		// even an unchanged source cannot prove that the effect will not happen.
		if _, err := s.db.Exec(`UPDATE pending_removal SET in_flight=1 WHERE singleton=1`); err != nil {
			return err
		}
		interrupt("trash-in-flight")
		target, err := trashDirectory(p.Location, func(target, info string) error {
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
		if _, err := s.db.Exec(`UPDATE pending_removal SET target=? WHERE singleton=1`, target); err != nil {
			return err
		}
		interrupt("after-trash-receipt")
		if err := s.reconcileRemoval(); err != nil {
			return err
		}
		if _, err := fmt.Fprintf(os.Stdout, "Trashed to: %s\n", target); err != nil {
			return err
		}
	}
	interrupt("after-removal-registry")
	_, err = fmt.Fprintf(os.Stdout, "Removed %q.\n", name)
	return err
}
