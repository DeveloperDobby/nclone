#!/usr/bin/env bash
# End-to-end check of a built nclone binary against the stand-alone Notion mock
# (cmd/notionmock): copy, sync, download, check, move, delete, setup mistakes,
# the program name, and the token help in "nclone config".
#
# Usage: BIN=path/to/nclone MOCK=path/to/notionmock WANT_VERSION=v1.2.3 bash scripts/e2e.sh
#   WANT_RCLONE  rclone version nclone is built on (default: the one in go.mod)
#   TYPES        file type list (default: notion-types.txt next to this folder)
# Needs bash, curl, python3, iconv and GNU grep. Prints PASS or FAIL for each
# check and exits with 1 if any check failed.
# shellcheck disable=SC2154 # inspect, token, root_page and api_url come from the mock's output
set -u
: "${BIN:?set BIN to the nclone binary}" "${MOCK:?set MOCK to the notionmock binary}" "${WANT_VERSION:?set WANT_VERSION, for example v1.2.3}"
HERE=$(cd "$(dirname "$0")/.." && pwd)
WANT_RCLONE=${WANT_RCLONE:-$(cd "$HERE" && go list -m -f '{{.Version}}' github.com/rclone/rclone)}
[ -n "$WANT_RCLONE" ] || { echo "set WANT_RCLONE, for example v1.76.1" >&2; exit 2; }
TYPES=${TYPES:-$HERE/notion-types.txt}
W=$(mktemp -d "${TMPDIR:-/tmp}/nclone-e2e.XXXXXX")
fail=0
ok()   { echo "  PASS: $*"; }
bad()  { echo "  FAIL: $*"; fail=1; }
check(){ if eval "$1"; then ok "$2"; else bad "$2"; fi; }

"$MOCK" -max-upload $((5*1024*1024)) > "$W/mock.out" 2>"$W/mock.err" &
MOCKPID=$!
trap 'kill $MOCKPID 2>/dev/null' EXIT
for _ in $(seq 50); do grep -q '^inspect=' "$W/mock.out" 2>/dev/null && break; sleep 0.1; done
# The mock prints inspect=, token=, root_page= and api_url= for the lines below.
# shellcheck source=/dev/null
. "$W/mock.out"
export RCLONE_CONFIG="$W/rclone.conf"; : > "$RCLONE_CONFIG"
mkdir -p "$W/secret"; printf '%s\r\n' "$token" > "$W/secret/notion_token.txt"     # as Notepad would leave it
export RCLONE_CONFIG_N_TYPE=notion RCLONE_CONFIG_N_TOKEN_FILE="$W/secret/notion_token.txt" RCLONE_CONFIG_N_ROOT_PAGE="$root_page" RCLONE_CONFIG_N_API_URL="$api_url"
tree() { curl -s "$inspect/tree"; }
live() { tree | python3 -c '
import json,re,sys
def walk(n, path):
    if n["in_trash"]: return
    if n["kind"]=="child_page":
        for c in n["children"]: walk(c, path+[n["title"]])
    elif n["kind"]!="paragraph":
        name = re.sub(r" · \d+ bytes · \S+Z( · md5 [0-9a-f]{32})?$", "", n["caption"])
        print("/".join(path[1:]+[name]), n.get("size"), n.get("sha256","")[:12], n["name"], sep="\t")
walk(json.load(sys.stdin), [])' | sort; }
# reqs METHOD REGEX: how many requests the mock has logged that match
reqs() { curl -s "$inspect/requests" | python3 -c '
import json,re,sys
m, p = sys.argv[1], sys.argv[2]
print(sum(1 for r in json.load(sys.stdin)["requests"] if (m == "" or r["Method"] == m) and re.search(p, r["Path"])))' "$1" "$2"; }
# blockid PATH: the ID of the block or page at a path below the root page
blockid() { tree | python3 -c '
import json,re,sys
want = sys.argv[1].split("/")
def walk(n, path):
    name = n.get("title") if n["kind"] == "child_page" else re.sub(r" · \d+ bytes · \S+Z( · md5 [0-9a-f]{32})?$", "", n.get("caption", ""))
    here = path + [name]
    if not n["in_trash"] and here[1:] == want: print(n["id"]); sys.exit(0)
    for c in n.get("children", []): walk(c, here)
walk(json.load(sys.stdin), [])' "$1"; }

echo "== 1. source files"
S="$W/src"; mkdir -p "$S/하위 폴더"
head -c 3000 /dev/urandom > "$S/보고서 최종 v2.pdf"
echo "메모 내용" > "$S/하위 폴더/메모.txt"
head -c 200000 /dev/urandom > "$S/photo.png"
head -c $((6*1024*1024)) /dev/urandom > "$S/too-big.zip"     # over the free workspace limit
echo "hwp" > "$S/문서.hwp"                                     # not a file type Notion accepts
: > "$S/empty.txt"                                             # empty
cp "$W/secret/notion_token.txt" "$S/notion_token.txt"         # the token file, left in the folder by mistake
printf 'token = %s\n' "$token" | iconv -f UTF-8 -t UTF-16 > "$S/설정 메모.txt"   # the token inside a UTF-16 note

echo "== 2. copy everything: five files must not or cannot be stored, the rest must be"
"$BIN" copy "$S" "n:받은 파일" -v > "$W/copy1.log" 2>&1; rc=$?
check "[ $rc -ne 0 ]" "exit code is non-zero when some files could not be stored (was $rc)"
check "grep -q 'larger than this Notion workspace accepts' '$W/copy1.log'" "the too large file is explained"
check "grep -q 'Notion refused this file' '$W/copy1.log'" "the unsupported file type is explained"
check "grep -q \"can't upload empty files\" '$W/copy1.log'" "the empty file is explained"
check "[ \$(grep -c 'Failed to copy: this file contains the Notion token' '$W/copy1.log') -ge 2 ]" "both files that hold the token are refused"
check "! tree | grep -q 'notion_token\|설정'" "no trace of the token files on any page"
live > "$W/live1.txt"; cat "$W/live1.txt"
check "[ \$(wc -l < '$W/live1.txt') -eq 3 ]" "exactly the three storable files are attached"
for f in "보고서 최종 v2.pdf" "photo.png" "하위 폴더/메모.txt"; do
  want=$(sha256sum "$S/$f" | cut -c1-12)
  check "grep -qP '^받은 파일/\Q$f\E\t[0-9]+\t$want\t' '$W/live1.txt'" "content of $f arrived intact"
done

"$BIN" lsf -R "$S" --files-only --include-from "$TYPES" --ignore-case > "$W/types.txt" 2>&1; rc=$?
check "[ $rc -eq 0 ] && grep -qx 'photo.png' '$W/types.txt' && grep -qx '보고서 최종 v2.pdf' '$W/types.txt' && grep -qx '하위 폴더/메모.txt' '$W/types.txt' && ! grep -q 'hwp' '$W/types.txt'" "notion-types.txt keeps the types Notion accepts and leaves out .hwp"

echo "== 3. the same copy again, leaving out what Notion cannot hold: nothing to do"
FILTER="--max-size 5Mi --min-size 1b --exclude *.hwp --exclude notion_token.txt --exclude 설정*"
"$BIN" copy "$S" "n:받은 파일" $FILTER -v > "$W/copy2.log" 2>&1; rc=$?
check "[ $rc -eq 0 ]" "exit code 0 (was $rc)"
check "grep -q 'There was nothing to transfer' '$W/copy2.log'" "nothing is transferred the second time"
live > "$W/live2.txt"
check "cmp -s '$W/live1.txt' '$W/live2.txt'" "the pages are unchanged"

echo "== 4. listing"
"$BIN" lsl "n:받은 파일" > "$W/lsl.txt" 2>&1; cat "$W/lsl.txt"
check "grep -q '     3000 .* 보고서 최종 v2.pdf' '$W/lsl.txt'" "lsl shows the original name and size"
"$BIN" lsf -R "n:" > "$W/lsf.txt" 2>&1
check "grep -qx '받은 파일/하위 폴더/메모.txt' '$W/lsf.txt'" "lsf -R walks sub pages"
mt_src=$(date -u -r "$S/photo.png" +%Y-%m-%dT%H:%M:%S)
"$BIN" lsjson "n:받은 파일/photo.png" > "$W/lsjson.txt" 2>&1
check "grep -q '\"ModTime\":\"${mt_src}Z\"' '$W/lsjson.txt'" "the modification time is kept to the second"

echo "== 5. change one file and sync: only that one is replaced"
sleep 1.1; head -c 4000 /dev/urandom > "$S/보고서 최종 v2.pdf"
curl -s "$inspect/requests" | python3 -c 'import json,sys; print(len(json.load(sys.stdin)["requests"]))' > "$W/req_before"
"$BIN" sync "$S" "n:받은 파일" $FILTER -v > "$W/sync.log" 2>&1; rc=$?
check "[ $rc -eq 0 ]" "sync exit code 0 (was $rc)"
live > "$W/live3.txt"; cat "$W/live3.txt"
check "[ \$(wc -l < '$W/live3.txt') -eq 3 ]" "still three attachments, no duplicate"
want=$(sha256sum "$S/보고서 최종 v2.pdf" | cut -c1-12)
check "grep -qP '보고서 최종 v2.pdf\t4000\t$want\t' '$W/live3.txt'" "the changed file has the new content"
check "[ \$(tree | grep -o '\"in_trash\":true' | wc -l) -eq 1 ]" "exactly one block (the old version) is in the trash"

echo "== 6. download everything back and compare"
"$BIN" copy "n:받은 파일" "$W/back" -v > "$W/back.log" 2>&1; rc=$?
check "[ $rc -eq 0 ]" "download exit code 0 (was $rc)"
for f in "보고서 최종 v2.pdf" "photo.png" "하위 폴더/메모.txt"; do
  check "cmp -s '$S/$f' '$W/back/$f'" "downloaded $f is identical"
done
"$BIN" check "$S" "n:받은 파일" $FILTER --download > "$W/check.log" 2>&1; rc=$?
check "[ $rc -eq 0 ]" "rclone check --download finds no differences (was $rc)"

echo "== 7. the token never goes to the log or to the file store"
"$BIN" lsf "n:받은 파일" -vv --dump headers,bodies > "$W/dump.log" 2>&1
"$BIN" cat "n:받은 파일/하위 폴더/메모.txt" -vv --dump headers > "$W/dump2.log" 2>&1
check "! grep -q '$token' '$W/dump.log' '$W/dump2.log' '$W/copy1.log' '$W/sync.log' '$W/back.log'" "the token is in none of the logs, even with --dump headers,bodies"
check "grep -q 'Authorization: XXXX' '$W/dump.log'" "rclone masks the header in dumps"
check "[ \$(curl -s '$inspect/requests' | python3 -c 'import json,sys; print(json.load(sys.stdin)[\"token_sent_to_file_store\"])') -eq 0 ]" "no download request carried the token"

echo "== 8. a stream of unknown size (rcat) and a move inside Notion"
echo "streamed text" | "$BIN" rcat "n:받은 파일/stream.txt" > "$W/rcat.log" 2>&1; rc=$?
check "[ $rc -eq 0 ]" "rcat exit code 0 (was $rc)"
check "[ \"\$('$BIN' cat 'n:받은 파일/stream.txt' 2>/dev/null)\" = 'streamed text' ]" "the streamed file reads back"
"$BIN" moveto "n:받은 파일/stream.txt" "n:옮긴 곳/renamed.txt" > "$W/move.log" 2>&1; rc=$?
check "[ $rc -eq 0 ]" "moveto exit code 0 (was $rc)"
live > "$W/live4.txt"
check "grep -q '^옮긴 곳/renamed.txt' '$W/live4.txt' && ! grep -q 'stream.txt' '$W/live4.txt'" "the file is at the new place only"

echo "== 9. delete, rmdir, purge; the root page stays"
"$BIN" deletefile "n:받은 파일/photo.png" > "$W/del.log" 2>&1
check "! live | grep -q 'photo.png'" "deletefile removes the attachment"
"$BIN" rmdir "n:받은 파일" > "$W/rmdir.log" 2>&1; rc=$?
check "[ $rc -ne 0 ] && grep -qi 'not empty' '$W/rmdir.log'" "rmdir refuses a page that still has content"
"$BIN" purge "n:받은 파일" > "$W/purge.log" 2>&1; rc=$?
check "[ $rc -eq 0 ]" "purge of a sub directory exit code 0 (was $rc)"
"$BIN" purge "n:옮긴 곳" > /dev/null 2>&1
check "[ -z \"\$(live)\" ]" "nothing is left"
"$BIN" lsf "n:" > "$W/lsf-end.txt" 2>&1
check "[ ! -s '$W/lsf-end.txt' ]" "the root lists as empty"
"$BIN" rmdir "n:" > "$W/rmdir-root.log" 2>&1; rc=$?
check "[ $rc -ne 0 ] && grep -q 'root_page' '$W/rmdir-root.log'" "the root page itself is refused"
check "tree | python3 -c 'import json,sys; sys.exit(1 if json.load(sys.stdin)[\"in_trash\"] else 0)'" "the root page is not in the trash"

echo "== 10. wrong token"
RCLONE_CONFIG_N_TOKEN_FILE='' RCLONE_CONFIG_N_TOKEN=secret_wrongWrongWrong "$BIN" lsf "n:" > "$W/badtoken.log" 2>&1; rc=$?
check "[ $rc -ne 0 ] && grep -q '401' '$W/badtoken.log' && ! grep -q 'secret_wrongWrongWrong' '$W/badtoken.log'" "a wrong token fails with 401 and is not echoed"

RCLONE_CONFIG_N_TOKEN_FILE="$W/secret/missing.txt" "$BIN" lsf "n:" > "$W/nofile.log" 2>&1; rc=$?
check "[ $rc -ne 0 ] && grep -q \"can't read token_file\" '$W/nofile.log'" "a missing token file is reported"

echo "== 11. mistakes made while setting up (all seen on a real PC)"
FAKE=ntn_FakeTokenForE2E_only_000     # fake, and shorter than a real token
n0=$(curl -s "$inspect/requests" | python3 -c 'import json,sys; print(len(json.load(sys.stdin)["requests"]))')
RCLONE_CONFIG_N_TOKEN_FILE="$FAKE" "$BIN" lsf "n:" > "$W/tokenasfile.log" 2>&1; rc=$?
check "[ $rc -ne 0 ] && ! grep -q '${FAKE:0:12}' '$W/tokenasfile.log' && grep -q 'must be the path of' '$W/tokenasfile.log'" "a token given as token_file is refused, not shown, and the message asks for a path"
RCLONE_CONFIG_N_ROOT_PAGE="$FAKE" "$BIN" lsf "n:" > "$W/tokenaspage.log" 2>&1; rc=$?
check "[ $rc -ne 0 ] && ! grep -q '${FAKE:0:12}' '$W/tokenaspage.log'" "a token given as root_page is refused and not shown"
n1=$(curl -s "$inspect/requests" | python3 -c 'import json,sys; print(len(json.load(sys.stdin)["requests"]))')
check "[ $n0 -eq $n1 ]" "nothing was sent for either mistake ($n0 -> $n1 requests)"
RCLONE_CONFIG="$W/redact.conf" "$BIN" config create R notion token_file "$FAKE" root_page "$root_page" --no-output > /dev/null 2>&1
RCLONE_CONFIG="$W/redact.conf" "$BIN" config redacted R > "$W/redacted.txt" 2>&1
check "grep -q 'token_file = XXX' '$W/redacted.txt' && ! grep -q '${FAKE:0:12}' '$W/redacted.txt'" "rclone config redacted hides token_file"
RCLONE_CONFIG_N_TOKEN_FILE="\"$W/secret/notion_token.txt\"" "$BIN" lsf "n:" > "$W/quoted.log" 2>&1; rc=$?
check "[ $rc -eq 0 ]" "a token_file path in quotes works (was $rc)"
printf '[q]\ntype = notion\ntoken_file = "%s"\nroot_page = "%s"\napi_url = %s\n' "$W/secret/notion_token.txt" "$root_page" "$api_url" > "$W/quoted.conf"
RCLONE_CONFIG="$W/quoted.conf" "$BIN" lsf "q:" > "$W/quoted-conf.log" 2>&1; rc=$?
check "[ $rc -eq 0 ]" "token_file and root_page saved with quotes in rclone.conf work (was $rc)"
RCLONE_CONFIG_N_TOKEN_FILE="C/User/nobody/notion_token.txt" "$BIN" lsf "n:" > "$W/relpath.log" 2>&1; rc=$?
check "[ $rc -ne 0 ] && grep -q '\"C/User/nobody/notion_token.txt\"' '$W/relpath.log' && grep -q 'not a full path' '$W/relpath.log'" "a mistyped path is shown, with a hint"
RCLONE_CONFIG_N_TOKEN_FILE='' RCLONE_CONFIG_N_TOKEN='C:\Users\me\notion_token.txt' "$BIN" lsf "n:" > "$W/pathastoken.log" 2>&1; rc=$?
check "[ $rc -ne 0 ] && grep -q 'looks like a file path' '$W/pathastoken.log'" "a path given as the token is caught"

echo "== 12. the program calls itself nclone; the token option says where to get a token"
WANT="nclone $WANT_VERSION (rclone $WANT_RCLONE)"
"$BIN" version > "$W/version.txt" 2>&1; rc=$?
check "[ $rc -eq 0 ] && head -1 '$W/version.txt' | grep -qxF '$WANT'" "version prints '$WANT' (first line: $(head -1 "$W/version.txt"))"
"$BIN" -V > "$W/version-V.txt" 2>&1; "$BIN" --version > "$W/version-long.txt" 2>&1
check "cmp -s '$W/version.txt' '$W/version-V.txt' && cmp -s '$W/version.txt' '$W/version-long.txt'" "-V and --version print the same"
"$BIN" selfupdate --help > "$W/selfupdate.txt" 2>&1; rc=$?     # --help: on an older build that has selfupdate this only prints its help, no download
check "[ $rc -ne 0 ] && grep -qF 'unknown command \"selfupdate\" for \"nclone\"' '$W/selfupdate.txt'" "selfupdate, which would put plain rclone in its place, is not there"
"$BIN" --help > "$W/help.txt" 2>&1
check "grep -qxF '  nclone [flags]' '$W/help.txt' && grep -qxF '  nclone [command]' '$W/help.txt' && ! grep -q '^  rclone ' '$W/help.txt' && ! grep -q selfupdate '$W/help.txt'" "help shows the usage as nclone and lists no selfupdate"
"$BIN" copy --help > "$W/copy-help.txt" 2>&1
check "grep -qxF '  nclone copy source:path dest:path [flags]' '$W/copy-help.txt'" "a command's usage line says nclone"
"$BIN" help backend notion > "$W/backend-help.txt" 2>&1
check "grep -q 'not removed by nclone' '$W/rmdir-root.log' && grep -q 'nclone never moves this page' '$W/backend-help.txt'" "the Notion backend's own messages say nclone"
env -u RCLONE_CONFIG HOME="$W/home" XDG_CONFIG_HOME= "$BIN" config file > "$W/config-file.txt" 2>&1
check "grep -qF '$W/home/.config/rclone/rclone.conf' '$W/config-file.txt'" "the config file is still rclone's own rclone.conf"
check "grep -qF 'https://app.notion.com/developers/connections' '$W/backend-help.txt' && grep -qF 'https://www.notion.so/developers/tokens' '$W/backend-help.txt'" "help backend notion lists both pages where a token is issued"
# nclone config, answering as a person who types the token itself: name, type, token_file left empty, token left empty, root_page
printf 'n\nx\nnotion\n\n\n%s\nn\ny\nq\n' "$root_page" | RCLONE_CONFIG="$W/interactive.conf" "$BIN" config > "$W/interactive.txt" 2>&1; rc=$?
awk '/^Option token_file\.$/{f=1} f{print} f && /^Enter a value/{exit}' "$W/interactive.txt" > "$W/screen-token_file.txt"
awk '/^Option token\.$/{f=1} f{print} f && /^Enter a value/{exit}' "$W/interactive.txt" > "$W/screen-token.txt"
check "[ $rc -eq 0 ] && grep -q 'next' '$W/screen-token_file.txt' && grep -q 'where to get a token' '$W/screen-token_file.txt'" "in nclone config, token_file says to leave it empty to type the token in the next option"
check "grep -qF 'https://app.notion.com/developers/connections' '$W/screen-token.txt' && grep -qF 'https://www.notion.so/developers/tokens' '$W/screen-token.txt'" "the next screen, Option token, shows both links (connection token, personal access token)"
check "[ \$(grep -n '^Option token_file\.\$' '$W/interactive.txt' | cut -d: -f1) -lt \$(grep -n '^Option token\.\$' '$W/interactive.txt' | cut -d: -f1) ]" "token_file is asked first, then token"
check "grep -qx 'type = notion' '$W/interactive.conf' && ! grep -q '^token' '$W/interactive.conf'" "the remote is saved, with no token since none was typed"
# editing a remote that already exists: the same help, and Enter keeps each value
printf '[e]\ntype = notion\ntoken_file = C:\\Users\\me\\notion_token.txt\nroot_page = %s\n' "$root_page" > "$W/edit.conf"; cp "$W/edit.conf" "$W/edit.conf.before"
printf 'e\ne\n\n\n\nn\ny\nq\n' | RCLONE_CONFIG="$W/edit.conf" "$BIN" config > "$W/edit.txt" 2>&1; rc=$?
awk '/^Option token\.$/{f=1} f{print} f && /^Enter a value/{exit}' "$W/edit.txt" > "$W/screen-edit-token.txt"
check "[ $rc -eq 0 ] && grep -qF 'https://app.notion.com/developers/connections' '$W/screen-edit-token.txt' && grep -qF 'https://www.notion.so/developers/tokens' '$W/screen-edit-token.txt'" "editing an existing remote shows the same links at Option token"
check "diff <(grep . '$W/edit.conf') <(grep . '$W/edit.conf.before') > /dev/null" "pressing Enter while editing keeps every value (rclone only adds a blank line when it saves)"

echo "== 13. checksums: kept in the caption, compared by check and hashsum without downloading"
"$BIN" copy "$S" "n:v020" $FILTER -v > "$W/v020-copy.log" 2>&1; rc=$?
check "[ $rc -eq 0 ]" "copy exit code 0 (was $rc)"
for f in "보고서 최종 v2.pdf" "photo.png" "하위 폴더/메모.txt"; do
  want=$(md5sum "$S/$f" | cut -d' ' -f1)
  check "tree | grep -qF \"· md5 $want\"" "the caption of $f ends with its MD5"
done
dl0=$(reqs GET '^/files/')
"$BIN" check "$S" "n:v020" $FILTER -v > "$W/v020-check.log" 2>&1; rc=$?
check "[ $rc -eq 0 ] && grep -q 'Using md5 for hash comparisons' '$W/v020-check.log' && ! grep -q 'No common hash' '$W/v020-check.log'" "check compares MD5 checksums (was $rc)"
"$BIN" hashsum MD5 "n:v020" > "$W/v020-md5.txt" 2>&1
(cd "$S" && md5sum "보고서 최종 v2.pdf" "photo.png" "하위 폴더/메모.txt") > "$W/local-md5.txt"
check "diff <(sort '$W/v020-md5.txt') <(sort '$W/local-md5.txt') > /dev/null" "hashsum MD5 equals md5sum of the local files"
check "[ \$(reqs GET '^/files/') -eq $dl0 ]" "neither check nor hashsum downloaded anything"
mkdir -p "$W/differ"; cp -p "$S/photo.png" "$W/differ/photo.png"
python3 -c 'import sys; b = bytearray(open(sys.argv[1], "rb").read()); b[100] ^= 0xff; open(sys.argv[1], "wb").write(b)' "$W/differ/photo.png"
"$BIN" check "$W/differ" "n:v020" --one-way > "$W/v020-check-differ.log" 2>&1; rc=$?
check "[ $rc -ne 0 ] && grep -q 'photo.png: md5 differ' '$W/v020-check-differ.log'" "one changed byte, same size: check finds it by the checksum (was $rc)"

echo "== 14. new times, renames and moves without sending a file again"
up0=$(reqs POST '^/v1/file_uploads$')
"$BIN" touch -t 2020-01-02T03:04:05 "n:v020/photo.png" > "$W/touch.log" 2>&1; rc=$?
"$BIN" lsjson "n:v020/photo.png" > "$W/touch.json" 2>&1
check "[ $rc -eq 0 ] && grep -q '\"ModTime\":\"2020-01-02T03:04:05Z\"' '$W/touch.json'" "touch sets the time in Notion (was $rc)"
touch -d '2021-03-04 05:06:07 UTC' "$S/photo.png"
"$BIN" sync "$S" "n:v020" $FILTER -v > "$W/v020-sync.log" 2>&1; rc=$?
"$BIN" lsjson "n:v020/photo.png" > "$W/touch2.json" 2>&1
check "[ $rc -eq 0 ] && grep -q 'Updated modification time in destination' '$W/v020-sync.log' && grep -q '\"ModTime\":\"2021-03-04T05:06:07Z\"' '$W/touch2.json'" "sync after a local touch only updates the time (was $rc)"
id_photo=$(blockid "v020/photo.png"); id_dir=$(blockid "v020/하위 폴더")
"$BIN" moveto "n:v020/photo.png" "n:v020/사진.png" -v > "$W/rename.log" 2>&1; rc=$?
check "[ $rc -eq 0 ] && grep -q 'Moved (server-side)' '$W/rename.log' && [ \"\$(blockid 'v020/사진.png')\" = '$id_photo' ]" "moveto on the same page renames the same block (was $rc)"
"$BIN" moveto "n:v020/하위 폴더" "n:v020/moved/하위 폴더 2" -v > "$W/dirmove.log" 2>&1; rc=$?
check "[ $rc -eq 0 ] && grep -q 'Server side directory move succeeded' '$W/dirmove.log' && [ \"\$(blockid 'v020/moved/하위 폴더 2')\" = '$id_dir' ]" "moveto of a folder moves its page (was $rc)"
check "[ \"\$('$BIN' cat 'n:v020/moved/하위 폴더 2/메모.txt' 2>/dev/null)\" = '메모 내용' ]" "the file in the moved folder reads back"
"$BIN" lsf -R "n:v020" > "$W/v020-lsf.txt" 2>&1
check "grep -qx '사진.png' '$W/v020-lsf.txt' && ! grep -qx 'photo.png' '$W/v020-lsf.txt' && grep -qx 'moved/하위 폴더 2/메모.txt' '$W/v020-lsf.txt' && ! grep -q '^하위 폴더/' '$W/v020-lsf.txt'" "the listing shows the new names only"
up1=$(reqs POST '^/v1/file_uploads$')
check "[ $up0 -eq $up1 ]" "nothing was uploaded for any of it ($up0 -> $up1 uploads)"

echo "== 15. backend status"
"$BIN" backend status "n:" > "$W/status.json" 2> "$W/status.err"; rc=$?
cat "$W/status.json"
check "[ $rc -eq 0 ] && python3 -c 'import json,sys; s=json.load(open(sys.argv[1])); sys.exit(0 if s[\"ok\"] and s[\"problems\"]==[] and s[\"root_page\"][\"reachable\"] and s[\"max_file_upload_size\"].startswith(\"5 MiB\") and s[\"token\"][\"accepted\"] else 1)' '$W/status.json'" "status: ok, root page reachable, 5 MiB limit (was $rc)"
REVOKED=ntn_FakeRevokedTokenForE2E_000
printf '%s\r\n' "$REVOKED" > "$W/secret/old_token.txt"; cp "$W/secret/notion_token.txt" "$W/secret/old_token.txt.txt"
RCLONE_CONFIG_N_TOKEN_FILE="$W/secret/old_token.txt" "$BIN" backend status "n:" > "$W/status-bad.json" 2>&1; rc=$?
check "[ $rc -eq 0 ] && grep -q '\"ok\": false' '$W/status-bad.json' && grep -qF 'old_token.txt.txt' '$W/status-bad.json' && grep -q 'hidden its extension' '$W/status-bad.json'" "status names the refused token file and the newer one next to it"
RCLONE_CONFIG_N_TOKEN_FILE="$W/secret/old_token.txt" "$BIN" lsf "n:" > "$W/lsf-bad.log" 2>&1; rc=$?
check "[ $rc -ne 0 ] && grep -qF 'old_token.txt.txt' '$W/lsf-bad.log'" "an ordinary command gives the same hint"
check "! grep -q -e '$token' -e '$REVOKED' '$W/status.json' '$W/status-bad.json' '$W/lsf-bad.log'" "no token is shown"

echo "== 16. version --check asks for the latest nclone release"
NCLONE_RELEASES_URL="$inspect/releases/latest" "$BIN" version --check > "$W/version-check.txt" 2>&1; rc=$?
cat "$W/version-check.txt"
check "[ $rc -eq 0 ] && grep -qxF 'yours:  $WANT_VERSION' '$W/version-check.txt' && grep -q '^latest: v9.9.9' '$W/version-check.txt' && grep -qF 'upgrade: https://github.com/DeveloperDobby/nclone/releases/tag/v9.9.9' '$W/version-check.txt'" "version --check compares with nclone's latest release"
"$BIN" purge "n:v020" > /dev/null 2>&1
check "[ -z \"\$(live)\" ]" "nothing is left"

echo
echo "work dir: $W"
[ $fail -eq 0 ] && echo "E2E RESULT: ALL PASS" || echo "E2E RESULT: FAILURES"
exit $fail
