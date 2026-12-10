# This fork

Personal fork of [gilbertchen/duplicacy](https://github.com/gilbertchen/duplicacy) with extra commands for managing
an existing storage. The storage format is upstream's: anything written here is readable by stock duplicacy 3.x.

## Branches

- `v3`: the fork on upstream **v3.3.1**. Each addition is its own commit, so they can be rebased onto later
  upstream releases. Released as `v3.3.1-fork.N`.
- `master`: the same additions on upstream v2.7.2 (`v2.7.2-fork.N` releases), for as long as any client still runs
  2.x.
- `upstream` remote: gilbertchen/duplicacy, for pulling releases.

**2.x and 3.x don't mix on one storage.** Duplicacy 3.x writes snapshots in a newer format (`version: 1`, msgpack
file lists) that 2.7.2 can't read; 3.x reads both. Once a 3.x client writes to a storage (a backup, or `rewrite`),
every client of that storage has to run 3.x. (Until 2026-12-08, `master` was based on 3.2.3, with
`reupload-snapshot-file` only.)

## Building

    nix shell nixpkgs#go -c env CGO_ENABLED=0 go build -o duplicacy-fork ./duplicacy

`go.mod` asks for a newer Go toolchain than nixpkgs may have; Go downloads it automatically (`GOTOOLCHAIN=auto`).

## Releases

Binaries for Linux (x64, arm64) and macOS (x64, arm64) are on the
[releases page](https://github.com/mbafford/duplicacy/releases), built by `.github/workflows/release.yml`. To make
a release, tag the commit and push the tag:

    git tag v3.3.1-fork.N && git push origin v3.3.1-fork.N

Linux binaries are static (no cgo). macOS binaries are built on macOS with cgo, which Keychain support needs. They
aren't signed or notarized: download them with curl, or clear the quarantine flag
(`xattr -d com.apple.quarantine <file>`) after a browser download.

## Added commands

### `reupload-snapshot-file`: restore snapshot files from the local cache

    duplicacy reupload-snapshot-file [-storage NAME]

For a storage whose snapshot files were deleted while copies are still in the local snapshot cache
(`.duplicacy/cache/<storage>/snapshots/<id>/`, kept decrypted): encrypts each cached revision of the repository's
snapshot ID that is missing from the storage, and uploads it to `snapshots/<id>/<revision>`. Revisions already in
the storage are skipped. Only works for encrypted storages, and only for network storages (local ones have no
snapshot cache). The chunks the snapshots reference must still exist.

Written in August 2024, after the snapshot files on Wasabi were deleted by mistake. Back up the `snapshots` folder
in both the cache and the storage before running it.

### `rewrite`: drop paths from existing revisions

    duplicacy rewrite [-storage NAME] [-id ID] -r REV [-r REV|-r A-B ...] -exclude PREFIX [-exclude ...] \
        [-backup-dir DIR -apply] [-threads N]

For each revision, removes every entry whose path starts with one of the prefixes, keeps only the chunks the
remaining files still use, and re-uploads the snapshot through duplicacy's own `UploadSnapshot`. File contents are
never touched: only the snapshot's metadata and the snapshot file are rewritten. The chunks only the dropped files
used become unreferenced, and the next `prune -exhaustive` collects them.

- Dry run unless `-apply`. The dry run prints what would be dropped and builds the new metadata, but writes nothing.
- With `-apply`, `-backup-dir` is required: the original encrypted snapshot file is saved to
  `DIR/<id>/<revision>` first (an existing backup is never overwritten). To undo, upload that file back to
  `snapshots/<id>/<revision>`. This only works until a prune deletes the dropped chunks.
- Checks before writing: the original and rewritten snapshots both pass `CheckSnapshot`, and every kept file's
  content (chunk, start, end) is unchanged. After writing, the snapshot file is downloaded fresh from the storage,
  its metadata chunks must exist, and the reloaded snapshot must match entry for entry.
- Stops at the first failing revision.
- Run it while nothing else is pruning this storage.
- The rewritten revision is written in the 3.x format (`version: 1`), whatever format it had: afterwards only 3.x
  can read it. 3.x lists old-format files sorted by name and normalizes directory sizes (-1 to 0); the verification
  accounts for both.
- `-id` may name any ID, not only the repository's own (before 2026-12-08 the result was written under the
  repository's ID; fixed in v2.7.2-fork.3 and here).
- Needs a storage that overwrites on upload, like S3 (Wasabi). The sftp backend, and probably the local one, keeps
  an existing file and reports success; `rewrite` then stops with "the snapshot file in the storage is unchanged".

**Caches.** Duplicacy trusts a snapshot file in its local snapshot cache
(`.duplicacy/cache/<storage>/snapshots/<id>/<rev>`) without comparing it to the storage. `rewrite` removes the
copy in the cache of the repository it runs from. Any other repository or machine that cached the old revision
should delete that file, or it will keep using the old file list (and `check` will report the dropped chunks as
missing once they are pruned).

History: written 2026-12-07 as a standalone tool to remove Google Takeout archives from 39 revisions of
`fridgenas-files2-archive`; ported into the CLI here. The originals from that run are in
`~/duplicacy-snapshot-originals-2026-12-07/` on fridgenas.

### `rename`: rename a snapshot ID or renumber its revisions

    duplicacy rename [-storage NAME] [-id OLD] [-to NEW] [-offset N] [-r REV|-r A-B ...] \
        [-backup-dir DIR -apply]

Moves revisions of `OLD` (default: the repository's ID) to `NEW`, adding `N` to each revision number. Without `-r`,
every revision moves. With `-to` left out, it renumbers within the same ID. Uses:

- Rename an ID: `rename -id margin-users-mbafford -to marvin-users-mbafford`.
- Merge two IDs into one history: first move the current revisions out of the way
  (`rename -id marvin-mbafford -offset 10201`), then bring the old ones in (`rename -id marvin-users-mbafford
  -to marvin-mbafford`). That keeps revision order the same as date order, which matters: a backup builds on the
  highest revision.

A snapshot file is encrypted with a key derived from its own path (`snapshots/<id>/<revision>`), and its JSON
records the ID and revision, so a plain copy in the storage doesn't work. `rename` decrypts each file under the old
path, changes only `id` and `revision`, and re-encrypts it under the new path. No chunk is touched, so it is
fast regardless of the snapshot's size.

- Dry run unless `-apply`. The dry run reads, decrypts and parses every file it would move, and prints the plan.
- The whole plan is checked before anything is written: every revision must exist, and no target may be occupied.
  Within one ID, moves are ordered so a revision can take a number another one is vacating (highest first for a
  positive offset).
- With `-apply`, `-backup-dir` is required: the original encrypted file is saved to `DIR/<old id>/<revision>`
  first (an existing backup must be identical). To undo, upload it back to `snapshots/<old id>/<revision>`.
- Per revision: write the new file (after checking the path is still free), download it fresh from the storage,
  decrypt it under the new path, and require the same bytes as written, the new ID and revision, the original's
  start time and file/chunk/length sequences, and every metadata chunk present. Only then is the original
  deleted.
- Stops at the first failing revision. Revisions already moved stay moved and verified.
- Run it while nothing backs up to either ID or prunes the storage.

**Caches.** Duplicacy trusts a cached snapshot file (`.duplicacy/cache/<storage>/snapshots/<id>/<rev>`) without
comparing it with the storage. After a renumber or merge, a stale cached file can sit at a path that now holds a
different revision: `list` then shows the wrong backup, and an exhaustive prune could delete chunks only the real
revision uses. `rename` removes the cached copies at both the old and the new path in the repository it runs from.
**Every other machine must delete its cached `snapshots/<old id>/` and `snapshots/<new id>/` before its next
`list`, `check` or `prune`.**

**After renaming the ID a repository backs up as,** change `id` in that repository's `.duplicacy/preferences`, or
its next backup starts a new history under the old ID.

History: written 2026-12-07/08 on marvin as a standalone tool to rename `margin-users-mbafford` to
`marvin-users-mbafford`, then to merge that into `marvin-mbafford` (current revisions renumbered +10201). The
originals from those runs are in `~/.duplicacy-util/` on marvin (`renamed-margin-users-mbafford-originals/`,
`renumbered-marvin-mbafford-originals/`, `merged-marvin-users-mbafford-originals/`). The standalone tool bypassed
the snapshot cache, which is how the stale-cache problem above showed up.

### `restore-test`: restore random files and check them

    duplicacy restore-test [-storage NAME] [-all | -id ID ...] [-revisions 3] [-count 20] [-max-total 1G] \
        [-seed S] [-work DIR] [-r REV ... -live DIR] [-verbose] [-keep]

For each snapshot ID (`-all`: every ID in the storage; default: the repository's), picks `-revisions` revisions (the
latest, the oldest, then random others), and from each restores `-count` random non-empty files (within `-max-total`) into a
fresh folder under `-work` (default: the system temp folder). Read-only for the storage.

- Restore itself verifies every file against its hash in the snapshot. Then each file's size is checked, and where
  the live file (the folder this machine backs the ID up from, from the preferences, or `-live`) still has the
  snapshot's size and modification time, the two are compared byte for byte.
- Uses its own, empty snapshot cache, so every metadata and file chunk really comes from the storage.
- `-seed` repeats the same picks: the same revisions and files on any machine and with any version of this command.
- The report goes to the screen and to `report.txt` in the run folder; restored files and the test's cache are
  deleted afterwards unless `-keep`. Exits non-zero if any file failed.

## Changed behaviour

### `restore` requires `-to DIR`

    duplicacy restore -r REV -to /files2/archive/rescue [-storage NAME] [-- PATTERN ...]   # a separate copy
    duplicacy restore -r REV -to . [-overwrite] ...                                     # over the live files

Upstream `restore` always writes into the repository it runs in, at the snapshot's paths, so the only way to get a
copy of old files was a scratch repository (with a copy of the preferences, and so the password), and running it
from the wrong folder put old files back among the live ones: deleted files reappear, and with `-overwrite` newer
versions are replaced. For fridgenas, where every repository's preferences live in `~/.duplicacy`, that folder is
`~` for fridgenas-home and the live `/files2/*` folder for the others.

So `restore` here refuses to run (`RESTORE_NO_DESTINATION`, exit 100) unless `-to` says where the files go. Files
land at their relative paths under it (`~/.claude/x` comes back as `<dir>/.claude/x`); the folder and its parents
are created if missing, and a relative path is taken from the current directory. To restore over the live files,
name the repository: `-to .` from inside it, or its path. Patterns, `-overwrite`, `-delete` and the rest apply to
the destination, as upstream. A restore leaves an empty `.duplicacy` folder in the destination.

Upstream duplicacy has no `-to` and always restores into the current repository.

## Contributing to the fork

Branch from `v3`, one commit per command, add a section above, and open a PR against `v3` on the fork.
The README commit is kept last on the branch: put new commits below it (`git rebase` so it ends up on top again).
Keep the storage format untouched, add a dry run for anything that writes, and save originals before changing
anything in the storage.
