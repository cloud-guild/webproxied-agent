#!/bin/sh
# WebProxied Agent の導入スクリプト（WebProxiedのサーバーの画面に表示されるコマンドで実行する）。
#   curl -fsSL https://webproxied.com/agent/install.sh | sudo sh
# トークンは、実行中に貼り付ける（コマンドの履歴・プロセスの一覧に残さないため）。自動の導入では、--token-file <ファイル> でも渡せる。
# 入れ直しで、同じ送り先のトークンが設定にあれば、何も入れずにEnterで、そのトークンを使い続ける（端末が無いときも、使い続ける）。
# 実行ファイルは GitHub Releases から取得し、当社の署名（ed25519）を検証してから入れる（OpenSSL 3.0以降が必要。openssl・openssl3 を探す）。
# ログ監視のため、ログのディレクトリ（/var/log/nginx・apache2・httpd・php-fpm・mariadb・mysql のうち、あるもの）と、
# ログのファイル（/var/log/syslog・messages・auth.log・secure・php*-fpm.log・mysqld.log・mariadb.log のうち、あるもの）に、
# エージェントのユーザーの読み取りだけを ACL で足す（ほかのログ・書き込みは増えない）。ローテーションで作り直されたファイルには、
# root の systemd のタイマー（webproxied-agent-log-acl.timer。5分ごと）が、読み取りを付け直す。
# rsyslog の無い OS（/var/log/syslog・messages が無く、journald だけ）では、エージェントのユーザーを systemd-journal のグループに加える。
# SSHの設定（/etc/ssh/sshd_config・sshd_config.d と、その中の *.conf）を、エージェントのユーザーが読めないとき（RHEL系の既定の権限）も、
# 読めないものにだけ、読み取りの ACL を足す（sshd_config.d には、後から足したファイルにも引き継ぐデフォルトACLも足す）。
# 管理者がすでにエージェントのユーザーの ACL を付けているものは変えない。足したものは agent.conf に記録し、入れ直し・削除のときに、それを外す。
# setfacl・getfacl が無ければ、acl のパッケージを入れる（dnf・yum・apt-get・apk。入れられなくても導入は続け、何も足さずに案内する）。
# WebProxied の画面から、OSのパッケージの更新（dnf・apt）と再起動ができるよう、root で動くスクリプト（os-update）も入れる
# （更新するかどうかは、画面の設定で決まる。dnf・apt などが無く、入れられないサーバーでは、その部分だけを飛ばす）。
# オプション:
#   --api-url <URL>          送り先（既定は https://webproxied.com）。http:// は、開発環境（localhost・プライベートIP・.test など）だけ許す
#   --token-file <ファイル>  トークンをファイルで渡す（端末の無い環境）
#   --version <vX.Y.Z>       入れる版（既定は最新）
#   --uninstall              エージェントを削除する（サービス・ファイル・ユーザー・OSの更新の仕組みと、足したログ・SSHの設定の読み取り。acl のパッケージは残す）
#   --system-logs            （互換のため受け付ける。システムのログの読み取りは、指定しなくても足す）
set -eu

# 途中までしか取得できなかったスクリプトを実行しないよう、全体を関数にして最後に呼ぶ
main() {
REPO="cloud-guild/webproxied-agent"
API_URL="https://webproxied.com"
TOKEN=""
VERSION="latest"
ALLOW_INSECURE_HTTP=false
UNINSTALL=0
PREFIX="/opt/webproxied-agent"
CONFIG_DIR="/etc/webproxied-agent"
AGENT_USER="webproxied-agent"
# 読み取りを足す、ログのディレクトリ（空白を含まない）
LOG_DIRS="/var/log/nginx /var/log/apache2 /var/log/httpd /var/log/php-fpm /var/log/mariadb /var/log/mysql"
# 読み取りを足す、/var/log の直下のログのファイル（パターン。空白を含まない）
LOG_FILE_PATTERNS="/var/log/syslog /var/log/messages /var/log/auth.log /var/log/secure /var/log/php*-fpm.log /var/log/mysqld.log /var/log/mariadb.log"
# ローテーションの後に読み取りを付け直すタイマーと、その命令（root だけが書ける場所）
ACL_UNIT="webproxied-agent-log-acl"
ACL_SCRIPT_DIR="/usr/local/libexec/webproxied-agent"
ACL_SCRIPT="$ACL_SCRIPT_DIR/reapply-log-acl"
JOURNAL_GROUP_NAME="systemd-journal"
OS_UPDATE_SKIP=""
OS_UPDATE_UNITS_VERSION=1
OS_UPDATE_ASSET="webproxied-agent-os-update"
OS_UPDATE_UNIT="webproxied-agent-os-update"
OS_UPDATE_SCRIPT="$ACL_SCRIPT_DIR/os-update"
OS_UPDATE_REFRESH_UNIT="webproxied-agent-os-update-refresh"
OS_UPDATE_REFRESH_SCRIPT="$ACL_SCRIPT_DIR/os-update-refresh"
OS_UPDATE_KEY="$ACL_SCRIPT_DIR/release.pub.pem"
OS_UPDATE_STATE_DIR="/var/lib/webproxied-agent-os-update"
# 読み取りを足す、SSHの設定（sshd_config.d と、その中の *.conf も）
SSHD_CONFIG="/etc/ssh/sshd_config"

# 署名を検証する公開鍵（scripts/gen-key.sh の出力のPEM）。internal/update/keys/release.pub と同じ鍵。
PUBLIC_KEY_PEM="-----BEGIN PUBLIC KEY-----
MCowBQYDK2VwAyEArl9JH3xfWdg0KLAzFeRN85M1Ofg8uD3mMGaicD8bUJ0=
-----END PUBLIC KEY-----"

while [ $# -gt 0 ]; do
    case "$1" in
        --token-file) TOKEN="$(tr -d ' \r\n' < "$2")"; shift 2 ;;
        --api-url) API_URL="$2"; shift 2 ;;
        --version) VERSION="$2"; shift 2 ;;
        --uninstall) UNINSTALL=1; shift ;;
        --system-logs | --enable-os-update) shift ;;
        *) echo "不明な引数: $1" >&2; exit 2 ;;
    esac
done

# fail は、エラーを出して止める。2つ目からの引数は、続きの行として字下げして出す（1行を短くするため）。
fail() {
    printf 'エラー: %s\n' "$1" >&2
    shift
    [ $# -eq 0 ] || printf '  %s\n' "$@" >&2
    exit 1
}

[ "$(id -u)" = "0" ] || fail "root（sudo）で実行してください"

# 前にこのスクリプトが足したもの（入れ直し・削除のときに、それだけを外す）
LOG_ACL_BEFORE=""
LOG_FILES_BEFORE=""
SSH_ACL_BEFORE=""
JOURNAL_BEFORE=""
AUTO_UPDATE=true
if [ -r "$CONFIG_DIR/agent.conf" ]; then
    LOG_ACL_BEFORE="$(sed -n 's/^LOG_ACL_DIRS=//p' "$CONFIG_DIR/agent.conf" | tail -n 1 | tr -d "\"'\r")"
    LOG_FILES_BEFORE="$(sed -n 's/^LOG_ACL_FILES=//p' "$CONFIG_DIR/agent.conf" | tail -n 1 | tr -d "\"'\r")"
    SSH_ACL_BEFORE="$(sed -n 's/^SSH_ACL_PATHS=//p' "$CONFIG_DIR/agent.conf" | tail -n 1 | tr -d "\"'\r")"
    JOURNAL_BEFORE="$(sed -n 's/^JOURNAL_GROUP=//p' "$CONFIG_DIR/agent.conf" | tail -n 1 | tr -d "\"'\r")"
    case "$(sed -n 's/^[[:space:]]*AUTO_UPDATE[[:space:]]*=//p' "$CONFIG_DIR/agent.conf" | tail -n 1 | tr -d "\"' \t\r")" in
        false | 0 | no) AUTO_UPDATE=false ;;
    esac
fi

if [ "$UNINSTALL" = "1" ]; then
    ! os_update_running || fail "OSの更新の実行中です。終わってから、実行し直してください" \
        "（状態は、systemctl status ${OS_UPDATE_UNIT}.service で確かめられます）"
    uninstall
    return 0
fi

case "$API_URL" in
    https://*) ;;
    http://*)
        # http:// は、開発環境の送り先だけ許す（本番のURLを打ち間違えて、トークンを暗号化せずに送らないため）
        dev_host "$API_URL" || fail "送り先（--api-url）は https:// で始まるURLにしてください" \
            "（http:// は、localhost・プライベートIP・.test などの開発環境だけで使えます）"
        ALLOW_INSECURE_HTTP=true
        echo "注意: 開発環境として http:// で接続します。" >&2
        echo "  トークンが暗号化されずに送られます。" >&2
        ;;
    *) fail "送り先（--api-url）は https:// で始まるURLにしてください" ;;
esac
command -v systemctl >/dev/null 2>&1 || fail "systemdが必要です"
command -v curl >/dev/null 2>&1 || fail "curlが必要です"
os_update_check

# 署名の検証（ed25519 の -rawin）には、OpenSSL 3.0以降が要る。RHEL系 8 は、EPEL の openssl3 を使える
OPENSSL=""
for c in openssl openssl3; do
    if command -v "$c" >/dev/null 2>&1 && "$c" pkeyutl -help 2>&1 | grep -q -- '-rawin'; then
        OPENSSL="$c"
        break
    fi
done
[ -n "$OPENSSL" ] || fail "署名の検証に、OpenSSL 3.0以降が必要です（このサーバー: $(openssl version 2>/dev/null || echo 'openssl が無い')）。" \
    "RHEL系 8 では、EPEL の openssl3 を入れてから、実行し直してください。" \
    "  sudo dnf install epel-release && sudo dnf install openssl3"

case "$(uname -s)" in Linux) ;; *) fail "Linuxだけに対応しています" ;; esac
case "$(uname -m)" in
    x86_64|amd64) ARCH="amd64" ;;
    aarch64|arm64) ARCH="arm64" ;;
    *) fail "対応していないCPUです: $(uname -m)" ;;
esac

# 入れ直しのときは、今の設定のトークンを使い続けられる（トークンは一度しか表示されず、手元に残っていないため）。
# 送り先が同じときだけ使う（別のWebProxiedへ、このトークンを送らない）。トークンは表示しない
CURRENT_TOKEN=""
TOKEN_REUSED=0
if [ -r "$CONFIG_DIR/agent.conf" ]; then
    CURRENT_API_URL="$(sed -n 's/^API_URL=//p' "$CONFIG_DIR/agent.conf" | tail -n 1 | tr -d " \"'\r")"
    if [ "${CURRENT_API_URL%/}" = "${API_URL%/}" ]; then
        CURRENT_TOKEN="$(sed -n 's/^TOKEN=//p' "$CONFIG_DIR/agent.conf" | tail -n 1 | tr -d " \"'\r")"
        # 正しい形（wpa_ と英数字）でなければ使わない
        case "$CURRENT_TOKEN" in
            wpa_*) case "${CURRENT_TOKEN#wpa_}" in ""|*[!A-Za-z0-9]*) CURRENT_TOKEN="" ;; esac ;;
            *) CURRENT_TOKEN="" ;;
        esac
    fi
fi

if [ -z "$TOKEN" ]; then
    # 端末の無い環境（cloud-init・SSM Run Command・Ansible・ptyの無いsudo）では、/dev/tty が読めても書き込めない
    if ! [ -r /dev/tty ] || ! ( : > /dev/tty ) 2>/dev/null; then
        [ -n "$CURRENT_TOKEN" ] || fail "端末が無いため、トークンを入力できません" \
            "（--token-file <ファイル> でトークンを渡してください）"
        echo "端末が無いため、今の設定のトークンを使い続けます"
        echo "（新しいトークンにするときは、--token-file <ファイル> で渡してください）"
        TOKEN="$CURRENT_TOKEN"
        TOKEN_REUSED=1
    else
        # 説明の行と、入力の行（短いプロンプト）に分ける
        if [ -n "$CURRENT_TOKEN" ]; then
            printf '%s\n' "WebProxiedのサーバーの画面に表示されたトークンを貼り付けて、" \
                "Enterを押してください（今のトークンを使い続けるときは、何も入れずにEnter）" > /dev/tty
        else
            printf '%s\n' "WebProxiedのサーバーの画面に表示されたトークンを貼り付けて、" \
                "Enterを押してください" > /dev/tty
        fi
        printf 'トークン: ' > /dev/tty
        stty -echo < /dev/tty 2>/dev/null || true
        IFS= read -r TOKEN < /dev/tty || true
        stty echo < /dev/tty 2>/dev/null || true
        echo > /dev/tty
        TOKEN="$(printf '%s' "$TOKEN" | tr -d ' \r\n')"
        if [ -z "$TOKEN" ] && [ -n "$CURRENT_TOKEN" ]; then
            echo "今の設定のトークンを使い続けます"
            TOKEN="$CURRENT_TOKEN"
            TOKEN_REUSED=1
        fi
    fi
fi
case "$TOKEN" in wpa_*) ;; *) fail "トークンの形式が違います（wpa_ で始まります）" ;; esac

ASSET="webproxied-agent_linux_${ARCH}"
if [ "$VERSION" = "latest" ]; then
    BASE="https://github.com/${REPO}/releases/latest/download"
else
    BASE="https://github.com/${REPO}/releases/download/${VERSION}"
fi

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

echo "取得しています: ${ASSET}"
curl -fsSL --proto '=https' -o "$WORK/$ASSET" "$BASE/$ASSET"
curl -fsSL --proto '=https' -o "$WORK/checksums.txt" "$BASE/checksums.txt"
curl -fsSL --proto '=https' -o "$WORK/checksums.txt.sig" "$BASE/checksums.txt.sig"

printf '%s\n' "$PUBLIC_KEY_PEM" > "$WORK/release.pub.pem"
if ! "$OPENSSL" pkeyutl -verify -pubin -inkey "$WORK/release.pub.pem" -rawin -in "$WORK/checksums.txt" -sigfile "$WORK/checksums.txt.sig" >/dev/null 2>&1; then
    fail "署名を検証できませんでした。" \
        "配布物が改ざんされている可能性があるため、導入を中止しました。" \
        "WebProxiedのサポートへお問い合わせください。"
fi
SIGNED_VERSION="$(sed -n 's/^version: //p' "$WORK/checksums.txt" | head -n 1)"
if [ "$VERSION" != "latest" ] && [ "$SIGNED_VERSION" != "$VERSION" ]; then
    fail "署名された版（${SIGNED_VERSION:-不明}）が、指定した版（${VERSION}）と違うため、導入を中止しました。"
fi
echo "署名を検証しました（${SIGNED_VERSION:-版は不明}）"

EXPECTED="$(grep " ${ASSET}\$" "$WORK/checksums.txt" | awk '{print $1}')"
ACTUAL="$(sha256sum "$WORK/$ASSET" | awk '{print $1}')"
[ -n "$EXPECTED" ] && [ "$EXPECTED" = "$ACTUAL" ] || fail "SHA-256が一致しません"
if [ -z "$OS_UPDATE_SKIP" ]; then
    fetch_os_update
fi

# 専用のユーザーとグループ
getent group webproxied-agent >/dev/null 2>&1 || groupadd --system webproxied-agent 2>/dev/null || groupadd -r webproxied-agent
if ! id webproxied-agent >/dev/null 2>&1; then
    useradd --system --no-create-home --home-dir "$PREFIX" --shell /usr/sbin/nologin -g webproxied-agent webproxied-agent 2>/dev/null \
        || useradd -r -M -d "$PREFIX" -s /sbin/nologin -g webproxied-agent webproxied-agent
fi

# アクセスログ・SSHの設定の読み取り（足したものは、agent.conf の LOG_ACL_DIRS・SSH_ACL_PATHS に記録する）。
# サービスを起動する前に足すため、起動したエージェントは、すぐに読める
ensure_acl_tools
read_logs
read_log_files
read_journal
read_sshd

# 実行ファイルは、自動更新で置き換えられるよう、エージェントのユーザーが書ける場所に置く
install -d -o webproxied-agent -g webproxied-agent -m 0755 "$PREFIX"
install_binary < "$WORK/$ASSET" || fail "実行ファイルを置けませんでした（${PREFIX}）"

install -d -m 0750 -g webproxied-agent "$CONFIG_DIR"
umask 027
cat > "$CONFIG_DIR/agent.conf" <<CONF
# WebProxied Agent の設定（トークンを含むため、他の人に見せないでください）
API_URL=${API_URL}
TOKEN=${TOKEN}
INTERVAL_SECONDS=60
AUTO_UPDATE=${AUTO_UPDATE}
ALLOW_INSECURE_HTTP=${ALLOW_INSECURE_HTTP}
# ログを読めるよう、このスクリプトが読み取りの ACL を足したディレクトリ・ファイル（入れ直し・削除のときに、これだけを外す）
LOG_ACL_DIRS=${LOG_ACL_DIRS}
LOG_ACL_FILES=${LOG_ACL_FILES}
# journald を読めるよう、このスクリプトがエージェントのユーザーを加えたグループ（入れ直し・削除のときに、外す）
JOURNAL_GROUP=${JOURNAL_GROUP}
# SSHの設定を読めるよう、このスクリプトが読み取りの ACL を足したファイル・ディレクトリ（入れ直し・削除のときに、これだけを外す）
SSH_ACL_PATHS=${SSH_ACL_PATHS}
CONF
chgrp webproxied-agent "$CONFIG_DIR/agent.conf"
chmod 0640 "$CONFIG_DIR/agent.conf"

# systemdのサービス（packaging/webproxied-agent.service と同じ内容）
cat > /etc/systemd/system/webproxied-agent.service <<'UNIT'
[Unit]
Description=WebProxied Agent
Documentation=https://github.com/cloud-guild/webproxied-agent
After=network-online.target
Wants=network-online.target

[Service]
User=webproxied-agent
Group=webproxied-agent
ExecStart=/opt/webproxied-agent/webproxied-agent run
# 自動更新で実行ファイルを置き換えたら、終了して再起動する（更新した版が送信に成功しなければ、3回目の起動で元の版へ戻す）
Restart=always
RestartSec=10
# 読み取りだけを行う。書き込めるのは、エージェントの実行ファイルの場所だけ
NoNewPrivileges=yes
ProtectSystem=strict
# /home の下のアプリ（KUSANAGI など）の版と、/home の容量を読めるよう、読み取りだけで見せる（読めるのは、専用ユーザーの権限の範囲だけ）
ProtectHome=read-only
PrivateTmp=yes
PrivateDevices=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectControlGroups=yes
LockPersonality=yes
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX
ProtectKernelLogs=yes
ProtectClock=yes
RestrictNamespaces=yes
RestrictRealtime=yes
RestrictSUIDSGID=yes
SystemCallArchitectures=native
CapabilityBoundingSet=
ReadWritePaths=/opt/webproxied-agent

[Install]
WantedBy=multi-user.target
UNIT
systemctl daemon-reload
acl_timer
if [ -z "$OS_UPDATE_SKIP" ]; then
    install_os_update
fi
if [ -n "$OS_UPDATE_SKIP" ]; then
    OS_UPDATE_SUMMARY="OSの更新: 変えていません（${OS_UPDATE_SKIP}）"
    [ -e "$OS_UPDATE_SCRIPT" ] || OS_UPDATE_SUMMARY="OSの更新: 使えません（${OS_UPDATE_SKIP}）"
fi

echo "WebProxiedへ接続できるか確かめています"
as_agent "$PREFIX/webproxied-agent once" || send_failed

# 入れ直し（トークンの作り直し・版の更新）でも、新しい設定と実行ファイルで動くよう、再起動する
systemctl enable webproxied-agent >/dev/null 2>&1
systemctl restart webproxied-agent
echo "導入しました。WebProxiedのサーバーの画面で、接続できたことを確認してください。"
summary

sshd_hint
}

as_agent() {
    if command -v runuser >/dev/null 2>&1; then
        runuser -u "$AGENT_USER" -- /bin/sh -c "$1"
    else
        su -s /bin/sh -c "$1" "$AGENT_USER"
    fi
}

install_binary() {
    as_agent "set -e
        umask 022
        cd '$PREFIX'
        rm -rf webproxied-agent.new webproxied-agent.update-pending
        cat > webproxied-agent.new
        chmod 0755 webproxied-agent.new
        mv -f webproxied-agent.new webproxied-agent"
}

# send_failed は、WebProxiedへ送れなかったときに、確かめることを出して止める。
send_failed() {
    if [ "$TOKEN_REUSED" = "1" ]; then
        # 画面でトークンを作り直していると、今の設定のトークンは無効になっている
        fail "WebProxiedへ送れませんでした。" \
            "トークンとネットワーク（${API_URL} への接続）を確認してください" \
            "（今の設定のトークンを使い続けました。画面でトークンを作り直した場合は、" \
            "新しいトークンを貼り付けて、実行し直してください）"
    fi
    fail "WebProxiedへ送れませんでした。" \
        "トークンとネットワーク（${API_URL} への接続）を確認してください"
}

# summary は、導入の最後に、足したもの（アクセスログ・SSHの設定・acl のパッケージ）を、空行で区切って出す。
summary() {
    for s in "$LOG_SUMMARY" "$LOG_FILE_SUMMARY" "$JOURNAL_SUMMARY" "$SSH_SUMMARY" "$ACL_PKG_SUMMARY" "$OS_UPDATE_SUMMARY"; do
        [ -n "$s" ] || continue
        echo
        printf '%s\n' "$s"
    done
}

# indent_list は、空白で区切った一覧を、1行に1つ、字下げして出す。
indent_list() {
    for p in $1; do
        printf '  %s\n' "$p"
    done
}

# has_acl は、ディレクトリに、エージェントのユーザーの ACL（ふつう・デフォルト）があるか。
has_acl() {
    getfacl -p --omit-header "$1" 2>/dev/null | grep -q "^\(default:\)\{0,1\}user:${AGENT_USER}:"
}

# remove_acl は、ディレクトリ（と中のファイル）から、エージェントのユーザーの ACL を外す（ほかの項目が無ければ、元の権限に戻す）。無くても止まらない。
# シンボリックリンクは辿らない（find は既定で辿らない）
remove_acl() {
    [ -d "$1" ] || return 0
    command -v setfacl >/dev/null 2>&1 || return 0
    find "$1" \( -type d -o -type f \) 2>/dev/null | while IFS= read -r f; do
        remove_path_acl "$f"
    done
}

# tidy_acl は、3番の口で開いているものの ACL に名前の付いたユーザー・グループが残っていなければ、足したときにできた項目（マスク・デフォルトACL の基本の項目）を外し、
# 元の権限（ACL の無い状態）に戻す。名前の付いた項目が残っていれば（管理者が足したもの）、それは残す。
tidy_acl() {
    command -v getfacl >/dev/null 2>&1 || return 0
    acl="$(getfacl -p --omit-header /proc/self/fd/3 2>/dev/null)" || return 0
    if ! printf '%s\n' "$acl" | grep -Eq '^(default:)?(user|group):[^:]+:'; then
        # ACL を外すと、グループの権限は group の項目のままになり、マスクで絞っていた分が広がることがある
        # （デフォルトACL の下で作られたファイルは、group の項目がディレクトリのグループのビットになり、作成時のモードはマスクだけを絞る）。
        # 外す前の実効の権限（group の項目とマスクの両方にあるもの）を、外した後に戻す
        g="$(printf '%s\n' "$acl" | sed -n 's/^group::\([rwx-]*\).*/\1/p' | head -n 1)"
        m="$(printf '%s\n' "$acl" | sed -n 's/^mask::\([rwx-]*\).*/\1/p' | head -n 1)"
        [ -n "$m" ] || m="rwx"
        eff=""
        for b in r w x; do
            case "$g" in *"$b"*) case "$m" in *"$b"*) eff="${eff}$b" ;; esac ;; esac
        done
        if setfacl -b /proc/self/fd/3 2>/dev/null && [ -n "$g" ]; then
            chmod "g=${eff}" /proc/self/fd/3 2>/dev/null || true
        fi
    elif printf '%s\n' "$acl" | grep -q '^default:' && ! printf '%s\n' "$acl" | grep -Eq '^default:(user|group):[^:]+:'; then
        # デフォルトACL に基本の項目しか残っていない（新しいファイルの権限を、元どおり umask で決めるため外す）
        setfacl -k /proc/self/fd/3 2>/dev/null || true
    fi
}

# have_acl_tools は、setfacl・getfacl があるか。
have_acl_tools() {
    command -v setfacl >/dev/null 2>&1 && command -v getfacl >/dev/null 2>&1
}

# acl_needed は、ACL を足す・外すものがあるか（無ければ、acl のパッケージを入れない）。
acl_needed() {
    [ -z "$LOG_ACL_BEFORE$LOG_FILES_BEFORE$SSH_ACL_BEFORE" ] || return 0
    for d in $LOG_DIRS; do
        [ -d "$d" ] && ! [ -L "$d" ] && return 0
    done
    log_file_targets
    [ -n "$LOG_FILE_TARGETS" ] && return 0
    sshd_targets
    [ -z "$SSHD_TARGETS" ] && return 1
    # shellcheck disable=SC2086
    ! agent_can_read $SSHD_TARGETS
}

# install_acl_pkg は、あるパッケージマネージャーで、acl のパッケージを入れる。
install_acl_pkg() {
    if command -v dnf >/dev/null 2>&1; then
        dnf install -y -q --setopt=retries=2 --setopt=timeout=30 acl
    elif command -v yum >/dev/null 2>&1; then
        yum install -y -q --setopt=retries=2 --setopt=timeout=30 acl
    elif command -v apt-get >/dev/null 2>&1; then
        # パッケージの一覧が古い・無いときだけ、一覧を取り直す
        DEBIAN_FRONTEND=noninteractive apt-get install -y -q --no-install-recommends acl \
            || { DEBIAN_FRONTEND=noninteractive apt-get update -q \
                && DEBIAN_FRONTEND=noninteractive apt-get install -y -q --no-install-recommends acl; }
    elif command -v apk >/dev/null 2>&1; then
        apk add --quiet --no-progress acl
    else
        echo "パッケージマネージャー（dnf・yum・apt-get・apk）が見つかりません"
        return 1
    fi
}

# ensure_acl_tools は、setfacl・getfacl が無く、足す・外すものがあるときに、acl のパッケージを入れる。
# 入れられなくても、導入は止めない（ACL を足さずに、案内する）。結果を ACL_PKG_SUMMARY に入れる。
ensure_acl_tools() {
    ACL_PKG_SUMMARY=""
    have_acl_tools && return 0
    acl_needed || return 0
    echo "acl のパッケージ（setfacl・getfacl）を入れています"
    if install_acl_pkg > "$WORK/acl-install.log" 2>&1 && have_acl_tools; then
        ACL_PKG_SUMMARY="acl のパッケージ: 入れました（setfacl・getfacl）
  アクセスログ・SSHの設定の読み取りを足すため。削除のときも残します。"
    else
        echo "注意: acl のパッケージを入れられませんでした。出力の最後:" >&2
        tail -n 5 "$WORK/acl-install.log" | sed 's/^/  /' >&2 || true
        ACL_PKG_SUMMARY="acl のパッケージ: 自動では入れられませんでした
  パッケージマネージャー・ネットワーク・リポジトリを確かめてください。
  acl のパッケージを入れてから、実行し直すと、読み取りを足せます。"
    fi
}

# add_acl は、ディレクトリ（と中のディレクトリ）に読み取りと通過、中のファイルに読み取り、新しいファイルに引き継ぐデフォルトACL を足す。
# シンボリックリンクは辿らない（find は既定で辿らない）
add_acl() {
    find "$1" \( -type d -o -type f \) 2>/dev/null | while IFS= read -r f; do
        if [ -d "$f" ]; then
            add_user_acl "$f" rx || exit 1
        else
            add_user_acl "$f" r || exit 1
        fi
    done && add_default_acl "$1"
}

add_default_acl() {
    set_default_acl "$1" 3<"$1"
}

set_default_acl() {
    pinned "$1" && setfacl -d -m "u:${AGENT_USER}:r" /proc/self/fd/3
}

# ADD_USER_ACL_FUNC は、add_user_acl の定義（ローテーションの後に付け直す命令にも、同じものを入れる）。
ADD_USER_ACL_FUNC='
pinned() {
    case "$1" in
        /var/log/*) want="$(readlink -f /var/log)${1#/var/log}" ;;
        /etc/ssh/*) want="$(readlink -f /etc/ssh)${1#/etc/ssh}" ;;
        *) want="$1" ;;
    esac
    [ "$(readlink /proc/self/fd/3)" = "$want" ]
}
# add_user_acl は、エージェントのユーザーの ACL（$2: r・rx）を足す。すでにマスクがあれば、マスクに $2 を足し、
# group の項目は、今の実効の権限（group の項目とマスクの両方にあるもの）にする（マスクを広げても、グループの実効の権限が広がらないように。
# デフォルトACL の下で 0600 で作られたログは、group の項目がディレクトリのビットのまま、マスクだけが絞られている）。
add_user_acl() {
    [ -f "$1" ] || [ -d "$1" ] || return 1
    set_user_acl "$1" "$2" 3<"$1"
}

set_user_acl() {
    pinned "$1" || return 1
    acl="$(getfacl -p --omit-header /proc/self/fd/3 2>/dev/null)" || return 1
    mask="$(printf "%s\n" "$acl" | sed -n "s/^mask::\([rwx-]*\).*/\1/p" | head -n 1)"
    if [ -z "$mask" ]; then
        # ACL の無いファイル：マスクは、グループのビットと $2 を合わせたものになる（グループの実効の権限は変わらない）
        setfacl -m "u:${AGENT_USER}:$2" /proc/self/fd/3
        return
    fi
    g="$(printf "%s\n" "$acl" | sed -n "s/^group::\([rwx-]*\).*/\1/p" | head -n 1)"
    new=""
    eff=""
    for b in r w x; do
        case "$mask$2" in *"$b"*) new="${new}$b" ;; esac
        case "$g" in *"$b"*) case "$mask" in *"$b"*) eff="${eff}$b" ;; esac ;; esac
    done
    [ -n "$eff" ] || eff="---"
    setfacl -n -m "u:${AGENT_USER}:$2,g::${eff},m::${new}" /proc/self/fd/3
}
'
eval "$ADD_USER_ACL_FUNC"

# in_list は、空白で区切った一覧に、その語があるか。
in_list() {
    case " $2 " in *" $1 "*) return 0 ;; esac
    return 1
}

# read_logs は、アクセスログを読めるよう、Webサーバーのログのディレクトリに読み取りの ACL を足す。
# 前にこのスクリプトが足したもの（LOG_ACL_BEFORE）でない、管理者が足した ACL は、触らない。
# 結果を LOG_ACL_DIRS・LOG_SUMMARY に入れる。
read_logs() {
    LOG_ACL_DIRS=""
    LOG_SUMMARY=""
    NO_ACL=0
    MANUAL=""

    for d in $LOG_DIRS; do
        # シンボリックリンクのディレクトリは、リンクの先を変えないよう、触らない
        [ -d "$d" ] && ! [ -L "$d" ] || continue
        if ! command -v setfacl >/dev/null 2>&1 || ! command -v getfacl >/dev/null 2>&1; then
            NO_ACL=1
            break
        fi
        if has_acl "$d" && ! in_list "$d" "$LOG_ACL_BEFORE"; then
            # 管理者が足したもの
            MANUAL="${MANUAL:+$MANUAL }$d"
            continue
        fi
        if add_acl "$d" 2>/dev/null; then
            LOG_ACL_DIRS="${LOG_ACL_DIRS:+$LOG_ACL_DIRS }$d"
        else
            # ACL が使えないファイルシステムなど。足しかけたものを戻す
            remove_acl "$d"
            NO_ACL=1
        fi
    done

    # 前に足して、今回は足さないもの（ディレクトリが消えた・ACL を使えなくなった）を外す
    for d in $LOG_ACL_BEFORE; do
        in_list "$d" "$LOG_ACL_DIRS" || remove_acl "$d"
    done

    if [ -n "$LOG_ACL_DIRS" ]; then
        LOG_SUMMARY="ログのディレクトリ: 次のディレクトリに、読み取りだけを足しました（ACL）
$(indent_list "$LOG_ACL_DIRS")"
    elif [ "$NO_ACL" = "0" ] && [ -z "$MANUAL" ]; then
        LOG_SUMMARY="ログのディレクトリ: Webサーバー・php-fpm・MariaDB のログのディレクトリが無いため、何も足していません"
    fi
    if [ -n "$MANUAL" ]; then
        LOG_SUMMARY="${LOG_SUMMARY:+$LOG_SUMMARY
}ログのディレクトリ: 次のディレクトリは、すでに ${AGENT_USER} の ACL があるため、変えていません
$(indent_list "$MANUAL")"
    fi
    if [ "$NO_ACL" = "1" ]; then
        LOG_SUMMARY="${LOG_SUMMARY:+$LOG_SUMMARY
}ログのディレクトリ: ACL を使えないため、一部またはすべてに読み取りを足していません。
  ログ監視を使うには、acl のパッケージを入れてから、実行し直してください。"
    fi
}

# log_file_targets は、読み取りを足すログのファイル（LOG_FILE_PATTERNS のうち、あるふつうのファイル）を LOG_FILE_TARGETS に入れる。
# シンボリックリンクと、空白・引用符を含む名前は、触らない。
log_file_targets() {
    LOG_FILE_TARGETS=""
    for f in $LOG_FILE_PATTERNS; do
        [ -f "$f" ] && ! [ -L "$f" ] || continue
        case "$f" in *[[:space:]\'\"]*) continue ;; esac
        LOG_FILE_TARGETS="${LOG_FILE_TARGETS:+$LOG_FILE_TARGETS }$f"
    done
}

# read_log_files は、システム・php-fpm・MariaDB のログのファイル（/var/log の直下）に、読み取りの ACL を足す。
# 前にこのスクリプトが足したもの（LOG_FILES_BEFORE）でない、管理者が足した ACL は、触らない。
# 結果を LOG_ACL_FILES・LOG_FILE_SUMMARY に入れる。
read_log_files() {
    LOG_ACL_FILES=""
    LOG_FILE_SUMMARY=""
    manual=""
    no_acl=0
    log_file_targets
    for f in $LOG_FILE_TARGETS; do
        if ! have_acl_tools; then
            no_acl=1
            break
        fi
        if has_acl "$f" && ! in_list "$f" "$LOG_FILES_BEFORE"; then
            manual="${manual:+$manual }$f"
            continue
        fi
        if add_user_acl "$f" r 2>/dev/null; then
            LOG_ACL_FILES="${LOG_ACL_FILES:+$LOG_ACL_FILES }$f"
        else
            remove_path_acl "$f"
            no_acl=1
        fi
    done
    for f in $LOG_FILES_BEFORE; do
        in_list "$f" "$LOG_ACL_FILES" || remove_path_acl "$f"
    done

    if [ -n "$LOG_ACL_FILES" ]; then
        LOG_FILE_SUMMARY="ログのファイル: 次のファイルに、読み取りだけを足しました（ACL）
$(indent_list "$LOG_ACL_FILES")
  ・ローテーションで作り直されたファイルには、${ACL_UNIT}.timer（5分ごと）が読み取りを付け直します。"
    fi
    if [ -n "$manual" ]; then
        LOG_FILE_SUMMARY="${LOG_FILE_SUMMARY:+$LOG_FILE_SUMMARY
}ログのファイル: 次のファイルは、すでに ${AGENT_USER} の ACL があるため、変えていません
$(indent_list "$manual")"
    fi
    if [ "$no_acl" = "1" ]; then
        LOG_FILE_SUMMARY="${LOG_FILE_SUMMARY:+$LOG_FILE_SUMMARY
}ログのファイル: ACL を使えないため、一部またはすべてに読み取りを足していません。"
    fi
}

# read_journal は、rsyslog の無い OS（/var/log/syslog・messages が無い）で、journald を読めるよう、
# エージェントのユーザーを systemd-journal のグループに加える。前にこのスクリプトが加えたもの（JOURNAL_BEFORE）だけを外す。
# 結果を JOURNAL_GROUP・JOURNAL_SUMMARY に入れる。
read_journal() {
    JOURNAL_GROUP=""
    JOURNAL_SUMMARY=""
    need=0
    if ! [ -e /var/log/syslog ] && ! [ -e /var/log/messages ] && getent group "$JOURNAL_GROUP_NAME" >/dev/null 2>&1; then
        need=1
    fi
    member=0
    id -nG "$AGENT_USER" 2>/dev/null | tr ' ' '\n' | grep -qx "$JOURNAL_GROUP_NAME" && member=1

    if [ "$need" = "1" ]; then
        if [ "$member" = "1" ]; then
            # 前に加えたもの（記録を引き継ぐ）か、管理者が加えたもの（記録しない）
            [ "$JOURNAL_BEFORE" = "$JOURNAL_GROUP_NAME" ] && JOURNAL_GROUP="$JOURNAL_GROUP_NAME"
        elif usermod -a -G "$JOURNAL_GROUP_NAME" "$AGENT_USER" 2>/dev/null; then
            JOURNAL_GROUP="$JOURNAL_GROUP_NAME"
            JOURNAL_SUMMARY="システムのログ: rsyslog が無いため、journald を読めるよう、${AGENT_USER} を ${JOURNAL_GROUP_NAME} のグループに加えました
  （すべてのシステムのログ〔journald〕を読めます。書き込みはできません）"
        fi
    elif [ "$member" = "1" ] && [ "$JOURNAL_BEFORE" = "$JOURNAL_GROUP_NAME" ]; then
        gpasswd -d "$AGENT_USER" "$JOURNAL_GROUP_NAME" >/dev/null 2>&1 || true
    fi
}

# acl_timer は、ローテーションで作り直されたログのファイルに読み取りを付け直す、root のタイマーを置く（足したものが無ければ、外す）。
# 命令は、root だけが書ける場所（${ACL_SCRIPT}）に置き、エージェントのユーザーが書ける場所には置かない。
acl_timer() {
    if [ -z "$LOG_ACL_DIRS$LOG_ACL_FILES" ]; then
        remove_acl_timer
        return 0
    fi
    install -d -o root -g root -m 0755 "$ACL_SCRIPT_DIR"
    umask 022
    {
        echo '#!/bin/sh'
        echo '# WebProxied Agent: ログのローテーションで作り直されたファイルに、エージェントのユーザーの読み取りの ACL を付け直す。'
        echo "# 導入スクリプト（install.sh）が作る。root で動く（${ACL_UNIT}.timer から、5分ごと）。"
        echo 'set -u'
        echo "AGENT_USER='${AGENT_USER}'"
        echo "LOG_ACL_FILES='${LOG_ACL_FILES}'"
        echo "LOG_ACL_DIRS='${LOG_ACL_DIRS}'"
        printf '%s\n' "$ADD_USER_ACL_FUNC"
        cat <<'SCRIPT'
# readable は、エージェントのユーザーの読み取りが、実効で付いているか。
readable() {
    line="$(getfacl -p --omit-header "$1" 2>/dev/null | grep "^user:${AGENT_USER}:")" || return 1
    case "$line" in
        *"#effective:"*) case "${line##*#effective:}" in *r*) return 0 ;; esac; return 1 ;;
        user:*:r*) return 0 ;;
    esac
    return 1
}
for f in $LOG_ACL_FILES; do
    [ -f "$f" ] && ! [ -L "$f" ] || continue
    readable "$f" || add_user_acl "$f" r 2>/dev/null || true
done
for d in $LOG_ACL_DIRS; do
    [ -d "$d" ] && ! [ -L "$d" ] || continue
    find "$d" -type f 2>/dev/null | while IFS= read -r f; do
        readable "$f" || add_user_acl "$f" r 2>/dev/null || true
    done
done
exit 0
SCRIPT
    } > "$ACL_SCRIPT.new"
    chmod 0755 "$ACL_SCRIPT.new"
    mv -f "$ACL_SCRIPT.new" "$ACL_SCRIPT"
    cat > "/etc/systemd/system/${ACL_UNIT}.service" <<UNIT
[Unit]
Description=WebProxied Agent: ログのローテーションの後に、読み取りの ACL を付け直す

[Service]
Type=oneshot
ExecStart=${ACL_SCRIPT}
TimeoutStartSec=4min
ProtectSystem=strict
ReadWritePaths=/var/log
ProtectHome=read-only
PrivateTmp=yes
PrivateDevices=yes
PrivateNetwork=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectControlGroups=yes
RestrictAddressFamilies=AF_UNIX
CapabilityBoundingSet=CAP_DAC_READ_SEARCH CAP_FOWNER
UNIT
    cat > "/etc/systemd/system/${ACL_UNIT}.timer" <<UNIT
[Unit]
Description=WebProxied Agent: ログの読み取りの ACL を、5分ごとに付け直す

[Timer]
OnBootSec=2min
OnUnitActiveSec=5min

[Install]
WantedBy=timers.target
UNIT
    umask 027
    systemctl daemon-reload
    systemctl enable --now "${ACL_UNIT}.timer" >/dev/null 2>&1 || true
}

# remove_acl_timer は、読み取りを付け直すタイマーと命令を外す。
remove_acl_timer() {
    if command -v systemctl >/dev/null 2>&1; then
        systemctl disable --now "${ACL_UNIT}.timer" >/dev/null 2>&1 || true
    fi
    rm -f "/etc/systemd/system/${ACL_UNIT}.service" "/etc/systemd/system/${ACL_UNIT}.timer" "$ACL_SCRIPT"
    rmdir "$ACL_SCRIPT_DIR" 2>/dev/null || true
}

os_update_running() {
    command -v systemctl >/dev/null 2>&1 || return 1
    case "$(systemctl show --property=ActiveState "${OS_UPDATE_UNIT}.service" 2>/dev/null)" in
        ActiveState=active | ActiveState=activating | ActiveState=deactivating) return 0 ;;
    esac
    return 1
}

os_update_check() {
    if [ -f /etc/debian_version ] && command -v apt-get >/dev/null 2>&1; then
        OS_UPDATE_MANAGER="apt"
    elif command -v dnf >/dev/null 2>&1; then
        OS_UPDATE_MANAGER="dnf"
    else
        OS_UPDATE_SKIP="dnf・apt が無いため"
        return 0
    fi
    for c in setpriv flock timeout awk; do
        command -v "$c" >/dev/null 2>&1 || OS_UPDATE_SKIP="${c} のコマンドが無いため"
    done
}

fetch_os_update() {
    EXPECTED="$(grep " ${OS_UPDATE_ASSET}\$" "$WORK/checksums.txt" | awk '{print $1}')"
    if [ -z "$EXPECTED" ]; then
        OS_UPDATE_SKIP="${SIGNED_VERSION} には無いため"
        return 0
    fi
    curl -fsSL --proto '=https' -o "$WORK/$OS_UPDATE_ASSET" "$BASE/$OS_UPDATE_ASSET"
    ACTUAL="$(sha256sum "$WORK/$OS_UPDATE_ASSET" | awk '{print $1}')"
    [ "$EXPECTED" = "$ACTUAL" ] || fail "OSの更新のスクリプトのSHA-256が一致しません"
    OS_UPDATE_HELPER_VERSION="$(sh "$WORK/$OS_UPDATE_ASSET" version | sed -n "s/^helper=\([0-9]*\) units=${OS_UPDATE_UNITS_VERSION}\$/\1/p")"
    [ -n "$OS_UPDATE_HELPER_VERSION" ] || OS_UPDATE_SKIP="${SIGNED_VERSION} に、導入スクリプトが対応していないため"
}

install_os_update() {
    systemctl stop "${OS_UPDATE_REFRESH_UNIT}.path" "${OS_UPDATE_REFRESH_UNIT}.timer" "${OS_UPDATE_REFRESH_UNIT}.service" >/dev/null 2>&1 || true
    install -d -o root -g root -m 0755 "$ACL_SCRIPT_DIR"
    install -d -o root -g "$AGENT_USER" -m 0750 "$OS_UPDATE_STATE_DIR"
    as_agent "mkdir -p '$PREFIX/os-update'"
    umask 022
    printf '%s\n' "$PUBLIC_KEY_PEM" > "$OS_UPDATE_KEY"
    os_update_refresh_script > "$OS_UPDATE_REFRESH_SCRIPT.new"
    chmod 0755 "$OS_UPDATE_REFRESH_SCRIPT.new"
    mv -f "$OS_UPDATE_REFRESH_SCRIPT.new" "$OS_UPDATE_REFRESH_SCRIPT"
    cat "$WORK/$OS_UPDATE_ASSET" > "$OS_UPDATE_SCRIPT.new"
    chmod 0755 "$OS_UPDATE_SCRIPT.new"
    mv -f "$OS_UPDATE_SCRIPT.new" "$OS_UPDATE_SCRIPT"
    printf '%s\n' "$SIGNED_VERSION" > "$OS_UPDATE_SCRIPT.version"
    cat > "/etc/systemd/system/${OS_UPDATE_UNIT}.service" <<UNIT
[Unit]
Description=WebProxied Agent: WebProxied の画面で依頼された、OSのパッケージの更新
Documentation=https://github.com/cloud-guild/webproxied-agent
StartLimitIntervalSec=0

[Service]
Type=oneshot
ExecStart=${OS_UPDATE_SCRIPT}
TimeoutStartSec=infinity
TimeoutStopSec=15min
KillMode=process
RuntimeDirectory=${OS_UPDATE_UNIT}
RuntimeDirectoryMode=0700
UNIT
    cat > "/etc/systemd/system/${OS_UPDATE_UNIT}.path" <<UNIT
[Unit]
Description=WebProxied Agent: OSのパッケージの更新の依頼を待つ
Documentation=https://github.com/cloud-guild/webproxied-agent

[Path]
PathChanged=${PREFIX}/os-update/request

[Install]
WantedBy=multi-user.target
UNIT
    cat > "/etc/systemd/system/${OS_UPDATE_REFRESH_UNIT}.service" <<UNIT
[Unit]
Description=WebProxied Agent: OSの更新のスクリプトを、署名を確かめて新しくする
Documentation=https://github.com/cloud-guild/webproxied-agent
StartLimitIntervalSec=0

[Service]
Type=oneshot
ExecStart=${OS_UPDATE_REFRESH_SCRIPT}
TimeoutStartSec=3h
ProtectSystem=strict
ReadWritePaths=${ACL_SCRIPT_DIR} ${OS_UPDATE_STATE_DIR} /run
ProtectHome=yes
PrivateTmp=yes
PrivateDevices=yes
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX
CapabilityBoundingSet=CAP_CHOWN CAP_FOWNER CAP_SETUID CAP_SETGID
UNIT
    cat > "/etc/systemd/system/${OS_UPDATE_REFRESH_UNIT}.path" <<UNIT
[Unit]
Description=WebProxied Agent: エージェントの自動更新を待つ（OSの更新のスクリプトを新しくするため）
Documentation=https://github.com/cloud-guild/webproxied-agent

[Path]
PathChanged=${PREFIX}/webproxied-agent

[Install]
WantedBy=multi-user.target
UNIT
    cat > "/etc/systemd/system/${OS_UPDATE_REFRESH_UNIT}.timer" <<UNIT
[Unit]
Description=WebProxied Agent: OSの更新のスクリプトを新しくできなかったときに、やり直す
Documentation=https://github.com/cloud-guild/webproxied-agent

[Timer]
OnCalendar=daily
RandomizedDelaySec=6h
Persistent=true

[Install]
WantedBy=timers.target
UNIT
    umask 027
    systemctl daemon-reload
    stat -c '%i %s %Y %Z' "$PREFIX/webproxied-agent" > "$OS_UPDATE_STATE_DIR/refresh.seen"
    rm -f "$OS_UPDATE_STATE_DIR/refresh.attempt"
    systemctl enable "${OS_UPDATE_UNIT}.path" "${OS_UPDATE_REFRESH_UNIT}.path" "${OS_UPDATE_REFRESH_UNIT}.timer" >/dev/null 2>&1
    systemctl restart "${OS_UPDATE_UNIT}.path" "${OS_UPDATE_REFRESH_UNIT}.path" "${OS_UPDATE_REFRESH_UNIT}.timer"
    printf 'version=%s\nmanager=%s\n' "$OS_UPDATE_HELPER_VERSION" "$OS_UPDATE_MANAGER" > "$OS_UPDATE_STATE_DIR/helper.new"
    chgrp "$AGENT_USER" "$OS_UPDATE_STATE_DIR/helper.new"
    chmod 0640 "$OS_UPDATE_STATE_DIR/helper.new"
    mv -f "$OS_UPDATE_STATE_DIR/helper.new" "$OS_UPDATE_STATE_DIR/helper"
    OS_UPDATE_SUMMARY="OSの更新: 使えます（${OS_UPDATE_MANAGER}。更新するかどうかは、WebProxied の画面で設定します）"
}

remove_os_update() {
    OS_UPDATE_SUMMARY=""
    [ -e "$OS_UPDATE_SCRIPT" ] || [ -e "$OS_UPDATE_STATE_DIR" ] || [ -e "/etc/systemd/system/${OS_UPDATE_UNIT}.path" ] || return 0
    if command -v systemctl >/dev/null 2>&1; then
        systemctl disable --now "${OS_UPDATE_UNIT}.path" >/dev/null 2>&1 || true
        systemctl disable --now "${OS_UPDATE_REFRESH_UNIT}.path" "${OS_UPDATE_REFRESH_UNIT}.timer" >/dev/null 2>&1 || true
        systemctl stop "${OS_UPDATE_REFRESH_UNIT}.service" >/dev/null 2>&1 || true
    fi
    rm -f "/etc/systemd/system/${OS_UPDATE_UNIT}.path" "/etc/systemd/system/${OS_UPDATE_UNIT}.service" \
        "/etc/systemd/system/${OS_UPDATE_REFRESH_UNIT}.path" "/etc/systemd/system/${OS_UPDATE_REFRESH_UNIT}.timer" \
        "/etc/systemd/system/${OS_UPDATE_REFRESH_UNIT}.service" \
        "$OS_UPDATE_SCRIPT" "$OS_UPDATE_SCRIPT.version" "$OS_UPDATE_REFRESH_SCRIPT" "$OS_UPDATE_KEY" \
        "/run/${OS_UPDATE_UNIT}.lock" "/run/${OS_UPDATE_REFRESH_UNIT}.lock"
    rm -rf "${OS_UPDATE_STATE_DIR:?}"
    [ ! -d "$PREFIX" ] || as_agent "rm -rf '$PREFIX/os-update'" || true
    rmdir "$ACL_SCRIPT_DIR" 2>/dev/null || true
    if command -v systemctl >/dev/null 2>&1; then
        systemctl daemon-reload || true
    fi
    OS_UPDATE_SUMMARY="OSの更新: 消しました"
}

os_update_refresh_script() {
    cat <<'OS_UPDATE_REFRESH'
#!/bin/sh
set -u
umask 022
cd /
PATH=/usr/sbin:/usr/bin:/sbin:/bin
LC_ALL=C
LANG=C
export PATH LC_ALL LANG

RELEASES="https://github.com/cloud-guild/webproxied-agent/releases"
ASSET="webproxied-agent-os-update"
UNITS_VERSION=1
AGENT_USER="webproxied-agent"
AGENT_BINARY="/opt/webproxied-agent/webproxied-agent"
CONFIG="/etc/webproxied-agent/agent.conf"
DIR="/usr/local/libexec/webproxied-agent"
SCRIPT="$DIR/os-update"
PUBLIC_KEY="$DIR/release.pub.pem"
INSTALLED="$DIR/os-update.version"
STATE_DIR="/var/lib/webproxied-agent-os-update"
SEEN="$STATE_DIR/refresh.seen"
ATTEMPT="$STATE_DIR/refresh.attempt"
LOCK_FILE="/run/webproxied-agent-os-update.lock"
REFRESH_LOCK="/run/webproxied-agent-os-update-refresh.lock"
MIN_INTERVAL=600
LOCK_LIMIT=7200
SETTLE=5
WORK=""

stop() {
    echo "更新用スクリプトは、今の版のまま使います: $1" >&2
    exit 1
}

retry_later() {
    echo "更新用スクリプトを新しくできませんでした。1日以内にやり直します: $1" >&2
    exit 0
}

auto_update() {
    [ -r "$CONFIG" ] || return 1
    value="$(sed -nE 's/^[[:space:]]*AUTO_UPDATE[[:space:]]*=//p' "$CONFIG" | tail -n 1 | tr -d "\"' \t\r")"
    case "$value" in
        "" | true | 1 | yes) return 0 ;;
    esac
    return 1
}

binary_mark() {
    stat -c '%i %s %Y %Z' "$AGENT_BINARY" 2>/dev/null
}

fetch() {
    (
        ulimit -f 2048
        exec curl -q -fsSL --proto '=https' --proto-redir '=https' --max-redirs 5 --connect-timeout 20 --max-time 120 \
            --retry 3 --retry-delay 5 -o "$WORK/$1" "$2" < /dev/null
    )
}

valid_version() {
    [ "$(printf '%s\n' "$1" | wc -l)" -eq 1 ] && printf '%s\n' "$1" | grep -Eqx 'v[0-9]{1,6}[.][0-9]{1,6}[.][0-9]{1,6}'
}

newer() {
    awk -v a="${1#v}" -v b="${2#v}" 'BEGIN {
        split(a, x, "."); split(b, y, ".")
        for (i = 1; i <= 3; i++) if (x[i] + 0 != y[i] + 0) exit !(x[i] + 0 > y[i] + 0)
        exit 1
    }'
}

verify_signature() {
    for c in openssl openssl3; do
        if command -v "$c" > /dev/null 2>&1 && "$c" pkeyutl -help 2>&1 | grep -q -- '-rawin'; then
            "$c" pkeyutl -verify -pubin -inkey "$PUBLIC_KEY" -rawin -in "$WORK/checksums.txt" -sigfile "$WORK/checksums.txt.sig" > /dev/null 2>&1
            return
        fi
    done
    return 1
}

number() {
    printf '%s\n' "$2" | sed -nE "s/^(.* )?$1=([0-9]{1,6})( .*)?\$/\\2/p"
}

place() {
    cat > "$1.new" && chmod "$2" "$1.new" && { [ -z "$3" ] || chgrp "$3" "$1.new"; } && sync "$1.new" && mv -f "$1.new" "$1"
}

finish() {
    printf '%s\n' "$MARK" > "$SEEN"
    exit 0
}

main() {
    [ -f "$SCRIPT" ] && [ -f "$INSTALLED" ] && [ -f "$PUBLIC_KEY" ] && [ -d "$STATE_DIR" ] || exit 0
    exec 8> "$REFRESH_LOCK"
    flock -n 8 || exit 0
    sleep "$SETTLE"
    MARK="$(binary_mark)"
    [ -n "$MARK" ] && [ "$MARK" != "$(cat "$SEEN" 2>/dev/null)" ] || exit 0
    auto_update || exit 0
    now="$(date -u +%s)"
    last="$(cat "$ATTEMPT" 2>/dev/null)"
    if [ -n "$last" ] && [ "$last" -le "$now" ] && [ "$((now - last))" -lt "$MIN_INTERVAL" ]; then
        exit 0
    fi
    echo "$now" > "$ATTEMPT"

    WORK="$(mktemp -d /tmp/webproxied-agent-refresh.XXXXXX)" || exit 1
    trap 'rm -rf "$WORK"' EXIT
    trap 'exit 1' TERM INT HUP
    current="$(cat "$INSTALLED")"
    valid_version "$current" || stop "今の版が分かりません"

    fetch checksums.txt "$RELEASES/latest/download/checksums.txt" && fetch checksums.txt.sig "$RELEASES/latest/download/checksums.txt.sig" \
        || retry_later "公開されている版を取得できませんでした"
    verify_signature || stop "署名を確かめられませんでした"
    version="$(sed -n '1s/^version: //p' "$WORK/checksums.txt")"
    valid_version "$version" || stop "署名された版の形が正しくありません"
    newer "$version" "$current" || finish
    expected="$(sed -nE "s/^([0-9a-f]{64})  $ASSET\$/\\1/p" "$WORK/checksums.txt")"
    [ "${#expected}" -eq 64 ] || stop "$version に、更新用スクリプトがありません"

    fetch script "$RELEASES/download/$version/$ASSET" || retry_later "$version の更新用スクリプトを取得できませんでした"
    [ "$(sha256sum < "$WORK/script" | cut -d ' ' -f 1)" = "$expected" ] || stop "$version の更新用スクリプトのハッシュが一致しません"
    [ "$(head -n 1 "$WORK/script")" = "#!/bin/sh" ] && sh -n "$WORK/script" 2>/dev/null || stop "$version の更新用スクリプトの構文が正しくありません"
    about="$(setpriv --reuid=65534 --regid=65534 --clear-groups --no-new-privs timeout 10 sh -s version < "$WORK/script" 2>/dev/null)" \
        || stop "$version の更新用スクリプトを起動できません"
    helper="$(number helper "$about")"
    units="$(number units "$about")"
    [ -n "$helper" ] && [ -n "$units" ] || stop "$version の更新用スクリプトの版が分かりません"
    if [ "$units" != "$UNITS_VERSION" ]; then
        echo "$version の更新用スクリプトには、サービスの定義の変更が要ります。導入のコマンドを実行し直してください" >&2
        finish
    fi

    exec 9> "$LOCK_FILE"
    flock -w "$LOCK_LIMIT" 9 || retry_later "OSの更新が終わりませんでした"
    auto_update || exit 0
    installed_helper="$(sed -n 's/^version=//p' "$STATE_DIR/helper")"
    [ "$helper" -ge "${installed_helper:-0}" ] || stop "$version の更新用スクリプトが、今のものより古い版です"
    manager="$(sed -n 's/^manager=//p' "$STATE_DIR/helper")"
    place "$SCRIPT" 0755 "" < "$WORK/script" || stop "置き換えられませんでした"
    echo "$version" | place "$INSTALLED" 0644 "" || stop "版を記録できませんでした"
    printf 'version=%s\nmanager=%s\n' "$helper" "$manager" | place "$STATE_DIR/helper" 0640 "$AGENT_USER" || stop "版を記録できませんでした"
    echo "更新用スクリプトを、$current から $version にしました"
    finish
}

main
OS_UPDATE_REFRESH
}

# dev_host は、URL の送り先が開発環境か（localhost・ループバック・プライベートIPv4・.localhost・.test・.internal）。
dev_host() {
    h="${1#*://}"
    h="${h%%/*}"
    h="${h%%\?*}"
    h="${h%%#*}"
    h="${h##*@}"
    case "$h" in
        \[*) h="${h#\[}"; h="${h%%]*}" ;;
        *) h="${h%%:*}" ;;
    esac
    h="$(printf '%s' "$h" | tr 'A-Z' 'a-z')"
    case "$h" in
        localhost|*.localhost|*.test|*.internal|::1) return 0 ;;
    esac
    # 数字と点だけ（IPv4）のときだけ、アドレスの範囲で判断する（10.example.com などを許さない）
    case "$h" in
        ""|*[!0-9.]*) return 1 ;;
    esac
    case "$h" in
        127.*|10.*|192.168.*|172.1[6-9].*|172.2[0-9].*|172.3[01].*) return 0 ;;
    esac
    return 1
}

# uninstall は、エージェントを削除する。ログのディレクトリ・SSHの設定からは、エージェントのユーザーの ACL を外す
# （ユーザーを消すと、残った ACL は意味を持たないため、記録に無いものも外す）。acl のパッケージは残す。
uninstall() {
    if command -v systemctl >/dev/null 2>&1; then
        systemctl disable --now webproxied-agent >/dev/null 2>&1 || true
    fi
    remove_acl_timer
    remove_os_update
    for d in $LOG_DIRS $LOG_ACL_BEFORE; do
        remove_acl "$d"
    done
    log_file_targets
    for f in $LOG_FILE_TARGETS $LOG_FILES_BEFORE; do
        remove_path_acl "$f"
    done
    if [ "$JOURNAL_BEFORE" = "$JOURNAL_GROUP_NAME" ]; then
        gpasswd -d "$AGENT_USER" "$JOURNAL_GROUP_NAME" >/dev/null 2>&1 || true
    fi
    sshd_targets
    for p in $SSHD_TARGETS $SSH_ACL_BEFORE; do
        remove_path_acl "$p"
    done
    rm -rf "$PREFIX" "$CONFIG_DIR" /etc/systemd/system/webproxied-agent.service
    if command -v systemctl >/dev/null 2>&1; then
        systemctl daemon-reload || true
    fi
    userdel_error=""
    if id "$AGENT_USER" >/dev/null 2>&1; then
        userdel_error="$(userdel "$AGENT_USER" 2>&1)" || true
    fi
    user_left=0
    if id "$AGENT_USER" >/dev/null 2>&1; then
        user_left=1
    fi
    getent group "$AGENT_USER" >/dev/null 2>&1 && { groupdel "$AGENT_USER" 2>/dev/null || true; }
    echo "削除しました:"
    echo "  サービス"
    echo "  ${PREFIX}"
    echo "  ${CONFIG_DIR}"
    [ "$user_left" = "1" ] || echo "  ユーザー ${AGENT_USER}"
    echo "  ログのディレクトリ・ファイルとSSHの設定の読み取り（${ACL_UNIT}.timer を含む）"
    [ -z "$OS_UPDATE_SUMMARY" ] || echo "  OSの更新の仕組み（${OS_UPDATE_UNIT}.path・${OS_UPDATE_SCRIPT}・${OS_UPDATE_STATE_DIR}）"
    if [ "$user_left" = "1" ]; then
        echo "消せなかったもの:"
        echo "  ユーザー ${AGENT_USER}"
        [ -z "$userdel_error" ] || echo "  理由: ${userdel_error}"
        echo "  このユーザーの処理（ps -u ${AGENT_USER} で確かめられます）が終わってから、次のコマンドで消してください:"
        echo "    sudo userdel ${AGENT_USER}"
    fi
}

# agent_can_read は、エージェントのユーザーが、すべて読めるか（ディレクトリは、一覧と通過も要る）。
# 名前は sshd_targets が選んだもの（空白・引用符を含まない）だけを渡す。
agent_can_read() {
    script=""
    for f; do
        script="${script}[ -r '$f' ] || exit 1; if [ -d '$f' ]; then [ -x '$f' ] || exit 1; fi; "
    done
    script="${script}exit 0"
    as_agent "$script" 2>/dev/null
}

# sshd_targets は、読み取りを足す候補（sshd_config・sshd_config.d・その中の *.conf。この順）を SSHD_TARGETS に入れる。
# シンボリックリンクと、空白・引用符を含む名前は、触らない。
sshd_targets() {
    SSHD_TARGETS=""
    [ -f "$SSHD_CONFIG" ] && ! [ -L "$SSHD_CONFIG" ] || return 0
    SSHD_TARGETS="$SSHD_CONFIG"
    if [ -d "$SSHD_CONFIG.d" ] && ! [ -L "$SSHD_CONFIG.d" ]; then
        SSHD_TARGETS="$SSHD_TARGETS $SSHD_CONFIG.d"
        for f in "$SSHD_CONFIG.d"/*.conf; do
            if ! [ -f "$f" ] || [ -L "$f" ]; then
                continue
            fi
            case "$f" in *[[:space:]\'\"]*) continue ;; esac
            SSHD_TARGETS="$SSHD_TARGETS $f"
        done
    fi
}

# add_path_acl は、ファイルに読み取り、ディレクトリに読み取りと通過と、新しいファイルに引き継ぐデフォルトACL を足す。
add_path_acl() {
    if [ -d "$1" ]; then
        add_user_acl "$1" rx && add_default_acl "$1"
    else
        add_user_acl "$1" r
    fi
}

# remove_path_acl は、ファイル・ディレクトリから、エージェントのユーザーの ACL を外す（ほかの項目が無ければ、元の権限に戻す）。無くても止まらない。
remove_path_acl() {
    [ -e "$1" ] && ! [ -L "$1" ] || return 0
    [ -f "$1" ] || [ -d "$1" ] || return 0
    command -v setfacl >/dev/null 2>&1 || return 0
    { drop_acl "$1" 3<"$1"; } 2>/dev/null || true
}

# drop_acl は、3番の口で開いているものから外す。
# -n: マスクを計算し直さない（計算し直すと、group の項目まで広がり、グループの実効の権限が広がることがある）
drop_acl() {
    pinned "$1" || return 1
    setfacl -n -x "u:${AGENT_USER}" /proc/self/fd/3 || true
    if [ -d /proc/self/fd/3 ]; then
        setfacl -n -x "d:u:${AGENT_USER}" /proc/self/fd/3 || true
    fi
    tidy_acl
}

# read_sshd は、SSHの設定を、エージェントのユーザーが読めないときに、読めないものにだけ読み取りの ACL を足す。
# 前にこのスクリプトが足したもの（SSH_ACL_BEFORE）は、一度外してから確かめ直す（今は読めるなら、足さない）。
# 管理者が足した ACL は、触らない。結果を SSH_ACL_PATHS・SSH_SUMMARY・SSH_HINT に入れる。
read_sshd() {
    SSH_ACL_PATHS=""
    SSH_SUMMARY=""
    SSH_HINT=0
    manual=""
    sshd_targets

    if ! have_acl_tools; then
        # 足すことも外すこともできない。記録は残す（acl のパッケージを入れて実行し直したときに外せるよう）
        for p in $SSH_ACL_BEFORE; do
            [ -e "$p" ] && SSH_ACL_PATHS="${SSH_ACL_PATHS:+$SSH_ACL_PATHS }$p"
        done
        # shellcheck disable=SC2086
        if [ -z "$SSHD_TARGETS" ]; then
            SSH_SUMMARY="SSHの設定: sshd の設定ファイル（${SSHD_CONFIG}）が無いため、何も足していません"
        elif agent_can_read $SSHD_TARGETS; then
            SSH_SUMMARY="SSHの設定: ${AGENT_USER} のユーザーが読めるため、何も足していません"
        else
            SSH_HINT=1
            SSH_SUMMARY="SSHの設定: ACL を使えないため、読み取りを足していません"
        fi
        return 0
    fi

    for p in $SSH_ACL_BEFORE; do
        remove_path_acl "$p"
    done
    # sshd_config.d に前に足したデフォルトACL から引き継いだ、中のファイルの ACL も、このスクリプトが足したものとして扱う
    if in_list "$SSHD_CONFIG.d" "$SSH_ACL_BEFORE"; then
        for p in $SSHD_TARGETS; do
            case "$p" in "$SSHD_CONFIG.d"/*) remove_path_acl "$p" ;; esac
        done
    fi
    if [ -z "$SSHD_TARGETS" ]; then
        SSH_SUMMARY="SSHの設定: sshd の設定ファイル（${SSHD_CONFIG}）が無いため、何も足していません"
        return 0
    fi

    for p in $SSHD_TARGETS; do
        if has_acl "$p"; then
            # 管理者が足したもの
            manual="${manual:+$manual }$p"
            continue
        fi
        agent_can_read "$p" && continue
        if add_path_acl "$p" 2>/dev/null; then
            SSH_ACL_PATHS="${SSH_ACL_PATHS:+$SSH_ACL_PATHS }$p"
        else
            # ACL が使えないファイルシステムなど。足しかけたものを戻す
            remove_path_acl "$p"
        fi
    done

    # 足した後に、読めるかを確かめる
    # shellcheck disable=SC2086
    agent_can_read $SSHD_TARGETS || SSH_HINT=1

    if [ -n "$SSH_ACL_PATHS" ]; then
        SSH_SUMMARY="SSHの設定: 次のファイル・ディレクトリに、読み取りだけを足しました（ACL）
$(indent_list "$SSH_ACL_PATHS")
  ・openssh-server の更新でファイルが置き換わると、足した読み取りが消えることがあります。
    そのとき（画面のSSHの設定が「確認できず」になったとき）は、
    導入のコマンドを実行し直してください。
  ・ACL を足すと、ls・stat で表示される権限が 0600 から 0640 のように変わります
    （実際にグループが読めるようにはなりません）。
    CIS・OpenSCAP などの「sshd_config の権限は 0600」の確認で指摘されて気になる場合は、
    --uninstall（または sudo setfacl -x u:webproxied-agent <ファイル>）で外せます
    （外すと、画面のSSHの設定は「確認できず」になります）。"
    elif [ "$SSH_HINT" = "0" ] && [ -z "$manual" ]; then
        SSH_SUMMARY="SSHの設定: ${AGENT_USER} のユーザーが読めるため、何も足していません"
    fi
    if [ -n "$manual" ]; then
        SSH_SUMMARY="${SSH_SUMMARY:+$SSH_SUMMARY
}SSHの設定: 次のものは、すでに ${AGENT_USER} の ACL があるため、変えていません
$(indent_list "$manual")"
    fi
}

# sshd_hint は、読み取りを自動で足せず、エージェントのユーザーが SSHの設定を読めないときだけ、手で足す手順を案内する。
sshd_hint() {
    [ "$SSH_HINT" = "1" ] || return 0
    echo
    echo "注意: webproxied-agent のユーザーが、sshd の設定（${SSHD_CONFIG} など）を読めないため、"
    echo "WebProxiedの画面で、SSHの設定は「確認できず」になります。"
    echo "読めるようにするには（任意）、次を実行してください。"
    echo "読み取りだけを足します（書き込みや、ほかのファイルの読み取りは増えません）。"
    echo "  sudo setfacl -m u:webproxied-agent:r ${SSHD_CONFIG}"
    if [ -d "$SSHD_CONFIG.d" ]; then
        echo "  sudo setfacl -m u:webproxied-agent:rx ${SSHD_CONFIG}.d"
        echo "  sudo setfacl -m u:webproxied-agent:r ${SSHD_CONFIG}.d/*.conf"
    fi
    echo "  sudo systemctl restart webproxied-agent    # すぐに画面へ反映する"
    if ! have_acl_tools; then
        echo "  （setfacl が無いときは、先に acl のパッケージを入れてください）"
    fi
    echo "openssh-server を更新すると、足した読み取りは消えることがあります。"
    echo "そのときと、${SSHD_CONFIG}.d にファイルを足した後は、もう一度実行してください。"
}

main "$@"
