# duplicacy (fork)

This is a fork of **[Duplicacy](https://github.com/gilbertchen/duplicacy)**, the lock-free deduplication cloud
backup tool, for my own personal use. If you want to use Duplicacy, I recommend the
[official release](https://github.com/gilbertchen/duplicacy/releases). Its documentation is in the
[original repository](https://github.com/gilbertchen/duplicacy#readme) and its
[wiki](https://github.com/gilbertchen/duplicacy/wiki).

The fork adds commands for repairing and maintaining an existing storage. It doesn't change the storage format:
everything it writes can be read by stock duplicacy 2.7.2 and later.

## What this fork adds

| Command | What it does | Status |
|---|---|---|
| `reupload-snapshot-file` | Re-encrypts snapshot files from the local cache and uploads the ones missing from the storage, for recovering from deleted snapshot files. | Done |
| `rewrite` | Rewrites existing revisions without the given paths, so a later `prune -exhaustive` can delete the chunks only those paths used. Dry run by default; saves the original snapshot files first; verifies against the storage afterwards. | Done |
| `rename` | Renames a snapshot ID or renumbers its revisions, re-encrypting each snapshot file under its new path; can merge two IDs into one history. Dry run by default; saves the original snapshot files first; verifies against the storage before deleting the originals. | Done |

Also changed: `go.mod`/`go.sum` were added so it builds with Go modules (upstream 2.7.2 used dep).

Binaries for Linux and macOS are on the **[releases page](https://github.com/mbafford/duplicacy/releases)**.
Usage, background, and how to build and contribute are in **[FORK.md](FORK.md)**.

## Version

`master` is based on upstream **v2.7.2**, not the current 3.x. Duplicacy 3.x writes snapshots in a format 2.7.2
can't read, and the machines backing up to my storage run 2.7.2. Each addition is a separate commit, so they can be
rebased onto 3.x once every client has moved.

This README is kept as the last commit on `master`.

## License

Same as upstream: see [LICENSE.md](LICENSE.md). Free for personal use. Commercial use requires licenses from
[duplicacy.com](https://duplicacy.com).
