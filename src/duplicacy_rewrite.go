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

// RewriteSnapshot rewrites one revision of snapshotID without the entries whose paths start with any of
// prefixes. The content chunks of the remaining files are untouched: only the snapshot's metadata (file list,
// chunk list, length list) and the snapshot file are rewritten, through the same UploadSnapshot path a backup
// uses. Chunks that only the dropped files used become unreferenced, and a later `prune -exhaustive` collects
// them.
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

	// 1. Save the original encrypted snapshot file.
	// Chunks from the pool still hold their previous contents, and DownloadFile appends: reset first.
	raw := config.GetChunk()
	defer config.PutChunk(raw)
	raw.Reset(false)
	if err := storage.DownloadFile(0, path, raw); err != nil {
		LOG_ERROR("REWRITE_DOWNLOAD", "%s: failed to download: %v", path, err)
		return false
	}
	if backupDir != "" {
		backupPath := filepath.Join(backupDir, snapshotID, fmt.Sprintf("%d", revision))
		if err := os.MkdirAll(filepath.Dir(backupPath), 0700); err != nil {
			LOG_ERROR("REWRITE_BACKUP", "%s: %v", backupPath, err)
			return false
		}
		if _, err := os.Stat(backupPath); err == nil {
			LOG_INFO("REWRITE_BACKUP", "%s: keeping the earlier backup at %s", path, backupPath)
		} else if err := os.WriteFile(backupPath, raw.GetBytes(), 0600); err != nil {
			LOG_ERROR("REWRITE_BACKUP", "%s: failed to save the original to %s: %v", path, backupPath, err)
			return false
		}
	}

	// 2. Load the full snapshot, attributes included. The snapshot file is read from the storage, not the
	// cache: a cached copy may be stale.
	snapshotManager.snapshotCache.DeleteFile(0, path)
	snapshot := snapshotManager.DownloadSnapshot(snapshotID, revision)
	if snapshot == nil {
		return false
	}
	if !snapshotManager.DownloadSnapshotContents(snapshot, nil, true) {
		LOG_ERROR("REWRITE_LOAD", "%s: failed to load the snapshot contents", path)
		return false
	}
	if err := snapshotManager.CheckSnapshot(snapshot); err != nil {
		LOG_ERROR("REWRITE_CHECK", "%s: the original fails CheckSnapshot: %v", path, err)
		return false
	}
	oldHashes, oldLengths := snapshot.ChunkHashes, snapshot.ChunkLengths

	// 3. Filter the entries.
	var kept []*Entry
	var removedEntries, removedFiles int
	var removedBytes int64
	for _, entry := range snapshot.Files {
		if rewriteMatches(entry.Path, prefixes) {
			removedEntries++
			if !entry.IsDir() {
				removedFiles++
				removedBytes += entry.Size
			}
			continue
		}
		kept = append(kept, entry)
	}
	if removedEntries == 0 {
		LOG_INFO("REWRITE_SKIP", "%s: nothing matches, skipped", path)
		return true
	}

	// The expected content of every kept file, from the original.
	want := make(map[*Entry][]rewritePiece)
	for _, entry := range kept {
		if rewriteHasContent(entry) {
			want[entry] = rewriteFilePieces(entry, oldHashes, oldLengths)
		}
	}

	// 4. Keep only the chunks still referenced, in order, and renumber the entries' chunk indexes.
	used := make([]bool, len(oldHashes))
	for _, entry := range kept {
		if rewriteHasContent(entry) {
			for i := entry.StartChunk; i <= entry.EndChunk; i++ {
				used[i] = true
			}
		}
	}
	remap := make([]int, len(oldHashes))
	var newHashes []string
	var newLengths []int
	var droppedBytes int64
	for i := range oldHashes {
		if used[i] {
			remap[i] = len(newHashes)
			newHashes = append(newHashes, oldHashes[i])
			newLengths = append(newLengths, oldLengths[i])
		} else {
			remap[i] = -1
			droppedBytes += int64(oldLengths[i])
		}
	}
	for _, entry := range kept {
		if rewriteHasContent(entry) {
			entry.StartChunk, entry.EndChunk = remap[entry.StartChunk], remap[entry.EndChunk]
		}
	}

	originalFiles, originalSize := snapshot.NumberOfFiles, snapshot.FileSize
	snapshot.Files = kept
	snapshot.ChunkHashes, snapshot.ChunkLengths = newHashes, newLengths
	if snapshot.NumberOfFiles != 0 {
		snapshot.NumberOfFiles -= int64(removedFiles)
	}
	if snapshot.FileSize != 0 {
		snapshot.FileSize -= removedBytes
	}

	// 5. Validate before touching the storage.
	if err := snapshotManager.CheckSnapshot(snapshot); err != nil {
		LOG_ERROR("REWRITE_CHECK", "%s: the rewritten snapshot fails CheckSnapshot: %v", path, err)
		return false
	}
	for entry, pieces := range want {
		if !rewriteSamePieces(pieces, rewriteFilePieces(entry, newHashes, newLengths)) {
			LOG_ERROR("REWRITE_CHECK", "%s: the content of %s changed after renumbering", path, entry.Path)
			return false
		}
	}

	LOG_INFO("REWRITE_PLAN", "%s: entries %d -> %d (-%d, %d files, %s); chunks %d -> %d (-%s); "+
		"files %d -> %d; file size %s -> %s", path, len(kept)+removedEntries, len(kept), removedEntries,
		removedFiles, PrettySize(removedBytes), len(oldHashes), len(newHashes), PrettySize(droppedBytes),
		originalFiles, snapshot.NumberOfFiles, PrettySize(originalSize), PrettySize(snapshot.FileSize))

	// 6. Upload (or dry run) through duplicacy's own snapshot upload.
	manager.SetDryRun(!apply)
	chunkMaker := CreateChunkMaker(config, false)
	uploader := CreateChunkUploader(config, storage, nil, threads, nil)
	total, newChunks, _, uploadedBytes := manager.UploadSnapshot(chunkMaker, uploader, "", snapshot, map[string]bool{})
	if total == 0 {
		LOG_ERROR("REWRITE_UPLOAD", "%s: UploadSnapshot failed", path)
		return false
	}
	if !apply {
		LOG_INFO("REWRITE_DRY_RUN", "%s: metadata %s, %d new metadata chunks; dry run, nothing written",
			path, PrettySize(total), newChunks)
		return true
	}
	LOG_INFO("REWRITE_UPLOAD", "%s: metadata %s, %d new metadata chunks (%s uploaded)", path,
		PrettySize(total), newChunks, PrettySize(uploadedBytes))

	// 7. Verify from the storage, bypassing every cache: the snapshot file fresh from the storage, its
	// metadata chunks present, and the reloaded snapshot identical to the one built above.
	snapshotManager.snapshotCache.DeleteFile(0, path)
	fresh := config.GetChunk()
	defer config.PutChunk(fresh)
	fresh.Reset(false)
	if err := storage.DownloadFile(0, path, fresh); err != nil {
		LOG_ERROR("REWRITE_VERIFY", "%s: failed to download: %v", path, err)
		return false
	}
	if bytes.Equal(fresh.GetBytes(), raw.GetBytes()) {
		LOG_ERROR("REWRITE_VERIFY", "%s: the snapshot file in the storage is unchanged", path)
		return false
	}
	derivationKey := path
	if len(derivationKey) > 64 {
		derivationKey = derivationKey[len(derivationKey)-64:]
	}
	if err := fresh.Decrypt(config.FileKey, derivationKey); err != nil {
		LOG_ERROR("REWRITE_VERIFY", "%s: failed to decrypt: %v", path, err)
		return false
	}
	verify, err := CreateSnapshotFromDescription(fresh.GetBytes())
	if err != nil {
		LOG_ERROR("REWRITE_VERIFY", "%s: failed to parse: %v", path, err)
		return false
	}
	verify.ID = snapshotID
	for _, sequence := range [][]string{verify.FileSequence, verify.ChunkSequence, verify.LengthSequence} {
		for _, hash := range sequence {
			chunkID := config.GetChunkIDFromHash(hash)
			if _, exist, _, err := storage.FindChunk(0, chunkID, false); err != nil || !exist {
				LOG_ERROR("REWRITE_VERIFY", "%s: metadata chunk %s is missing (%v)", path, chunkID, err)
				return false
			}
		}
	}
	if !snapshotManager.DownloadSnapshotContents(verify, nil, true) {
		LOG_ERROR("REWRITE_VERIFY", "%s: failed to reload the snapshot contents", path)
		return false
	}
	if err := snapshotManager.CheckSnapshot(verify); err != nil {
		LOG_ERROR("REWRITE_VERIFY", "%s: CheckSnapshot: %v", path, err)
		return false
	}
	if len(verify.Files) != len(kept) || len(verify.ChunkHashes) != len(newHashes) {
		LOG_ERROR("REWRITE_VERIFY", "%s: counts differ: files %d/%d, chunks %d/%d", path,
			len(verify.Files), len(kept), len(verify.ChunkHashes), len(newHashes))
		return false
	}
	for i, entry := range verify.Files {
		k := kept[i]
		if entry.Path != k.Path || entry.Size != k.Size || entry.Hash != k.Hash || entry.Time != k.Time ||
			entry.Mode != k.Mode || len(entry.Attributes) != len(k.Attributes) {
			LOG_ERROR("REWRITE_VERIFY", "%s: entry %d differs: %s vs %s", path, i, entry.Path, k.Path)
			return false
		}
		if rewriteHasContent(entry) && !rewriteSamePieces(want[k], rewriteFilePieces(entry, verify.ChunkHashes, verify.ChunkLengths)) {
			LOG_ERROR("REWRITE_VERIFY", "%s: the content of %s differs", path, entry.Path)
			return false
		}
		if rewriteMatches(entry.Path, prefixes) {
			LOG_ERROR("REWRITE_VERIFY", "%s: %s is still present", path, entry.Path)
			return false
		}
	}
	snapshotManager.snapshotCache.DeleteFile(0, path)
	LOG_INFO("REWRITE_DONE", "%s: rewritten and verified from the storage", path)
	return true
}
