# Changelog

Each section is used as the release notes of its version.

## v0.1.3

- First public release. Zips for Windows, macOS and Linux (amd64 and arm64) with `SHA256SUMS.txt`, built by GitHub Actions from the version tag.
- Built with Go 1.26.12, which has the Go security fixes released since Go 1.26.0 (used for v0.1.2).
- No change in how nclone works compared with v0.1.2.

## v0.1.2

- The program is now called nclone. `nclone version` prints `nclone v0.1.2 (rclone v1.76.1)` and usage lines say nclone. The configuration file is still rclone's `rclone.conf`.
- In `nclone config`, the help of the `token` option (typing the token itself) shows where to get a token: a connection token at https://app.notion.com/developers/connections or a personal access token at https://www.notion.so/developers/tokens. The help of `token_file` says to leave it empty to type the token in the next option.
- Removed the `selfupdate` command, which would replace nclone with plain rclone.

## v0.1.1

Test build, named rclone-notion.

- A value that looks like a token is never shown in messages. A token given as `token_file` or `root_page` stops nclone before anything is sent.
- A file path given as the token is reported before anything is sent.
- `config redacted` also hides `token_file` and `root_page`.
- Quotes around `token_file`, `token` and `root_page` are removed.
- A token file that can't be read is reported with its path, and with a hint when the path is not a full path.

## v0.1.0

Test build, named rclone-notion. First version.
