// Copyright (c) Acrosync LLC. All rights reserved.
// Free for personal use and commercial trial
// Commercial use requires per-user licenses available from https://duplicacy.com
//
// Fork addition (not upstream): rename a snapshot ID, or renumber its revisions.

package duplicacy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// renameDerivationKey is the key a snapshot file at path is encrypted with: the path, trimmed to its last 64
// characters, the same way SnapshotManager.UploadFile and DownloadFile trim it.
func renameDerivationKey(path string) string {
	if len(path) > 64 {
		return path[len(path)-64:]
	}
	return path
}

// renameMove is one snapshot file to move.
type renameMove struct {
	from, to int
}

// renamePlan orders the moves so that no target is occupied when it is written, and fails if one would be.
// When the source and target IDs are the same and offset > 0, the highest revisions move first (and the lowest
// first for offset < 0), so a revision can move into a number another revision is about to vacate.
func renamePlan(revisions []int, sameID bool, offset int, sourceExisting []int, targetExisting []int) ([]renameMove, error) {
	sorted := append([]int(nil), revisions...)
	sort.Ints(sorted)
	if sameID && offset > 0 {
		sort.Sort(sort.Reverse(sort.IntSlice(sorted)))
	}

	inSource := make(map[int]bool)
	for _, r := range sourceExisting {
		inSource[r] = true
	}
	occupied := make(map[int]bool)
	for _, r := range targetExisting {
		occupied[r] = true
	}

	var moves []renameMove
	seen := make(map[int]bool)
	for _, r := range sorted {
		if seen[r] {
			continue
		}
		seen[r] = true
		if !inSource[r] {
			return nil, fmt.Errorf("revision %d does not exist", r)
		}
		to := r + offset
		if to < 1 {
			return nil, fmt.Errorf("revision %d would become %d", r, to)
		}
		if occupied[to] {
			return nil, fmt.Errorf("revision %d would become %d, which already exists", r, to)
		}
		occupied[to] = true
		if sameID {
			delete(occupied, r)
		}
		moves = append(moves, renameMove{r, to})
	}
	return moves, nil
}

// RenameSnapshots moves revisions of oldID to newID, adding offset to each revision number. With newID equal to
// oldID it only renumbers. An empty revisions list means every revision of oldID.
//
// A snapshot file is encrypted with a key derived from its own path, and its JSON records the snapshot ID and
// revision, so each file is decrypted under the old path, given the new ID and revision, and re-encrypted under
// the new path. Nothing else in the file changes, and no chunk is touched.
//
// For each revision, with apply:
//  1. The original encrypted file is saved to backupDir/<oldID>/<revision> (an existing backup must be identical).
//  2. The new file is uploaded, after checking that nothing exists at the new path.
//  3. It is downloaded fresh from the storage and decrypted under the new path; it must match what was written,
//     parse with the new ID and revision, keep the original's file, chunk and length sequences, and every
//     metadata chunk those sequences name must exist.
//  4. Only then is the original deleted from the storage.
//
// Cached copies at both the old and the new path are removed from this repository's snapshot cache: duplicacy
// trusts a cached snapshot file without comparing it with the storage, and a stale file at the new path would be
// used instead of the renamed one.
//
// Without apply nothing is written: each file is still downloaded, decrypted and checked, and the plan printed.
// Stops at the first failure. Returns false on any failure.
func (manager *BackupManager) RenameSnapshots(oldID string, newID string, revisions []int, offset int,
	backupDir string, apply bool) bool {

	snapshotManager := manager.SnapshotManager
	sameID := oldID == newID
	if sameID && offset == 0 {
		LOG_ERROR("RENAME_ARGS", "The new id is the same as the old one and there is no offset: nothing to do")
		return false
	}

	sourceExisting, err := snapshotManager.ListSnapshotRevisions(oldID)
	if err != nil {
		LOG_ERROR("RENAME_LIST", "Failed to list the revisions of %s: %v", oldID, err)
		return false
	}
	if len(sourceExisting) == 0 {
		LOG_ERROR("RENAME_LIST", "Snapshot %s has no revisions", oldID)
		return false
	}
	targetExisting := sourceExisting
	if !sameID {
		targetExisting, err = snapshotManager.ListSnapshotRevisions(newID)
		if err != nil {
			LOG_ERROR("RENAME_LIST", "Failed to list the revisions of %s: %v", newID, err)
			return false
		}
	}
	if len(revisions) == 0 {
		revisions = sourceExisting
	}

	moves, err := renamePlan(revisions, sameID, offset, sourceExisting, targetExisting)
	if err != nil {
		LOG_ERROR("RENAME_PLAN", "%s -> %s: %v; nothing was changed", oldID, newID, err)
		return false
	}
	LOG_INFO("RENAME_PLAN", "%d revisions of %s -> %s (offset %d); %s already has %d revisions",
		len(moves), oldID, newID, offset, newID, len(targetExisting))

	for _, move := range moves {
		if !manager.renameOne(oldID, newID, move, backupDir, apply) {
			LOG_ERROR("RENAME_FAILED", "Stopped at revision %d; later revisions were not touched", move.from)
			return false
		}
	}

	if !apply {
		LOG_INFO("RENAME_DRY_RUN", "Dry run: nothing was written. Add -backup-dir DIR -apply to rename.")
		return true
	}
	LOG_INFO("RENAME_DONE", "Renamed %d revisions of %s to %s", len(moves), oldID, newID)
	return true
}

// renameOne moves one snapshot file. See RenameSnapshots.
func (manager *BackupManager) renameOne(oldID string, newID string, move renameMove, backupDir string, apply bool) bool {

	config, storage, snapshotManager := manager.config, manager.storage, manager.SnapshotManager
	oldPath := fmt.Sprintf("snapshots/%s/%d", oldID, move.from)
	newPath := fmt.Sprintf("snapshots/%s/%d", newID, move.to)

	// 1. Read the original from the storage, never from the cache.
	// Chunks from the pool still hold their previous contents, and DownloadFile appends: reset first.
	chunk := config.GetChunk()
	defer config.PutChunk(chunk)
	chunk.Reset(false)
	if err := storage.DownloadFile(0, oldPath, chunk); err != nil {
		LOG_ERROR("RENAME_DOWNLOAD", "%s: failed to download: %v", oldPath, err)
		return false
	}
	raw := append([]byte(nil), chunk.GetBytes()...)
	if err, _ := chunk.Decrypt(config.FileKey, renameDerivationKey(oldPath)); err != nil {
		LOG_ERROR("RENAME_DECRYPT", "%s: failed to decrypt: %v", oldPath, err)
		return false
	}
	plain := append([]byte(nil), chunk.GetBytes()...)

	original, err := CreateSnapshotFromDescription(plain)
	if err != nil {
		LOG_ERROR("RENAME_PARSE", "%s: failed to parse: %v", oldPath, err)
		return false
	}
	if original.ID != oldID || original.Revision != move.from {
		LOG_ERROR("RENAME_PARSE", "%s: the file says it is %s revision %d", oldPath, original.ID, original.Revision)
		return false
	}

	// 2. Change only "id" and "revision"; every other field is copied as it is.
	var object map[string]json.RawMessage
	if err := json.Unmarshal(plain, &object); err != nil {
		LOG_ERROR("RENAME_PARSE", "%s: %v", oldPath, err)
		return false
	}
	object["id"], _ = json.Marshal(newID)
	object["revision"], _ = json.Marshal(move.to)
	description, err := json.Marshal(object)
	if err != nil {
		LOG_ERROR("RENAME_ENCODE", "%s: %v", newPath, err)
		return false
	}

	if !apply {
		LOG_INFO("RENAME_PLAN", "%s -> %s (created %s)", oldPath, newPath, formatRenameTime(original.StartTime))
		return true
	}

	// 3. Save the original encrypted file.
	backupPath := filepath.Join(backupDir, oldID, fmt.Sprintf("%d", move.from))
	if err := os.MkdirAll(filepath.Dir(backupPath), 0700); err != nil {
		LOG_ERROR("RENAME_BACKUP", "%s: %v", backupPath, err)
		return false
	}
	if existing, err := os.ReadFile(backupPath); err == nil {
		if !bytes.Equal(existing, raw) {
			LOG_ERROR("RENAME_BACKUP", "%s: %s holds a different file; not overwriting it", oldPath, backupPath)
			return false
		}
	} else if err := os.WriteFile(backupPath, raw, 0600); err != nil {
		LOG_ERROR("RENAME_BACKUP", "%s: failed to save the original to %s: %v", oldPath, backupPath, err)
		return false
	}

	// 4. Upload under the new path, which must still be free.
	if exist, _, _, err := storage.GetFileInfo(0, newPath); err != nil || exist {
		LOG_ERROR("RENAME_UPLOAD", "%s already exists or can't be checked (%v)", newPath, err)
		return false
	}
	chunk.Reset(false)
	chunk.Write(description)
	if err := chunk.Encrypt(config.FileKey, renameDerivationKey(newPath), true); err != nil {
		LOG_ERROR("RENAME_ENCRYPT", "%s: %v", newPath, err)
		return false
	}
	storage.CreateDirectory(0, fmt.Sprintf("snapshots/%s", newID))
	if err := storage.UploadFile(0, newPath, chunk.GetBytes()); err != nil {
		LOG_ERROR("RENAME_UPLOAD", "%s: %v", newPath, err)
		return false
	}

	// 5. Verify from the storage.
	snapshotManager.snapshotCache.DeleteFile(0, newPath)
	fresh := config.GetChunk()
	defer config.PutChunk(fresh)
	fresh.Reset(false)
	if err := storage.DownloadFile(0, newPath, fresh); err != nil {
		LOG_ERROR("RENAME_VERIFY", "%s: failed to download: %v", newPath, err)
		return false
	}
	if err, _ := fresh.Decrypt(config.FileKey, renameDerivationKey(newPath)); err != nil {
		LOG_ERROR("RENAME_VERIFY", "%s: failed to decrypt: %v", newPath, err)
		return false
	}
	if !bytes.Equal(fresh.GetBytes(), description) {
		LOG_ERROR("RENAME_VERIFY", "%s: the file in the storage differs from what was written", newPath)
		return false
	}
	renamed, err := CreateSnapshotFromDescription(fresh.GetBytes())
	if err != nil {
		LOG_ERROR("RENAME_VERIFY", "%s: failed to parse: %v", newPath, err)
		return false
	}
	if renamed.ID != newID || renamed.Revision != move.to || renamed.StartTime != original.StartTime ||
		!renameSameSequence(renamed.FileSequence, original.FileSequence) ||
		!renameSameSequence(renamed.ChunkSequence, original.ChunkSequence) ||
		!renameSameSequence(renamed.LengthSequence, original.LengthSequence) {
		LOG_ERROR("RENAME_VERIFY", "%s: the renamed snapshot doesn't match the original", newPath)
		return false
	}
	for _, sequence := range [][]string{renamed.FileSequence, renamed.ChunkSequence, renamed.LengthSequence} {
		for _, hash := range sequence {
			chunkID := config.GetChunkIDFromHash(hash)
			if _, exist, _, err := storage.FindChunk(0, chunkID, false, true); err != nil || !exist { // metadata chunk
				LOG_ERROR("RENAME_VERIFY", "%s: metadata chunk %s is missing (%v)", newPath, chunkID, err)
				return false
			}
		}
	}

	// 6. Delete the original, and the cached copies of both paths.
	if err := storage.DeleteFile(0, oldPath); err != nil {
		LOG_ERROR("RENAME_DELETE", "%s: failed to delete the original (the renamed copy is in place): %v", oldPath, err)
		return false
	}
	snapshotManager.snapshotCache.DeleteFile(0, oldPath)
	snapshotManager.snapshotCache.DeleteFile(0, newPath)
	LOG_INFO("RENAME_DONE", "%s -> %s: renamed and verified from the storage", oldPath, newPath)
	return true
}

func renameSameSequence(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func formatRenameTime(t int64) string {
	return time.Unix(t, 0).Format("2006-01-02 15:04")
}
