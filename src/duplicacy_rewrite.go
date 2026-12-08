// Copyright (c) Acrosync LLC. All rights reserved.
// Free for personal use and commercial trial
// Commercial use requires per-user licenses available from https://duplicacy.com
//
// Fork addition (not upstream): rewrite existing revisions to drop paths.

package duplicacy

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// rewritePiece is one contiguous byte range of one chunk, as used by a file.
type rewritePiece struct {
	hash       string
	start, end int
}

// rewriteFilePieces returns the (chunk hash, start, end) pieces that make up a file's content.
func rewriteFilePieces(entry *Entry, hashes []string, lengths []int) []rewritePiece {
	var pieces []rewritePiece
	for i := entry.StartChunk; i <= entry.EndChunk; i++ {
		start, end := 0, lengths[i]
		if i == entry.StartChunk {
			start = entry.StartOffset
		}
		if i == entry.EndChunk {
			end = entry.EndOffset
		}
		pieces = append(pieces, rewritePiece{hashes[i], start, end})
	}
	return pieces
}

func rewriteSamePieces(a, b []rewritePiece) bool {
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

func rewriteHasContent(entry *Entry) bool { return entry.IsFile() && entry.Size > 0 }

func rewriteMatches(path string, prefixes []string) bool {
	for _, prefix := range prefixes {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}

// rewriteKept is what is known about a kept entry before the upload, to compare with what comes back.
type rewriteKept struct {
	path   string
	size   int64
	hash   string
	time   int64
	mode   uint32
	pieces []rewritePiece // nil unless the entry has content
}

// rewriteListEntries streams a snapshot's entries, in either metadata format. Listing errors go through LOG_ERROR,
// which stops the command.
func (manager *BackupManager) rewriteListEntries(snapshot *Snapshot, entryOut func(*Entry) bool) {
	snapshot.ListRemoteFiles(manager.config, manager.SnapshotManager.chunkOperator, entryOut)
}

// RewriteSnapshot rewrites one revision of snapshotID without the entries whose paths start with any of
// prefixes. The content chunks of the remaining files are untouched: only the snapshot's metadata (file list,
// chunk list, length list) and the snapshot file are rewritten, through the same UploadSnapshot path a backup
// uses. Chunks that only the dropped files used become unreferenced, and a later `prune -exhaustive` collects
// them.
//
// 3.x: the rewritten revision is written in the current metadata format (version 1, msgpack), whatever format the
// original was in, so after a rewrite only duplicacy 3.x can read it.
//
// Before anything is written, the original encrypted snapshot file is saved to backupDir/<id>/<revision>
// (never overwritten), and the rewritten snapshot must pass CheckSnapshot with every kept file's content
// (chunk, start, end) unchanged. After the upload, the snapshot file is downloaded fresh from the storage and
// checked the same way, and the cached copy in this repository's snapshot cache is removed.
//
// With apply false nothing is written (dry run). Returns false on any failure.
func (manager *BackupManager) RewriteSnapshot(snapshotID string, revision int, prefixes []string,
	backupDir string, threads int, apply bool) bool {

	path := fmt.Sprintf("snapshots/%s/%d", snapshotID, revision)
	config, storage, snapshotManager := manager.config, manager.storage, manager.SnapshotManager

	// UploadSnapshot writes to snapshots/<manager.snapshotID>/<revision>, and the manager is created with the
	// repository's own ID: point it at the ID being rewritten, or the result lands under the wrong ID.
	savedID := manager.snapshotID
	manager.snapshotID = snapshotID
	defer func() { manager.snapshotID = savedID }()

	snapshotManager.CreateChunkOperator(false, false, threads, false)
	defer func() {
		snapshotManager.chunkOperator.Stop()
		snapshotManager.chunkOperator = nil
	}()
	chunkOperator := snapshotManager.chunkOperator

	// 1. Save the original encrypted snapshot file.
	// Chunks from the pool still hold their previous contents, and DownloadFile appends: reset first.
	raw := config.GetChunk()
	defer config.PutChunk(raw)
	raw.Reset(false)
	if err := storage.DownloadFile(0, path, raw); err != nil {
		LOG_ERROR("REWRITE_DOWNLOAD", "%s: failed to download: %v", path, err)
		return false
	}
	original := append([]byte(nil), raw.GetBytes()...)
	if backupDir != "" {
		backupPath := filepath.Join(backupDir, snapshotID, fmt.Sprintf("%d", revision))
		if err := os.MkdirAll(filepath.Dir(backupPath), 0700); err != nil {
			LOG_ERROR("REWRITE_BACKUP", "%s: %v", backupPath, err)
			return false
		}
		if _, err := os.Stat(backupPath); err == nil {
			LOG_INFO("REWRITE_BACKUP", "%s: keeping the earlier backup at %s", path, backupPath)
		} else if err := os.WriteFile(backupPath, original, 0600); err != nil {
			LOG_ERROR("REWRITE_BACKUP", "%s: failed to save the original to %s: %v", path, backupPath, err)
			return false
		}
	}

	// 2. Load the snapshot. The snapshot file is read from the storage, not the cache: a cached copy may be stale.
	snapshotManager.snapshotCache.DeleteFile(0, path)
	snapshot := snapshotManager.DownloadSnapshot(snapshotID, revision)
	if snapshot == nil {
		return false
	}
	if !snapshotManager.DownloadSnapshotSequences(snapshot) {
		LOG_ERROR("REWRITE_LOAD", "%s: failed to load the chunk and length sequences", path)
		return false
	}
	if err := snapshotManager.CheckSnapshot(snapshot); err != nil {
		LOG_ERROR("REWRITE_CHECK", "%s: the original fails CheckSnapshot: %v", path, err)
		return false
	}
	oldHashes, oldLengths := snapshot.ChunkHashes, snapshot.ChunkLengths
	originalVersion := snapshot.Version

	// 3. Filter the entries into an entry list. The list starts with the original chunk list as its "preserved"
	// chunks, so the kept entries' chunk indexes stay valid; UploadSnapshot then keeps only the chunks they use.
	entryList, err := CreateEntryList(snapshotID, manager.cachePath, -1)
	if err != nil {
		LOG_ERROR("REWRITE_LIST", "%s: failed to create the entry list: %v", path, err)
		return false
	}
	entryList.PreservedChunkHashes, entryList.PreservedChunkLengths = oldHashes, oldLengths

	var kept []rewriteKept
	var removedEntries, removedFiles int
	var removedBytes int64
	listErr := error(nil)
	manager.rewriteListEntries(snapshot, func(entry *Entry) bool {
		if rewriteMatches(entry.Path, prefixes) {
			removedEntries++
			if !entry.IsDir() {
				removedFiles++
				removedBytes += entry.Size
			}
			return true
		}
		// AddEntry normalizes old-format directories and links (size -1 -> 0), as 3.x backups write them: record
		// the expected values after it.
		if err := entryList.AddEntry(entry); err != nil {
			listErr = err
			return false
		}
		k := rewriteKept{path: entry.Path, size: entry.Size, hash: entry.Hash, time: entry.Time, mode: entry.Mode}
		if rewriteHasContent(entry) {
			// UploadSnapshot lays out a new chunk list in entry order (unchanged files of an incremental backup
			// point at earlier chunks than changed ones); the verification compares every file's pieces.
			k.pieces = rewriteFilePieces(entry, oldHashes, oldLengths)
		}
		kept = append(kept, k)
		return true
	})
	if listErr != nil {
		LOG_ERROR("REWRITE_LIST", "%s: %v", path, listErr)
		return false
	}
	if removedEntries == 0 {
		LOG_INFO("REWRITE_SKIP", "%s: nothing matches, skipped", path)
		return true
	}

	originalFiles, originalSize := snapshot.NumberOfFiles, snapshot.FileSize
	if snapshot.NumberOfFiles != 0 {
		snapshot.NumberOfFiles -= int64(removedFiles)
	}
	if snapshot.FileSize != 0 {
		snapshot.FileSize -= removedBytes
	}
	snapshot.Version = 1 // UploadSnapshot writes the file list as msgpack

	// 4. Upload (or dry run) through duplicacy's own snapshot upload, which also packs the chunk list.
	manager.SetDryRun(!apply)
	total, newChunks, _, uploadedBytes := manager.UploadSnapshot(chunkOperator, "", snapshot, entryList,
		map[string]bool{}, 1024*1024)
	if total == 0 {
		LOG_ERROR("REWRITE_UPLOAD", "%s: UploadSnapshot failed", path)
		return false
	}

	var droppedBytes int64
	for _, length := range oldLengths {
		droppedBytes += int64(length)
	}
	for _, length := range snapshot.ChunkLengths {
		droppedBytes -= int64(length)
	}
	LOG_INFO("REWRITE_PLAN", "%s: entries %d -> %d (-%d, %d files, %s); chunks %d -> %d (-%s); "+
		"files %d -> %d; file size %s -> %s; format version %d -> 1", path, len(kept)+removedEntries, len(kept),
		removedEntries, removedFiles, PrettySize(removedBytes), len(oldHashes), len(snapshot.ChunkHashes),
		PrettySize(droppedBytes), originalFiles, snapshot.NumberOfFiles, PrettySize(originalSize),
		PrettySize(snapshot.FileSize), originalVersion)

	if !apply {
		LOG_INFO("REWRITE_DRY_RUN", "%s: metadata %s, %d new metadata chunks; dry run, nothing written",
			path, PrettySize(total), newChunks)
		return true
	}
	LOG_INFO("REWRITE_UPLOAD", "%s: metadata %s, %d new metadata chunks (%s uploaded)", path,
		PrettySize(total), newChunks, PrettySize(uploadedBytes))

	// 5. Verify from the storage, bypassing every cache: the snapshot file fresh from the storage, its metadata
	// chunks present, and the reloaded snapshot identical, entry for entry, to the kept entries of the original.
	snapshotManager.snapshotCache.DeleteFile(0, path)
	fresh := config.GetChunk()
	defer config.PutChunk(fresh)
	fresh.Reset(false)
	if err := storage.DownloadFile(0, path, fresh); err != nil {
		LOG_ERROR("REWRITE_VERIFY", "%s: failed to download: %v", path, err)
		return false
	}
	if bytes.Equal(fresh.GetBytes(), original) {
		LOG_ERROR("REWRITE_VERIFY", "%s: the snapshot file in the storage is unchanged "+
			"(this storage backend may not overwrite existing files)", path)
		return false
	}
	derivationKey := path
	if len(derivationKey) > 64 {
		derivationKey = derivationKey[len(derivationKey)-64:]
	}
	if err, _ := fresh.Decrypt(config.FileKey, derivationKey); err != nil {
		LOG_ERROR("REWRITE_VERIFY", "%s: failed to decrypt: %v", path, err)
		return false
	}
	verify, err := CreateSnapshotFromDescription(fresh.GetBytes())
	if err != nil {
		LOG_ERROR("REWRITE_VERIFY", "%s: failed to parse: %v", path, err)
		return false
	}
	verify.ID, verify.Revision = snapshotID, revision
	if verify.Version != 1 {
		LOG_ERROR("REWRITE_VERIFY", "%s: written with format version %d, expected 1", path, verify.Version)
		return false
	}
	for _, sequence := range [][]string{verify.FileSequence, verify.ChunkSequence, verify.LengthSequence} {
		for _, hash := range sequence {
			chunkID := config.GetChunkIDFromHash(hash)
			if _, exist, _, err := storage.FindChunk(0, chunkID, false, true); err != nil || !exist {
				LOG_ERROR("REWRITE_VERIFY", "%s: metadata chunk %s is missing (%v)", path, chunkID, err)
				return false
			}
		}
	}
	if !snapshotManager.DownloadSnapshotSequences(verify) {
		LOG_ERROR("REWRITE_VERIFY", "%s: failed to reload the chunk and length sequences", path)
		return false
	}
	if err := snapshotManager.CheckSnapshot(verify); err != nil {
		LOG_ERROR("REWRITE_VERIFY", "%s: CheckSnapshot: %v", path, err)
		return false
	}
	index := 0
	verifyErr := error(nil)
	manager.rewriteListEntries(verify, func(entry *Entry) bool {
		if index >= len(kept) {
			verifyErr = fmt.Errorf("extra entry %s", entry.Path)
			return false
		}
		k := kept[index]
		index++
		if entry.Path != k.path || entry.Size != k.size || entry.Hash != k.hash || entry.Time != k.time ||
			entry.Mode != k.mode {
			verifyErr = fmt.Errorf("entry %d differs: %s size %d hash %q time %d mode %o; expected %s size %d hash %q time %d mode %o",
				index-1, entry.Path, entry.Size, entry.Hash, entry.Time, entry.Mode, k.path, k.size, k.hash, k.time, k.mode)
			return false
		}
		if rewriteHasContent(entry) && !rewriteSamePieces(k.pieces,
			rewriteFilePieces(entry, verify.ChunkHashes, verify.ChunkLengths)) {
			verifyErr = fmt.Errorf("the content of %s differs", entry.Path)
			return false
		}
		if rewriteMatches(entry.Path, prefixes) {
			verifyErr = fmt.Errorf("%s is still present", entry.Path)
			return false
		}
		return true
	})
	if verifyErr == nil && index != len(kept) {
		verifyErr = fmt.Errorf("%d entries reloaded, %d expected", index, len(kept))
	}
	if verifyErr != nil {
		LOG_ERROR("REWRITE_VERIFY", "%s: %v", path, verifyErr)
		return false
	}
	snapshotManager.snapshotCache.DeleteFile(0, path)
	LOG_INFO("REWRITE_DONE", "%s: rewritten and verified from the storage", path)
	return true
}
