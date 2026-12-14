# Changelog

Each section is used as the release notes of its version.

## v0.2.0

- Renaming a file inside its folder (`moveto`, `move`) rewrites its caption instead of uploading it again, and moving a folder moves its page with everything on it. A file moved to another folder is still uploaded there and then deleted: Notion cannot move a block from one page to another.
- `touch`, and a `sync` that finds only a newer modification time, rewrite the time in the caption instead of uploading the file again.
- The MD5 checksum of every file nclone uploads is kept in its caption (`· md5 …`). `check` compares checksums without `--download` when the other side has MD5 too, and `hashsum MD5` and `sync --checksum` work. Files uploaded by earlier versions have no checksum until they are uploaded again.
- New command `nclone backend status notion:`: checks the token, the `root_page` page and the workspace's upload limit without changing anything.
- When Notion refuses the token (401), the message says which token file was read and when it last changed, and points out a file with one more `.txt` next to it.
- `nclone version --check` now compares with the latest nclone release; it used to look at rclone's releases.
- `go install github.com/DeveloperDobby/nclone@latest` works: the module path is now `github.com/DeveloperDobby/nclone`. The `selfupdate` command is removed from every build, not only from release builds.
- Each release zip carries a build provenance attestation (`gh attestation verify FILE --repo DeveloperDobby/nclone`). Dependabot proposes updates of the GitHub Actions and Go modules used.
- Based on rclone v1.76.1, built with Go 1.26.12.

## v0.1.3

- First public release. Zips for Windows, macOS and Linux (amd64 and arm64) with `SHA256SUMS.txt`, built by GitHub Actions from the version tag.
- Based on rclone v1.76.1, built with Go 1.26.12.
