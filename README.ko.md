# nclone

**Notion 백엔드를 더한 rclone입니다.** rclone이 지원하는 저장소(Google Drive, OneDrive, Dropbox, S3, 내 PC의 디스크 등)와 Notion 페이지 사이에서 파일을 복사하고 동기화합니다. Notion 쪽에서는 파일이 페이지의 첨부 파일로 보관됩니다.

```
nclone copy gdrive:보고서 notion:받은파일 --max-size 5Mi --min-size 1b -v
```

[English](README.md) | 한국어

> [!IMPORTANT]
> **면책 고지**
>
> - nclone은 **[rclone](https://github.com/rclone/rclone)의 비공식 포크**입니다. rclone에 `notion` 백엔드 하나를 더한 것이며, rclone 프로젝트나 그 관리자들과 관계가 없고 그들이 보증하거나 지원하지 않습니다. nclone의 문제는 rclone이 아니라 이 저장소에 알려 주세요.
> - nclone은 백엔드를 더한 또 다른 비공식 rclone 포크인 [bclone](https://github.com/gulp79/bclone)에서 영감을 받았습니다. bclone과도 관계가 없습니다.
> - nclone은 **개인 프로젝트**이며 **Notion Labs, Inc.와 아무런 관련이 없습니다.** Notion이 만들거나 보증하거나 후원하거나 지원하는 프로그램이 아닙니다. "Notion"은 Notion Labs, Inc.의 상표이며, 여기서는 nclone이 연결하는 서비스를 가리키는 데에만 씁니다. nclone은 사용자가 직접 만든 토큰으로 Notion 공개 API를 사용하며, Notion 이용에는 Notion의 약관이 그대로 적용됩니다.
> - nclone은 **어떠한 보증도 없이** 제공됩니다([LICENSE](LICENSE) 참고). 처음에는 새 빈 페이지에서 시험해 보고, 중요한 파일은 따로 보관하세요.

## 설치

[Releases](../../releases/latest)에서 자신의 시스템에 맞는 zip을 내려받아 풀고, 터미널에서 실행합니다. 설치 프로그램은 없습니다.

| 시스템 | 파일 |
|---|---|
| Windows (대부분의 PC) | `nclone-vX.Y.Z-windows-amd64.zip` |
| ARM Windows | `nclone-vX.Y.Z-windows-arm64.zip` |
| macOS, Apple 실리콘 | `nclone-vX.Y.Z-darwin-arm64.zip` |
| macOS, Intel | `nclone-vX.Y.Z-darwin-amd64.zip` |
| Linux, x86-64 | `nclone-vX.Y.Z-linux-amd64.zip` |
| Linux, ARM64 | `nclone-vX.Y.Z-linux-arm64.zip` |

```
nclone version
```

첫 줄에 `nclone vX.Y.Z (rclone v1.76.1)`이 나오고, 그 아래에 시스템 정보가 나옵니다.

- **Windows:** `nclone.exe`가 있는 폴더에서 명령 프롬프트를 열고 `nclone ...`으로 실행합니다(PowerShell에서는 `.\nclone ...`). 폴더를 PATH에 넣어도 됩니다. 코드 서명이 없는 프로그램이라 SmartScreen이 막으면 *추가 정보*, *실행*을 누르세요.
- **macOS:** 서명이 없어 macOS가 실행을 막을 수 있습니다. 그 폴더에서 `xattr -d com.apple.quarantine nclone`을 한 번 실행하세요.
- **Linux와 macOS:** `./nclone`으로 실행하거나 PATH에 넣으세요.
- **내려받은 파일 확인:** 릴리스 페이지의 `SHA256SUMS.txt`와 비교합니다. Windows는 `certutil -hashfile 파일 SHA256`, macOS는 `shasum -a 256 파일`, Linux는 `sha256sum 파일`. 각 zip에는 이 저장소의 릴리스 워크플로가 빌드했다는 출처 증명(build provenance attestation)도 붙어 있습니다. [GitHub CLI](https://cli.github.com/)로 `gh attestation verify 파일 --repo DeveloperDobby/nclone`을 실행하면 확인됩니다.
- **Go가 있다면:** `go install github.com/DeveloperDobby/nclone@latest`로 최신 릴리스를 빌드해 설치합니다.

nclone은 rclone의 설정 파일인 `rclone.conf`를 그대로 씁니다. 그래서 rclone으로 만들어 둔 리모트가 nclone에도 보입니다. 설정 파일 위치는 `nclone config file`로 볼 수 있습니다.

## 빠른 시작

### 1. Notion 토큰 받기

둘 중 하나를 고르세요.

| 토큰 | 받는 곳 | 접근할 수 있는 범위 |
|---|---|---|
| **연결 토큰** (권장) | <https://app.notion.com/developers/connections>에서 연결을 만들거나 열고, **Configuration** 탭에서 **API token**을 복사 | 연결을 추가한 페이지만 |
| **개인 액세스 토큰** | <https://www.notion.so/developers/tokens>에서 **New token**을 만들고 복사 (한 번만 보임) | 내가 볼 수 있는 모든 페이지 |

연결 토큰이면 두 가지를 더 합니다.

- 연결의 **Configuration** 탭에서 콘텐츠 권한 **읽기(Read)**, **업데이트(Update)**, **입력(Insert)** 을 켭니다. 파일을 교체하고 삭제하는 데 업데이트 권한이 필요합니다.
- 최상위 폴더로 쓸 Notion 페이지를 열고, **•••** 메뉴의 **연결(Connections)** 에서 그 연결을 추가합니다(연결의 **Content access** 탭에서 페이지를 추가해도 됩니다). 그 페이지 안의 하위 페이지도 함께 포함됩니다.

토큰이 노출되면 같은 곳에서 재발급(연결 토큰)하거나, 지우고 새로 만드세요(개인 액세스 토큰).

### 2. 토큰을 파일에 넣기

토큰 한 줄만 텍스트 파일에 저장합니다. 예: `C:\Users\me\notion_token.txt` 또는 `~/.config/nclone/notion_token.txt`. 이 파일은 Notion으로 복사할 폴더 밖에 두세요.

### 3. 리모트 만들기

최상위 폴더로 쓸 페이지의 링크를 복사(페이지 메뉴의 **링크 복사**)한 뒤 실행합니다.

```
nclone config create notion notion token_file "C:\Users\me\notion_token.txt" root_page "https://www.notion.so/My-page-0123456789abcdef0123456789abcdef"
```

`notion`이라는 리모트가 만들어집니다. `token_file`에는 토큰이 아니라 **파일의 전체 경로**를 씁니다.

질문에 답하며 만들 수도 있습니다. `nclone config`를 실행해 `n`(새 리모트)을 고르고, 이름을 넣고, 저장소 종류에 `notion`을 넣은 뒤 `token_file>`에 파일 경로를 넣습니다. 토큰을 직접 입력하려면 `token_file>`에서 그냥 Enter를 누르세요. 다음 질문인 `token>`의 설명에 토큰 받는 곳이 위의 두 주소와 함께 나옵니다. 여기에 넣은 토큰은 `rclone.conf`에 평문으로 저장됩니다.

### 4. 시험해 보기

```
nclone lsf notion:
nclone copy ./my-folder notion:Test -v
nclone lsl notion:Test
nclone check ./my-folder notion:Test --download
```

`lsf`는 최상위 페이지의 목록을 보여 줍니다(새 페이지라면 아무것도 나오지 않습니다). `copy`는 폴더를 "Test" 페이지에 올리고, 그 페이지가 없으면 만듭니다. `lsl`은 올린 파일의 이름, 크기, 시각을 보여 주고, `check --download`는 원본과 내용을 비교합니다. Notion에서는 "Test" 페이지에 파일이 첨부된 것이 보입니다.

## Notion 페이지가 보이는 방식

| Notion | nclone |
|---|---|
| `root_page`로 지정한 페이지 | 최상위 폴더 `notion:` |
| 그 안의 하위 페이지 | 폴더 (페이지 제목이 폴더 이름) |
| 페이지 바로 아래에 있고 Notion이 보관하는 파일, 이미지, 동영상, 오디오, PDF 블록 | 파일 |
| 글, 표, 데이터베이스, 외부 링크로 건 파일, 다른 블록 안의 블록 | 보이지 않으며 건드리지도 않음 |

nclone이 올린 파일에는 `report v2.pdf · 3000 bytes · 2026-12-10T12:05:05Z · md5 9e107d9d372bb6826bd81d3542a419d6` 같은 캡션이 붙습니다. Notion은 올린 파일의 이름을 바꾸고 크기, 수정 시각, 체크섬을 알려 주지 않기 때문에, nclone이 이 정보를 캡션에 적어 둡니다(v0.2.0 전에 올린 파일에는 `md5` 부분이 없습니다). **이 캡션은 고치지 마세요.** 캡션이 바뀐 파일은 Notion이 붙인 이름으로, 크기를 모르는 파일로 보입니다.

## 평소 사용법

```
# 새 파일과 바뀐 파일만 복사 (이미 있는 파일은 건너뜀)
nclone copy gdrive:보고서 notion:받은파일 --max-size 5Mi --min-size 1b --include-from notion-types.txt --ignore-case -v

# Notion 쪽을 원본과 똑같이 맞추기: 원본에서 지운 파일은 Notion 휴지통으로
nclone sync gdrive:보고서 notion:받은파일 --max-size 5Mi --min-size 1b --include-from notion-types.txt --ignore-case --dry-run
nclone sync gdrive:보고서 notion:받은파일 --max-size 5Mi --min-size 1b --include-from notion-types.txt --ignore-case -v

# 목록, 내려받기, 비교
nclone lsl notion:받은파일
nclone copy notion:받은파일 ./내려받기
nclone check gdrive:보고서 notion:받은파일                # MD5 체크섬으로 비교, 내려받지 않음
nclone check onedrive:보고서 notion:받은파일 --download   # MD5가 없는 원본: 내용을 비교

# Notion 안에서 이름 바꾸기와 옮기기: 다시 올리지 않음
nclone moveto "notion:받은파일/보고서 v1.pdf" "notion:받은파일/보고서 최종.pdf"
nclone moveto notion:받은파일/2026 notion:보관/2026
```

- `--max-size 5Mi`: 무료 워크스페이스는 파일 하나에 5 MiB, 유료 요금제는 5 GiB까지 받습니다. 유료 요금제라면 빼세요.
- `--min-size 1b`: Notion은 빈 파일을 받지 않습니다.
- `--include-from notion-types.txt --ignore-case`: Notion이 받는 형식의 파일만 고릅니다. `notion-types.txt`는 zip 안에 있습니다.
- `--dry-run`은 아무것도 바꾸지 않고 무엇이 바뀔지만 보여 줍니다. 처음 `sync`하기 전에 써 보세요.
- 종료 코드가 0이면 모두 전송된 것이고, 다른 값이면 일부 파일이 실패한 것입니다. 정해진 시각에 실행하려면 작업 스케줄러(Windows), cron(Linux), launchd(macOS)를 쓰세요.

그 밖의 rclone 명령과 옵션은 모두 [rclone 문서](https://rclone.org/docs/)대로 동작합니다. nclone 안의 도움말은 rclone의 것이라 예시에 `rclone`이라고 나오는데, 그 자리에 `nclone`을 입력하면 됩니다.

## 알아 둘 점

- **Notion이 받지 않는 파일**은 그 파일만 실패하고 나머지는 계속 진행합니다. 워크스페이스 한도를 넘는 파일, 빈 파일, Notion이 거부하는 형식(예: `.hwp`, `.exe`, 확장자가 없는 파일), 캡션에 들어가지 않을 만큼 긴 이름, 그리고 nclone이 쓰고 있는 토큰이 들어 있는 파일이 그렇습니다.
- **같은 파일인지 판단.** `copy`와 `sync`는 크기와 수정 시각(초 단위)이 같으면 같은 파일로 봅니다. nclone은 올린 파일의 MD5 체크섬도 캡션에 적어 두므로, 상대 쪽에도 MD5가 있으면(내 디스크, Google Drive, S3 등) `check`와 `sync --checksum`이 내려받지 않고 체크섬으로 비교합니다. 그 밖의 원본, v0.2.0 전에 올린 파일, Notion에서 손으로 바꿔 넣은 파일(옛 캡션이 그대로 남음)은 `check --download`로 비교하세요.
- **교체와 삭제.** 바뀐 파일은 새 블록으로 먼저 올리고, 그다음에 옛 블록을 Notion 휴지통으로 보냅니다. 삭제는 모두 Notion 휴지통으로 보내는 것이라 Notion에서 되살릴 수 있습니다.
- **이름 바꾸기, 옮기기, 시각 바꾸기.** 같은 폴더 안에서 파일 이름을 바꾸거나 수정 시각만 바꿀 때(`touch`, 또는 시각만 달라진 파일을 `sync`할 때)는 캡션만 고치고 파일을 다시 올리지 않습니다. 폴더를 옮기면 그 페이지가 내용째 옮겨집니다. 다른 폴더로 옮기는 파일은 그곳에 올린 뒤 원래 것을 지웁니다. Notion에는 블록을 다른 페이지로 옮기는 기능이 없기 때문입니다.
- **폴더.** `rmdir`은 블록이 하나도 없는 페이지만 지웁니다. `root_page` 페이지는 절대 지우지 않습니다. `purge`는 파일을 지운 뒤 빈 페이지를 지웁니다.
- **이름이 같은 것.** 한 페이지에 이름이 같은 첨부가 여럿이면 목록에는 모두 나오고, 그 이름으로 찾을 때는 가장 위의 것을 씁니다. 제목이 같은 페이지는 첫 번째 것을 씁니다.
- **Notion에서 직접 첨부한 파일**은 캡션이 없어서 Notion이 붙인 이름과 크기 -1로 보이며, 내려받을 수 있습니다.
- **속도.** Notion API는 초당 3회 정도의 요청만 받으므로 nclone은 요청 사이를 0.34초 이상 띄웁니다. 작은 파일 하나에 1.5초쯤 걸립니다. Notion이 속도를 늦추라고 하면(429) Notion이 알려 준 시간만큼 기다립니다.
- **메모리.** 20 MB 이하 파일은 통째로, 그보다 큰 파일은 10 MiB 조각 하나씩 메모리에 올립니다. 동시에 전송하는 파일 수(`--transfers`, 기본 4)만큼 곱해집니다.
- **안 되는 것:** Notion 안에서 서버가 직접 하는 복사, 다른 페이지로의 파일 이동(대신 다시 올림), 공개 링크. `mount`, `serve`, `dedupe`는 시험하지 않았습니다.
- **업데이트.** `nclone version --check`로 더 새로운 nclone 릴리스가 있는지 볼 수 있습니다. `selfupdate` 명령은 없습니다. rclone의 selfupdate는 nclone을 일반 rclone으로 바꿔 버리기 때문입니다. 새 릴리스를 내려받아 프로그램 파일을 바꾸면 됩니다.
- **rclone과 함께 쓸 때.** 둘이 같은 `rclone.conf`를 쓰지만 일반 rclone은 `notion` 리모트를 쓸 수 없습니다(`didn't find backend called "notion"`). 그 리모트는 nclone으로 쓰세요.

## 설정 항목

| 항목 | 기본값 | 뜻 |
|---|---|---|
| `token_file` | | 토큰만 들어 있는 텍스트 파일의 전체 경로. 권장합니다. 경로 앞뒤의 따옴표는 떼어 냅니다. |
| `token` | | `token_file`을 쓰지 않을 때 넣는 토큰 자체. `nclone config`에서 이 항목의 설명에 토큰 받는 곳이 나옵니다. `rclone.conf`에 평문으로 저장됩니다. |
| `root_page` | | 최상위 폴더로 쓸 페이지의 링크 또는 ID. |
| `chunk_size` | `10Mi` | 나눠 보내는 파일의 조각 크기 (5Mi에서 19Mi). |
| `upload_cutoff` | `20000000` 바이트 | 이보다 큰 파일은 나눠 보냅니다. 허용되는 최댓값이기도 합니다. |
| `min_sleep` | `340ms` | API 요청 사이의 최소 간격. |
| `notion_version` | `2026-03-11` | `Notion-Version` 헤더 값. |
| `api_url` | `https://api.notion.com` | API 주소 (시험용). |
| `encoding` | `Del,Ctl,LeftSpace,RightSpace,InvalidUtf8` | 이름에서 바꿔 쓰는 문자. |

항목은 `nclone config update notion 항목 값`으로 바꾸거나, 명령 한 번에만 `--notion-chunk-size 5Mi` 같은 옵션으로 줄 수 있습니다. 전체 설명은 `nclone help backend notion`으로 봅니다.

## 토큰 지키기

- `token_file`을 쓰면 토큰이 `rclone.conf`에도, 화면에도 나오지 않습니다.
- `token_file`이나 `root_page`에 실수로 토큰을 넣으면 nclone은 그 값을 보여 주지 않고, Notion에 아무것도 보내지 않은 채 멈춥니다. 이때 토큰이 `rclone.conf`에 저장되어 있으니 리모트를 다시 만들고, 토큰이 화면이나 다른 곳에 나간 적이 있다면 새 토큰을 만드세요.
- `nclone config show`와 `nclone config` 화면은 저장된 값을 그대로 보여 줍니다. 설정을 남에게 보여 줄 때는 `token`, `token_file`, `root_page`를 가려 주는 `nclone config redacted`를 쓰세요.
- nclone은 지금 쓰고 있는 토큰이 들어 있는 파일은 절대 올리지 않습니다(UTF-8과 UTF-16 모두 검사).

## 문제 해결

`nclone backend status notion:`은 Notion에서 아무것도 바꾸지 않고 토큰, `root_page` 페이지, 워크스페이스의 업로드 한도를 확인합니다. 토큰은 보여 주지 않습니다. `"ok": true`이고 `"problems"` 목록이 비어 있으면 모두 정상입니다.

| 메시지나 증상 | 해결 |
|---|---|
| `can't read token_file "…"` | 그 경로에 파일이 없습니다. 나온 경로를 확인하세요(드라이브 문자와 콜론, 모든 역슬래시). 전체 경로가 아니면 그 사실도 알려 줍니다. 파일을 옮겼다면 `nclone config update notion token_file 새경로`. |
| `token_file must be the path of a text file …` | `token_file`에 토큰 자체를 넣었습니다. 토큰을 파일에 넣고 그 파일의 경로를 넣으세요. |
| `the Notion token was rejected (401)` | 토큰이 유효하지 않습니다. 재발급되었거나 지워졌거나, 일부만 복사된 경우입니다. 메시지에 토큰 파일의 경로와 마지막 수정 시각이 나오고, 옆에 `.txt`가 하나 더 붙은 파일이 있으면 그것도 알려 줍니다. 확장자를 숨긴 Windows에서는 `notion_token.txt`로 저장한 파일이 `notion_token.txt.txt`가 되기 때문입니다. `token_file`이 가리키는 파일에 새로 복사한 토큰을 넣거나, `nclone config update notion token_file 새경로`로 맞는 파일을 가리키게 하세요. |
| `is the page shared with the connection?` (404) | 토큰은 맞지만 페이지에 연결이 추가되지 않았습니다. 페이지 **•••** 메뉴, **연결**에서 추가하세요. |
| `both token and token_file are set` | 둘 중 하나만 남기세요. |
| 출력에 `Local file system at …`이 보임 | 명령의 리모트 이름이 Notion 리모트가 아닙니다. |
| `didn't find backend called "notion"` | 일반 rclone으로 실행했습니다. nclone으로 실행하세요. |
| Windows 명령 창에서 복사가 멈춘 것 같음 | 창 안을 클릭하면 출력이 멈춥니다(빠른 편집 모드). Esc나 Enter를 누르세요. |

## 소스에서 빌드

Go가 필요합니다. 릴리스에 쓰는 Go 버전은 `go.mod`에 적혀 있고, Go가 알아서 그 버전을 내려받습니다(기본값 `GOTOOLCHAIN=auto`).

```
go install github.com/DeveloperDobby/nclone@latest
```

또는 이 저장소를 내려받은 폴더에서:

```
go test ./...
go build -trimpath -tags noselfupdate -o nclone .
```

릴리스 빌드는 rclone의 selfupdate 명령을 빼는 `-tags noselfupdate`를 씁니다. 다른 방법으로 빌드해도 nclone이 그 명령을 없앱니다. `bash scripts/build-release.sh v1.2.3`은 모든 플랫폼의 릴리스 zip을 `dist/`에 만듭니다.

## 라이선스

MIT입니다. [LICENSE](LICENSE)를 보세요. nclone에 들어 있는 rclone도 MIT 라이선스입니다(Copyright (C) 2012 by Nick Craig-Wood). [NOTICE](NOTICE)를 보세요.
