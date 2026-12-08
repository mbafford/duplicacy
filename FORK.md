# This fork

Personal fork of [gilbertchen/duplicacy](https://github.com/gilbertchen/duplicacy) with extra commands for managing
an existing storage. The storage format is unchanged: anything written here is readable by stock duplicacy.

## Branches

- `master`: the fork. Based on upstream's `v2.7.2` tag, the version fridgenas and marvin run. Each addition is its
  own commit, so they can be rebased onto a newer upstream release later.
- `upstream` remote: gilbertchen/duplicacy, for pulling releases.

**Why 2.7.2 and not 3.x:** duplicacy 3.x writes snapshots in a newer format (`version: 1`, msgpack file lists) that
2.7.2 can't read. A 3.x build that writes to this storage (a backup, or `rewrite`) would make those revisions
unreadable for every 2.7.2 client. 3.x reads the old format, so moving the fork to 3.x is a one-way upgrade:
all clients first, then rebase onto 3.x. (Until 2026-12-08, `master` was based on 3.2.3, with
`reupload-snapshot-file` only.)

## Building

2.7.2 predates Go modules; `go.mod`/`go.sum` were added here, with `github.com/gilbertchen/cli` pinned to the
revision in 2.7.2's `Gopkg.lock`.

    nix shell nixpkgs#go -c env CGO_ENABLED=0 go build -o duplicacy-fork ./duplicacy

## Releases

Binaries for Linux (x64, arm64) and macOS (x64, arm64) are on the
[releases page](https://github.com/mbafford/duplicacy/releases), built by `.github/workflows/release.yml`. To make
a release, tag the commit and push the tag:

    git tag v2.7.2-fork.N && git push origin v2.7.2-fork.N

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

**Caches.** Duplicacy trusts a snapshot file in its local snapshot cache
(`.duplicacy/cache/<storage>/snapshots/<id>/<rev>`) without comparing it to the storage. `rewrite` removes the
copy in the cache of the repository it runs from. Any other repository or machine that cached the old revision
should delete that file, or it will keep using the old file list (and `check` will report the dropped chunks as
missing once they are pruned).

History: written 2026-12-07 as a standalone tool to remove Google Takeout archives from 39 revisions of
`fridgenas-files2-archive`; ported into the CLI here. The originals from that run are in
`~/duplicacy-snapshot-originals-2026-12-07/` on fridgenas.

### `rename`: rename a snapshot ID

Planned. Being written on marvin.

## Contributing to the fork

Branch from `master`, one commit per command, add a section above, and open a PR against `master` on the fork.
The README commit is kept last on `master`: put new commits below it (`git rebase` so it ends up on top again).
Keep the storage format untouched, add a dry run for anything that writes, and save originals before changing
anything in the storage.
