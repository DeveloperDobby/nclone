# nclone

**rclone with a Notion backend.** nclone copies and syncs files between any storage that rclone supports (Google Drive, OneDrive, Dropbox, S3, your own disk and many more) and Notion pages, where the files are kept as file attachments.

```
nclone copy gdrive:Reports notion:Inbox --max-size 5Mi --min-size 1b -v
```

English | [한국어](README.ko.md)

> [!IMPORTANT]
> **Disclaimer**
>
> - nclone is an **unofficial fork of [rclone](https://github.com/rclone/rclone)**: rclone with one extra backend, `notion`. It is not affiliated with, endorsed by or supported by the rclone project or its maintainers. Please report problems with nclone here, not to rclone.
> - nclone is inspired by [bclone](https://github.com/gulp79/bclone), another unofficial rclone fork that adds backends. It is not affiliated with bclone.
> - nclone is a **personal project** and has **nothing to do with Notion Labs, Inc.** It is not made, endorsed, sponsored or supported by Notion. "Notion" is a trademark of Notion Labs, Inc. and is used here only to name the service nclone connects to. nclone uses Notion's public API with a token that you create, and your use of Notion stays subject to Notion's terms.
> - nclone comes **without any warranty** (see [LICENSE](LICENSE)). Try it on a new, empty page first, and keep your own copies of important files.

## Install

Download the zip for your system from [Releases](../../releases/latest), unzip it, and run nclone from a terminal. There is no installer.

| System | File |
|---|---|
| Windows (most PCs) | `nclone-vX.Y.Z-windows-amd64.zip` |
| Windows on ARM | `nclone-vX.Y.Z-windows-arm64.zip` |
| macOS, Apple silicon | `nclone-vX.Y.Z-darwin-arm64.zip` |
| macOS, Intel | `nclone-vX.Y.Z-darwin-amd64.zip` |
| Linux, x86-64 | `nclone-vX.Y.Z-linux-amd64.zip` |
| Linux, ARM64 | `nclone-vX.Y.Z-linux-arm64.zip` |

```
nclone version
```

prints `nclone vX.Y.Z (rclone v1.76.1)` followed by details of your system.

- **Windows:** open Command Prompt in the folder that holds `nclone.exe` and type `nclone ...` (in PowerShell, `.\nclone ...`), or add the folder to your PATH. The program is not code-signed, so if SmartScreen stops it, choose *More info*, then *Run anyway*.
- **macOS:** the program is not signed, so macOS may refuse to run it. Run `xattr -d com.apple.quarantine nclone` once in its folder.
- **Linux and macOS:** run it as `./nclone` or put it on your PATH.
- **Checking the download:** the release page has `SHA256SUMS.txt`. Compare it with `certutil -hashfile FILE SHA256` (Windows), `shasum -a 256 FILE` (macOS) or `sha256sum FILE` (Linux). Each zip also has a build provenance attestation, which shows that it was built from this repository by its release workflow. With the [GitHub CLI](https://cli.github.com/): `gh attestation verify FILE --repo DeveloperDobby/nclone`.
- **With Go:** `go install github.com/DeveloperDobby/nclone@latest` builds and installs the latest release.

nclone reads and writes rclone's configuration file, `rclone.conf`, so remotes you made with rclone are there in nclone too. `nclone config file` shows where the file is.

## Quick start

### 1. Get a Notion token

Choose one kind of token:

| Token | Where to get it | What it can reach |
|---|---|---|
| **Connection token** (recommended) | <https://app.notion.com/developers/connections>: create or open a connection, open its **Configuration** tab and copy the **API token** | Only the pages you add the connection to |
| **Personal access token** | <https://www.notion.so/developers/tokens>: **New token**, then copy it (it is shown only once) | Every page you can see |

With a connection token, two more steps:

- In the connection's **Configuration** tab, turn on the content capabilities **Read**, **Update** and **Insert**. Update is needed to replace and delete files.
- Open the Notion page you want to use as the top folder, open its **•••** menu, **Connections**, and add your connection (or add the page in the connection's **Content access** tab). Pages inside that page are included.

If a token is ever exposed, refresh it on the same page (connection token) or delete it and make a new one (personal access token).

### 2. Put the token in a file

Save the token, and nothing else, in a text file, for example `C:\Users\me\notion_token.txt` or `~/.config/nclone/notion_token.txt`. Keep this file out of the folders you copy to Notion.

### 3. Create a remote

Copy the link of the page that will be the top folder (page menu, **Copy link**), then run:

```
nclone config create notion notion token_file "C:\Users\me\notion_token.txt" root_page "https://www.notion.so/My-page-0123456789abcdef0123456789abcdef"
```

This creates a remote named `notion`. `token_file` takes the **full path of the file**, not the token.

You can also answer questions instead: run `nclone config`, choose `n` (new remote), enter a name, enter `notion` as the storage type, and give the file path at `token_file>`. To type the token itself, press Enter at `token_file>`: the next question, `token>`, says where to get a token, with both links above. A token typed there is stored in `rclone.conf` as plain text.

### 4. Try it

```
nclone lsf notion:
nclone copy ./my-folder notion:Test -v
nclone lsl notion:Test
nclone check ./my-folder notion:Test --download
```

`lsf` lists the top page (nothing, for a new page). `copy` uploads the folder into a page named "Test", which it creates. `lsl` shows the names, sizes and times of the uploaded files, and `check --download` compares their contents with the originals. In Notion you will see the page "Test" with the files attached.

## How Notion pages appear

| In Notion | In nclone |
|---|---|
| The page set as `root_page` | The top folder, `notion:` |
| Pages inside it | Folders, named after the page titles |
| File, image, video, audio and PDF blocks stored by Notion, directly on a page | Files |
| Text, tables, databases, linked (external) files, blocks inside other blocks | Not shown, and never changed |

Every file nclone uploads gets a caption such as `report v2.pdf · 3000 bytes · 2026-12-10T12:05:05Z · md5 9e107d9d372bb6826bd81d3542a419d6`. Notion renames uploaded files and does not report their size, modification time or checksum, so nclone keeps these in the caption (files uploaded before v0.2.0 have no `md5` part). **Do not edit these captions**: a file whose caption was changed is listed under Notion's name, with an unknown size.

## Everyday use

```
# Copy new and changed files (files already there are skipped)
nclone copy gdrive:Reports notion:Inbox --max-size 5Mi --min-size 1b --include-from notion-types.txt --ignore-case -v

# Make the Notion side match the source: files removed from the source go to Notion's trash
nclone sync gdrive:Reports notion:Inbox --max-size 5Mi --min-size 1b --include-from notion-types.txt --ignore-case --dry-run
nclone sync gdrive:Reports notion:Inbox --max-size 5Mi --min-size 1b --include-from notion-types.txt --ignore-case -v

# List, download, compare
nclone lsl notion:Inbox
nclone copy notion:Inbox ./downloaded
nclone check gdrive:Reports notion:Inbox                # compares MD5 checksums, downloads nothing
nclone check onedrive:Reports notion:Inbox --download   # a source without MD5: compares contents

# Rename or move inside Notion: nothing is uploaded again
nclone moveto "notion:Inbox/report v1.pdf" "notion:Inbox/report final.pdf"
nclone moveto notion:Inbox/2026 notion:Archive/2026
```

- `--max-size 5Mi`: free workspaces accept files up to 5 MiB, paid plans up to 5 GiB. Leave it out on a paid plan.
- `--min-size 1b`: Notion does not accept empty files.
- `--include-from notion-types.txt --ignore-case`: only the file types that Notion accepts. `notion-types.txt` comes in the zip.
- `--dry-run` shows what would change without changing anything. Use it before the first `sync`.
- The exit code is 0 when everything was transferred; any other code means that some files failed. To run a copy on a schedule, use Task Scheduler (Windows), cron (Linux) or launchd (macOS).

Every other rclone command and flag works as described in the [rclone documentation](https://rclone.org/docs/). The help texts inside nclone come from rclone and show `rclone` in their examples: type `nclone` instead.

## Good to know

- **Files that Notion won't take** fail one by one while the rest go on: files over the workspace limit, empty files, types that Notion refuses (for example `.hwp`, `.exe` or files without an extension), names too long to fit in a caption, and any file that contains the token nclone is using.
- **Comparing files.** `copy` and `sync` treat files with the same size and modification time (to the second) as equal. nclone also keeps the MD5 checksum of each file it uploads in the caption, so `check` and `sync --checksum` compare checksums without downloading, when the other side has MD5 too (your disk, Google Drive, S3 and others). With other sources, for files uploaded before v0.2.0, and for a file replaced inside Notion by hand (its old caption stays), use `check --download`.
- **Replacing and deleting.** A changed file is uploaded as a new block first, and the old block goes to Notion's trash only after that. Every delete moves blocks to Notion's trash, where you can restore them.
- **Renaming, moving and new times.** Renaming a file inside its folder, or giving it a new modification time (`touch`, or a `sync` that finds only a newer time), rewrites its caption: the file is not uploaded again. Moving a folder moves its page with everything on it. A file moved to another folder is uploaded there and then deleted, because Notion cannot move a block from one page to another.
- **Folders.** `rmdir` removes only pages that have no blocks at all. The `root_page` page is never removed. `purge` deletes the files and then the empty pages.
- **Same names.** When a page has several attachments with the same name, all are listed and the topmost is used when that name is looked up. Of pages with the same title, the first is used.
- **Files attached in Notion by hand** have no caption: they are listed under Notion's name with size -1, and you can download them.
- **Speed.** Notion's API allows about 3 requests per second, so nclone waits at least 0.34 s between calls; a small file takes about 1.5 s. When Notion asks it to slow down (429), it waits as long as Notion says.
- **Memory.** Files up to 20 MB are held in memory whole, larger files one 10 MiB part at a time, for each transfer running at once (`--transfers`, 4 by default).
- **Not available:** copying inside Notion on the server, moving a file to another page on the server (nclone uploads it again instead), and public links. `mount`, `serve` and `dedupe` have not been tested.
- **Updating.** `nclone version --check` shows whether a newer nclone release exists. There is no `selfupdate` command, because rclone's selfupdate would replace nclone with plain rclone. To update, download the new release and replace the program.
- **nclone and rclone side by side.** Both use the same `rclone.conf`, but plain rclone cannot use a `notion` remote (`didn't find backend called "notion"`). Use nclone for it.

## Options

| Option | Default | Meaning |
|---|---|---|
| `token_file` | | Full path of a text file that holds only the token. Recommended. Quotes around the path are removed. |
| `token` | | The token itself, when you don't use `token_file`. Its help in `nclone config` says where to get a token. Stored in `rclone.conf` as plain text. |
| `root_page` | | Link or ID of the page used as the top folder. |
| `chunk_size` | `10Mi` | Part size for files sent in parts (5Mi to 19Mi). |
| `upload_cutoff` | `20000000` bytes | Files larger than this are sent in parts. This is also the largest value allowed. |
| `min_sleep` | `340ms` | Minimum time between API calls. |
| `notion_version` | `2026-03-11` | Value of the `Notion-Version` header. |
| `api_url` | `https://api.notion.com` | Base URL of the API, for testing. |
| `encoding` | `Del,Ctl,LeftSpace,RightSpace,InvalidUtf8` | Characters that are replaced in names. |

Change an option with `nclone config update notion OPTION VALUE`, or for one command with a flag such as `--notion-chunk-size 5Mi`. `nclone help backend notion` describes them all.

## Keeping the token safe

- With `token_file`, the token is neither in `rclone.conf` nor on the screen.
- If the token is typed into `token_file` or `root_page` by mistake, nclone stops without showing it and without contacting Notion. The token is then stored in `rclone.conf`: create the remote again, and make a new token if it was ever shown or pasted anywhere.
- `nclone config show` and the `nclone config` screens show options as they are stored. To show your setup to someone, use `nclone config redacted`, which hides `token`, `token_file` and `root_page`.
- nclone never uploads a file that contains the token it is using (it looks for the token in UTF-8 and UTF-16).

## Troubleshooting

`nclone backend status notion:` checks the token, the `root_page` page and the workspace's upload limit without changing anything in Notion. It never shows the token. `"ok": true` with an empty `"problems"` list means that all of these work.

| Message or symptom | What to do |
|---|---|
| `can't read token_file "…"` | There is no file at that path. Check the path shown (drive letter and colon, every backslash). nclone also says so when the path is not a full path. If you moved the file: `nclone config update notion token_file NEW_PATH`. |
| `token_file must be the path of a text file …` | The token itself was given as `token_file`. Put the token in a file and give the path of that file. |
| `the Notion token was rejected (401)` | The token is not valid: it was refreshed or deleted, or only part of it was copied. The message names the token file and when it last changed, and points out a file with one more `.txt` next to it: with extensions hidden, Windows saves `notion_token.txt` as `notion_token.txt.txt`. Put a freshly copied token in the file that `token_file` names, or point `token_file` at the right file: `nclone config update notion token_file NEW_PATH`. |
| `is the page shared with the connection?` (404) | The token works, but the page has not been added to the connection: page **•••** menu, **Connections**. |
| `both token and token_file are set` | Keep only one of them. |
| The output mentions `Local file system at …` | The remote name in the command is not your Notion remote. |
| `didn't find backend called "notion"` | Plain rclone was used. Run nclone. |
| A copy seems stuck in a Windows console | Clicking in the window pauses its output (Quick Edit mode). Press Esc or Enter. |

## Building from source

You need Go. `go.mod` names the Go version used for releases, and Go downloads it by itself (`GOTOOLCHAIN=auto`, the default).

```
go install github.com/DeveloperDobby/nclone@latest
```

or, in a copy of this repository:

```
go test ./...
go build -trimpath -tags noselfupdate -o nclone .
```

Release builds use `-tags noselfupdate`, which leaves out rclone's selfupdate command; nclone also removes that command from any other build. `bash scripts/build-release.sh v1.2.3` builds the release zips for every platform into `dist/`.

## License

MIT, see [LICENSE](LICENSE). nclone contains rclone, which is also MIT-licensed (Copyright (C) 2012 by Nick Craig-Wood); see [NOTICE](NOTICE).
