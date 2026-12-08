# duplicacy (fork)

This is a fork of **[Duplicacy](https://github.com/gilbertchen/duplicacy)**, the lock-free deduplication cloud
backup tool, for my own personal use. If you want to use Duplicacy, I recommend the
[official release](https://github.com/gilbertchen/duplicacy/releases). Its documentation is in the
[original repository](https://github.com/gilbertchen/duplicacy#readme) and its
[wiki](https://github.com/gilbertchen/duplicacy/wiki).

The fork adds commands for repairing and maintaining an existing storage. It doesn't change the storage format:
everything it writes can be read by stock duplicacy 3.x.

## What this fork adds

| Command | What it does | Status |
|---|---|---|
| `reupload-snapshot-file` | Re-encrypts snapshot files from the local cache and uploads the ones missing from the storage, for recovering from deleted snapshot files. | Done |
| `rewrite` | Rewrites existing revisions without the given paths, so a later `prune -exhaustive` can delete the chunks only those paths used. Dry run by default; saves the original snapshot files first; verifies against the storage afterwards. | Done |
| `rename` | Renames a snapshot ID or renumbers its revisions, re-encrypting each snapshot file under its new path; can merge two IDs into one history. Dry run by default; saves the original snapshot files first; verifies against the storage before deleting the originals. | Done |
| `restore-test` | Restores random files from random revisions of every snapshot ID into a temp folder and checks them: hash, size, and byte for byte against live files unchanged since the backup. Read-only for the storage. | Done |
| `restore -to DIR` | Restores into another directory instead of the repository. `restore` also refuses to write into your home directory (`-allow-home` overrides), so a whole-home repository can't restore over live files by accident. | Done |

Binaries for Linux and macOS are on the **[releases page](https://github.com/mbafford/duplicacy/releases)**.
Usage, background, and how to build and contribute are in **[FORK.md](FORK.md)**.

## Version

This branch, `v3`, is based on upstream **v3.3.1**. `master` carries the same additions on v2.7.2, for clients
that haven't moved to 3.x yet: 3.x writes snapshots in a format 2.7.2 can't read, so every client of a storage has
to move together. Each addition is a separate commit, so they can be rebased onto later upstream releases.

This README is kept as the last commit on the branch.

## License

Same as upstream: see [LICENSE.md](LICENSE.md). Free for personal use. Commercial use requires licenses from
[duplicacy.com](https://duplicacy.com).
