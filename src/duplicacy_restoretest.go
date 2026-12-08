// Copyright (c) Acrosync LLC. All rights reserved.
// Free for personal use and commercial trial
// Commercial use requires per-user licenses available from https://duplicacy.com
//
// Fork addition (not upstream): restore random files from revisions, and check them.

package duplicacy

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// RestoreTestOptions controls RestoreTestRevision.
type RestoreTestOptions struct {
	Count    int    // files to sample per revision
	MaxTotal int64  // size cap of the sample, in bytes
	Seed     string // makes the picks repeatable
	WorkDir  string // where the throwaway restore folders go
	Threads  int
	Keep     bool      // keep the restored files
	Verbose  bool      // list every sampled file, not only failures
	Report   io.Writer // where the report goes, besides the log
}

// RestoreTestResult is what one revision's test found.
type RestoreTestResult struct {
	Files    int // files sampled
	Good     int // restored with the right size (and hash, checked by Restore), and not differing from the live file
	Compared int // also compared byte for byte with an unchanged live file
}

// RestoreTestRand returns a random source that depends only on the given parts, so that the same seed picks the
// same revisions and files on any machine and any duplicacy version.
func RestoreTestRand(parts ...string) *rand.Rand {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return rand.New(rand.NewSource(int64(binary.BigEndian.Uint64(sum[:8]))))
}

// RestoreTestPickRevisions picks n revisions: the latest, then the oldest, then random others in between.
func RestoreTestPickRevisions(snapshotID string, revisions []int, n int, seed string) []int {
	if len(revisions) == 0 || n <= 0 {
		return nil
	}
	sorted := append([]int(nil), revisions...)
	sort.Ints(sorted)
	picked := []int{sorted[len(sorted)-1]}
	if n > 1 && len(sorted) > 1 {
		picked = append(picked, sorted[0])
	}
	if len(sorted) > 2 {
		middle := sorted[1 : len(sorted)-1]
		r := RestoreTestRand(snapshotID, seed)
		for _, i := range r.Perm(len(middle)) {
			if len(picked) >= n {
				break
			}
			picked = append(picked, middle[i])
		}
	}
	sort.Ints(picked)
	return picked
}

type restoreTestFile struct {
	path string
	size int64
	time int64
}

func restoreTestSameFile(a, b string) (bool, error) {
	fa, err := os.Open(a)
	if err != nil {
		return false, err
	}
	defer fa.Close()
	fb, err := os.Open(b)
	if err != nil {
		return false, err
	}
	defer fb.Close()
	bufA, bufB := make([]byte, 1<<20), make([]byte, 1<<20)
	for {
		na, errA := io.ReadFull(fa, bufA)
		nb, errB := io.ReadFull(fb, bufB)
		if na != nb || !bytes.Equal(bufA[:na], bufB[:nb]) {
			return false, nil
		}
		if errA == io.EOF || errA == io.ErrUnexpectedEOF {
			return errB == io.EOF || errB == io.ErrUnexpectedEOF, nil
		}
		if errA != nil {
			return false, errA
		}
		if errB != nil {
			return false, errB
		}
	}
}

// RestoreTestRevision restores a random sample of files from one revision of snapshotID into a new folder under
// options.WorkDir, and checks them: Restore verifies each file against its hash in the snapshot; then each file's
// size is checked, and if liveRoot is set and the live file there still has the snapshot's size and modification
// time, the two are compared byte for byte. The folder is deleted afterwards unless options.Keep.
func (manager *BackupManager) RestoreTestRevision(snapshotID string, revision int, liveRoot string,
	options RestoreTestOptions) (result RestoreTestResult, ok bool) {

	report := func(format string, args ...interface{}) {
		line := fmt.Sprintf(format, args...)
		LOG_INFO("RESTORE_TEST", "%s", line)
		if options.Report != nil {
			fmt.Fprintln(options.Report, line)
		}
	}

	// Restore and the snapshot download use manager.snapshotID.
	savedID := manager.snapshotID
	manager.snapshotID = snapshotID
	defer func() { manager.snapshotID = savedID }()

	snapshotManager := manager.SnapshotManager
	snapshot := snapshotManager.DownloadSnapshot(snapshotID, revision)
	if snapshot == nil {
		report("  r%d: FAILED to download the snapshot", revision)
		return result, false
	}
	if !snapshotManager.DownloadSnapshotSequences(snapshot) {
		report("  r%d: FAILED to load the snapshot's chunk lists", revision)
		return result, false
	}
	var files []restoreTestFile
	snapshotManager.CreateChunkOperator(false, false, options.Threads, false)
	snapshot.ListRemoteFiles(manager.config, snapshotManager.chunkOperator, func(entry *Entry) bool {
		if entry.IsFile() && entry.Size > 0 {
			files = append(files, restoreTestFile{entry.Path, entry.Size, entry.Time})
		}
		return true
	})
	snapshotManager.chunkOperator.Stop()
	snapshotManager.chunkOperator = nil
	if len(files) == 0 {
		report("  r%d: no non-empty files, nothing to test", revision)
		return result, true
	}

	r := RestoreTestRand(snapshotID, fmt.Sprintf("%d", revision), options.Seed)
	r.Shuffle(len(files), func(i, j int) { files[i], files[j] = files[j], files[i] })
	var sample []restoreTestFile
	var total int64
	for _, file := range files {
		if len(sample) == options.Count {
			break
		}
		if total+file.size <= options.MaxTotal {
			sample = append(sample, file)
			total += file.size
		}
	}
	sort.Slice(sample, func(i, j int) bool { return sample[i].path < sample[j].path })

	top, err := os.MkdirTemp(options.WorkDir, fmt.Sprintf("%s-%d-", snapshotID, revision))
	if err != nil {
		report("  r%d: FAILED to create a restore folder under %s: %v", revision, options.WorkDir, err)
		return result, false
	}
	if !options.Keep {
		defer os.RemoveAll(top)
	}

	var patterns []string
	for _, file := range sample {
		patterns = append(patterns, "i:^"+regexp.QuoteMeta(file.path)+"$") // every path character literal
	}
	patterns = ProcessFilterLines(patterns, make([]string, 0)) // compiles the i: regexes, as the restore command does
	started := time.Now()
	failedFiles := manager.Restore(top, revision, true, false, options.Threads, false, false, false, false, patterns,
		true)
	elapsed := time.Since(started)

	result.Files = len(sample)
	var lines []string
	for _, file := range sample {
		restored := filepath.Join(top, file.path)
		status := ""
		info, err := os.Stat(restored)
		switch {
		case err != nil:
			status = "MISSING from the restore"
		case info.Size() != file.size:
			status = fmt.Sprintf("WRONG SIZE (%d)", info.Size())
		default:
			status = "ok"
			result.Good++
			if liveRoot != "" {
				live := filepath.Join(liveRoot, file.path)
				if liveInfo, err := os.Stat(live); err == nil && liveInfo.Mode().IsRegular() &&
					liveInfo.Size() == file.size && liveInfo.ModTime().Unix() == file.time {
					result.Compared++
					if same, err := restoreTestSameFile(live, restored); err != nil {
						status = fmt.Sprintf("ok, live file unreadable (%v)", err)
					} else if same {
						status = "ok, identical to live"
					} else {
						status = "DIFFERS from live (same size and time)"
						result.Good--
					}
				}
			}
		}
		lines = append(lines, fmt.Sprintf("      %9s  %s: %s", PrettySize(file.size), status, file.path))
	}

	ok = failedFiles == 0 && result.Good == result.Files
	extra := ""
	if failedFiles != 0 {
		extra = fmt.Sprintf(", restore reported %d failed files", failedFiles)
	}
	report("  r%d: %s  %d/%d files, %s, %d identical-to-live checks, restore %.0fs%s", revision,
		map[bool]string{true: "ok", false: "FAILED"}[ok], result.Good, result.Files, PrettySize(total),
		result.Compared, elapsed.Seconds(), extra)
	if options.Verbose || !ok {
		for _, line := range lines {
			report("%s", line)
		}
	}
	if options.Keep {
		report("      kept %s", top)
	}
	return result, ok
}
