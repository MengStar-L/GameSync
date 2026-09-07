package core

import (
	"archive/zip"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func syncSafetyFile(t *testing.T, root, name, content string) *ManifestFile {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return testManifestFile(t, root, name)
}

func assertSyncSafetyContent(t *testing.T, root, name, content string) {
	t.Helper()
	got, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name)))
	if err != nil || string(got) != content {
		t.Fatalf("%s: got %q, err=%v, want %q", name, got, err, content)
	}
}

func TestDownloadTransactionRecoversEveryMutationPhase(t *testing.T) {
	for _, phase := range []string{"prepared", "staged", "planned", "installed", "deleted", "restored", "committed"} {
		t.Run(phase, func(t *testing.T) {
			root := t.TempDir()
			before := syncSafetyFile(t, root, "nested/profile.dat", "original")
			target := filepath.Join(root, "nested", "profile.dat")
			r, err := newLocalDownloadRollback(root)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(r.release)
			if phase == "prepared" {
				r.transaction.Entries = []downloadTransactionEntry{{Target: "nested/profile.dat", Backup: "nested/.gamesync-rollback-test", Before: before}}
				if err := r.persist(); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := r.stage(target, before); err != nil {
					t.Fatal(err)
				}
			}
			after := &ManifestFile{Path: "nested/profile.dat", Size: 6, SHA256: testSHA256([]byte("remote"))}
			if phase == "planned" || phase == "installed" || phase == "committed" {
				if err := r.prepareApply(target, after); err != nil {
					t.Fatal(err)
				}
			}
			if phase == "installed" || phase == "committed" {
				if err := os.WriteFile(target, []byte("remote"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if phase == "deleted" {
				if err := r.prepareApply(target, nil); err != nil {
					t.Fatal(err)
				}
			}
			if phase == "restored" {
				if err := os.Rename(filepath.Join(root, filepath.FromSlash(r.transaction.Entries[0].Backup)), target); err != nil {
					t.Fatal(err)
				}
			}
			if phase == "committed" {
				r.transaction.Committed = true
				if err := r.persist(); err != nil {
					t.Fatal(err)
				}
			}
			r.release()
			if recovered, err := RecoverInterruptedSaveChanges(root); err != nil || !recovered {
				t.Fatalf("recover: %v, %v", recovered, err)
			}
			want := "original"
			if phase == "committed" {
				want = "remote"
			}
			assertSyncSafetyContent(t, root, "nested/profile.dat", want)
			if recovered, err := RecoverInterruptedSaveChanges(root); err != nil || recovered {
				t.Fatalf("recovery was not idempotent: %v, %v", recovered, err)
			}
			manifest, err := BuildLocalManifest(root, nil, nil)
			if err != nil || len(manifest.Files) != 1 || manifest.Files[0].Path != "nested/profile.dat" {
				t.Fatalf("recovered manifest: %+v, %v", manifest, err)
			}
		})
	}
}

func TestDownloadRecoveryRestoresMixedBatchAndInvalidatesCleanIndex(t *testing.T) {
	root := t.TempDir()
	first := syncSafetyFile(t, root, "first.dat", "old-a")
	deleted := syncSafetyFile(t, root, "deleted.dat", "old-b")
	r, err := newLocalDownloadRollback(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.release)
	for _, entry := range []struct {
		name    string
		before  *ManifestFile
		content string
	}{
		{"first.dat", first, "new-a"}, {"new.dat", nil, "new-c"}, {"deleted.dat", deleted, ""},
	} {
		target := filepath.Join(root, entry.name)
		if err := r.stage(target, entry.before); err != nil {
			t.Fatal(err)
		}
		var after *ManifestFile
		if entry.content != "" {
			after = &ManifestFile{Path: entry.name, Size: int64(len(entry.content)), SHA256: testSHA256([]byte(entry.content))}
		}
		if err := r.prepareApply(target, after); err != nil {
			t.Fatal(err)
		}
		if after != nil {
			if err := os.WriteFile(target, []byte(entry.content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	r.release()
	result, err := BuildIncrementalManifest(root, nil, nil, map[string]DeviceIndexFile{"wrong.dat": {SHA256: "stale"}}, ScanStateClean, nil)
	if err != nil {
		t.Fatal(err)
	}
	assertSyncSafetyContent(t, root, "first.dat", "old-a")
	assertSyncSafetyContent(t, root, "deleted.dat", "old-b")
	if _, err := os.Stat(filepath.Join(root, "new.dat")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("new file not rolled back: %v", err)
	}
	if result.Stats.HashedFiles != 2 || len(result.Manifest.Files) != 2 {
		t.Fatalf("recovery used stale clean index: %+v", result)
	}
}

func TestDownloadRecoveryPreservesConcurrentLocalWriteAndOriginal(t *testing.T) {
	for _, committed := range []bool{false, true} {
		name := "rollback"
		if committed {
			name = "commit"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			before := syncSafetyFile(t, root, "profile.dat", "original")
			target := filepath.Join(root, "profile.dat")
			r, err := newLocalDownloadRollback(root)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(r.release)
			if err := r.stage(target, before); err != nil {
				t.Fatal(err)
			}
			if err := r.prepareApply(target, &ManifestFile{Path: "profile.dat", Size: 6, SHA256: testSHA256([]byte("remote"))}); err != nil {
				t.Fatal(err)
			}
			backup := r.transaction.Entries[0].Backup
			syncSafetyFile(t, root, "profile.dat", "new-local")
			if committed {
				if err := r.commit(); !errors.Is(err, ErrLocalFileChanged) {
					t.Fatalf("commit: %v", err)
				}
			} else {
				r.release()
				if _, err := RecoverInterruptedSaveChanges(root); !errors.Is(err, ErrLocalFileChanged) {
					t.Fatalf("recover: %v", err)
				}
			}
			assertSyncSafetyContent(t, root, "profile.dat", "new-local")
			assertSyncSafetyContent(t, root, backup, "original")
			archives, err := filepath.Glob(filepath.Join(root, ".gamesync-recovery-*.json"))
			if err != nil || len(archives) != 1 {
				t.Fatalf("missing retained recovery map: %v, %v", archives, err)
			}
			manifest, err := BuildLocalManifest(root, nil, nil)
			if err != nil || len(manifest.Files) != 1 {
				t.Fatalf("retained originals entered sync: %+v, %v", manifest, err)
			}
		})
	}
}

func TestDownloadRecoveryRejectsUnsafeJournalBeforeMutatingFiles(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "save")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	syncSafetyFile(t, parent, "outside.dat", "outside")
	r := &localDownloadRollback{root: root, transaction: downloadTransaction{Version: 1, Committed: true, Entries: []downloadTransactionEntry{{Target: "../outside.dat"}}}}
	if err := r.persist(); err != nil {
		t.Fatal(err)
	}
	if _, err := RecoverInterruptedSaveChanges(root); err == nil {
		t.Fatal("unsafe recovery was accepted")
	}
	assertSyncSafetyContent(t, parent, "outside.dat", "outside")
}

func TestInternalSyncFilesNeverEnterManifestOrBackup(t *testing.T) {
	root := t.TempDir()
	syncSafetyFile(t, root, "profile.dat", "save")
	syncSafetyFile(t, root, ".gamesync-download-orphan", "partial")
	syncSafetyFile(t, root, "nested/.gamesync-rollback-orphan", "old")
	manifest, err := BuildLocalManifest(root, nil, nil)
	if err != nil || len(manifest.Files) != 1 {
		t.Fatalf("temporary files entered sync: %+v, %v", manifest, err)
	}
	archive := filepath.Join(t.TempDir(), "backup.zip")
	if err := zipDirectory(root, archive); err != nil {
		t.Fatal(err)
	}
	z, err := zip.OpenReader(archive)
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	for _, entry := range z.File {
		if isInternalSyncPath(entry.Name) {
			t.Fatalf("internal file in ZIP: %s", entry.Name)
		}
	}
}

func TestDownloadRecoveryAfterProcessExit(t *testing.T) {
	if root := os.Getenv("GAMESYNC_TEST_CRASH_ROOT"); root != "" {
		before := testManifestFile(t, root, "profile.dat")
		r, err := newLocalDownloadRollback(root)
		if err != nil {
			t.Fatal(err)
		}
		if err := r.stage(filepath.Join(root, "profile.dat"), before); err != nil {
			t.Fatal(err)
		}
		os.Exit(73)
	}
	root := t.TempDir()
	syncSafetyFile(t, root, "profile.dat", "survives-process-exit")
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command(binary, "-test.run=^TestDownloadRecoveryAfterProcessExit$")
	command.Env = append(os.Environ(), "GAMESYNC_TEST_CRASH_ROOT="+root)
	output, err := command.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 73 {
		t.Fatalf("crash helper: %v, %s", err, output)
	}
	if _, err := os.Stat(filepath.Join(root, "profile.dat")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("helper did not interrupt a staged download: %v", err)
	}
	if recovered, err := RecoverInterruptedSaveChanges(root); err != nil || !recovered {
		t.Fatalf("recover after process exit: %v, %v", recovered, err)
	}
	assertSyncSafetyContent(t, root, "profile.dat", "survives-process-exit")
}

func TestDownloadJournalWriteFailureLeavesOriginalUntouched(t *testing.T) {
	root := t.TempDir()
	before := syncSafetyFile(t, root, "profile.dat", "original")
	r, err := newLocalDownloadRollback(root)
	if err != nil {
		t.Fatal(err)
	}
	defer r.release()
	if err := os.Mkdir(r.markerPath(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := r.stage(filepath.Join(root, "profile.dat"), before); err == nil {
		t.Fatal("journal write failure was ignored")
	}
	assertSyncSafetyContent(t, root, "profile.dat", "original")
}
