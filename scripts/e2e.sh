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
import json,sys
def walk(n, path):
    if n["in_trash"]: return
    if n["kind"]=="child_page":
        for c in n["children"]: walk(c, path+[n["title"]])
    elif n["kind"]!="paragraph":
        print("/".join(path[1:]+[n["caption"].rsplit(" · ",2)[0]]), n.get("size"), n.get("sha256","")[:12], n["name"], sep="\t")
walk(json.load(sys.stdin), [])' | sort; }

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

echo
echo "work dir: $W"
[ $fail -eq 0 ] && echo "E2E RESULT: ALL PASS" || echo "E2E RESULT: FAILURES"
exit $fail
