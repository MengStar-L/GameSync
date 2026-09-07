package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const syncTransactionFilename = ".gamesync-sync-transaction.json"

type downloadTransactionEntry struct {
	Target       string        `json:"target"`
	Backup       string        `json:"backup,omitempty"`
	Before       *ManifestFile `json:"before,omitempty"`
	After        *ManifestFile `json:"after,omitempty"`
	ApplyPlanned bool          `json:"applyPlanned,omitempty"`
	Resolved     bool          `json:"resolved,omitempty"`
	Preserved    bool          `json:"preserved,omitempty"`
}

type downloadTransaction struct {
	Version   int                        `json:"version"`
	Committed bool                       `json:"committed"`
	Entries   []downloadTransactionEntry `json:"entries"`
}

type localDownloadRollback struct {
	root        string
	transaction downloadTransaction
	unlock      func()
}

func isInternalSyncPath(path string) bool {
	for _, segment := range strings.Split(strings.ReplaceAll(path, "\\", "/"), "/") {
		if strings.HasPrefix(strings.ToLower(segment), ".gamesync-") {
			return true
		}
	}
	return false
}

// RecoverInterruptedSaveChanges serializes recovery with downloads and ZIP restores.
// The bool tells incremental callers to discard cached file metadata after recovery.
func RecoverInterruptedSaveChanges(savePath string) (bool, error) {
	root, unlock, err := lockBackupRestorePath(savePath)
	if err != nil {
		return false, err
	}
	defer unlock()
	backupPending, err := pathExists(backupRestoreMarkerPath(root))
	if err != nil {
		return false, err
	}
	if err := recoverInterruptedBackupRestoreLocked(root); err != nil {
		return false, err
	}
	recovered, err := recoverInterruptedDownloadLocked(root)
	return backupPending || recovered, err
}

func newLocalDownloadRollback(savePath string) (*localDownloadRollback, error) {
	root, unlock, err := lockBackupRestorePath(savePath)
	if err != nil {
		return nil, err
	}
	r := &localDownloadRollback{root: root, unlock: unlock, transaction: downloadTransaction{Version: 1}}
	if _, err := recoverInterruptedDownloadLocked(root); err != nil {
		r.release()
		return nil, err
	}
	return r, nil
}

func (r *localDownloadRollback) release() {
	if r.unlock != nil {
		r.unlock()
		r.unlock = nil
	}
}

func (r *localDownloadRollback) markerPath() string {
	return filepath.Join(r.root, syncTransactionFilename)
}

func (r *localDownloadRollback) persist() error {
	payload, err := json.Marshal(r.transaction)
	if err != nil {
		return err
	}
	return writeSyncTransactionAtomic(r.markerPath(), payload)
}

func writeSyncTransactionAtomic(path string, payload []byte) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".gamesync-journal-*")
	if err != nil {
		return err
	}
	name := file.Name()
	defer os.Remove(name)
	defer file.Close()
	if _, err := file.Write(payload); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}

// Validate every journal path before performing any recovery mutation.
func transactionFilePath(root, relative string, internal bool) (string, error) {
	if relative == "" || strings.ContainsAny(relative, "\\:\x00") {
		return "", fmt.Errorf("unsafe sync transaction path: %q", relative)
	}
	for _, part := range strings.Split(relative, "/") {
		if part == "" || part == "." || part == ".." {
			return "", fmt.Errorf("unsafe sync transaction path: %q", relative)
		}
	}
	if internal != isInternalSyncPath(relative) || (internal && !strings.HasPrefix(filepath.Base(relative), ".gamesync-rollback-")) {
		return "", fmt.Errorf("invalid sync transaction path: %q", relative)
	}
	target, err := safeSaveFilePath(root, relative)
	if err != nil {
		return "", err
	}
	current := root
	for _, part := range strings.Split(relative, "/") {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		if err == nil && info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("sync transaction path contains a link: %s", current)
		}
	}
	return target, nil
}

func (r *localDownloadRollback) stage(targetPath string, expected *ManifestFile) error {
	relative, err := filepath.Rel(r.root, targetPath)
	if err != nil {
		return err
	}
	relative = filepath.ToSlash(relative)
	targetPath, err = transactionFilePath(r.root, relative, false)
	if err != nil {
		return err
	}
	for _, entry := range r.transaction.Entries {
		if entry.Target == relative {
			return nil
		}
	}
	if err := verifyLocalFileSnapshot(targetPath, expected); err != nil {
		return err
	}
	entry := downloadTransactionEntry{Target: relative, Before: cloneFile(expected)}
	if expected != nil {
		entry.Backup = filepath.ToSlash(filepath.Join(filepath.Dir(relative), ".gamesync-rollback-"+NewID()))
	}
	r.transaction.Entries = append(r.transaction.Entries, entry)
	// The original filename must be durable before the original is moved.
	if err := r.persist(); err != nil {
		r.transaction.Entries = r.transaction.Entries[:len(r.transaction.Entries)-1]
		return err
	}
	if entry.Backup != "" {
		backup, err := transactionFilePath(r.root, entry.Backup, true)
		if err != nil {
			return err
		}
		if err := os.Rename(targetPath, backup); err != nil {
			return err
		}
		return verifyLocalFileSnapshot(backup, expected)
	}
	return nil
}

func (r *localDownloadRollback) prepareApply(targetPath string, expected *ManifestFile) error {
	relative, err := filepath.Rel(r.root, targetPath)
	if err != nil {
		return err
	}
	for i := range r.transaction.Entries {
		entry := &r.transaction.Entries[i]
		if entry.Target == filepath.ToSlash(relative) {
			entry.ApplyPlanned = true
			entry.After = cloneFile(expected)
			return r.persist()
		}
	}
	return errors.New("download target was not staged")
}

func (r *localDownloadRollback) commit() error {
	if r == nil {
		return nil
	}
	defer r.release()
	var changed []error
	for i := range r.transaction.Entries {
		entry := &r.transaction.Entries[i]
		if err := verifyLocalFileSnapshot(filepath.Join(r.root, filepath.FromSlash(entry.Target)), entry.After); err != nil {
			changed = append(changed, err)
			entry.Preserved = true
		}
	}
	r.transaction.Committed = true
	if err := r.persist(); err != nil {
		return err
	}
	if len(changed) > 0 {
		// Keep both the current files and their originals when the game wrote again.
		return errors.Join(errors.Join(changed...), r.archive())
	}
	return r.cleanupCommitted()
}

func (r *localDownloadRollback) cleanupCommitted() error {
	for _, entry := range r.transaction.Entries {
		if entry.Preserved {
			return r.archive()
		}
	}
	for _, entry := range r.transaction.Entries {
		if entry.Backup != "" {
			if err := os.Remove(filepath.Join(r.root, filepath.FromSlash(entry.Backup))); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	return r.removeMarker()
}

func (r *localDownloadRollback) archive() error {
	return os.Rename(r.markerPath(), filepath.Join(r.root, ".gamesync-recovery-"+NewID()+".json"))
}

func (r *localDownloadRollback) removeMarker() error {
	if err := os.Remove(r.markerPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (r *localDownloadRollback) rollback() error {
	if r == nil {
		return nil
	}
	defer r.release()
	var preserved []error
	for i := len(r.transaction.Entries) - 1; i >= 0; i-- {
		entry := &r.transaction.Entries[i]
		if entry.Preserved {
			preserved = append(preserved, fmt.Errorf("%w: %s; original retained at %s", ErrLocalFileChanged, entry.Target, entry.Backup))
		}
		if entry.Resolved {
			continue
		}
		target := filepath.Join(r.root, filepath.FromSlash(entry.Target))
		backup := ""
		if entry.Backup != "" {
			backup = filepath.Join(r.root, filepath.FromSlash(entry.Backup))
		}
		backupExists := false
		if backup != "" {
			var err error
			backupExists, err = pathExists(backup)
			if err != nil {
				return err
			}
		}
		if !backupExists && verifyLocalFileSnapshot(target, entry.Before) == nil {
			// stage() had not moved the file, or a previous recovery restored it.
			entry.Resolved = true
		} else {
			targetExists, err := pathExists(target)
			if err != nil {
				return err
			}
			if targetExists && (!entry.ApplyPlanned || verifyLocalFileSnapshot(target, entry.After) != nil) {
				preserved = append(preserved, fmt.Errorf("%w: %s; original retained at %s", ErrLocalFileChanged, target, backup))
				entry.Preserved = true
				entry.Resolved = true
			} else {
				if entry.Before != nil && !backupExists {
					return fmt.Errorf("sync recovery original is missing: %s", backup)
				}
				if targetExists {
					if err := os.Remove(target); err != nil {
						return err
					}
				}
				if backupExists {
					if err := os.Rename(backup, target); err != nil {
						return err
					}
				}
				entry.Resolved = true
			}
		}
		if err := r.persist(); err != nil {
			return err
		}
	}
	if len(preserved) > 0 {
		return errors.Join(errors.Join(preserved...), r.archive())
	}
	return r.removeMarker()
}

func recoverInterruptedDownloadLocked(root string) (bool, error) {
	r := &localDownloadRollback{root: root}
	payload, err := os.ReadFile(r.markerPath())
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := json.Unmarshal(payload, &r.transaction); err != nil {
		return false, fmt.Errorf("invalid sync transaction: %w", err)
	}
	if r.transaction.Version != 1 {
		return false, errors.New("unsupported sync transaction version")
	}
	seen := make(map[string]bool)
	backups := make(map[string]bool)
	for _, entry := range r.transaction.Entries {
		if _, err := transactionFilePath(root, entry.Target, false); err != nil {
			return false, err
		}
		key := strings.ToLower(entry.Target)
		if seen[key] {
			return false, errors.New("duplicate sync transaction target")
		}
		seen[key] = true
		if entry.Backup != "" {
			if _, err := transactionFilePath(root, entry.Backup, true); err != nil {
				return false, err
			}
			if filepath.Dir(entry.Backup) != filepath.Dir(entry.Target) || entry.Before == nil {
				return false, errors.New("invalid sync transaction backup")
			}
			backupKey := strings.ToLower(entry.Backup)
			if backups[backupKey] {
				return false, errors.New("duplicate sync transaction backup")
			}
			backups[backupKey] = true
		}
	}
	if r.transaction.Committed {
		return true, r.cleanupCommitted()
	}
	return true, r.rollback()
}
