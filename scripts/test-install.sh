#!/bin/sh
set -eu

if [ "${INSTALL_TEST:-}" != "1" ]; then
    echo "使い捨ての環境で、INSTALL_TEST=1 を付けて実行してください（エージェントを入れ、最後に消します）。" >&2
    echo "  sudo INSTALL_TEST=1 sh scripts/test-install.sh [置き換えて試す実行ファイル]" >&2
    exit 2
fi
[ "$(id -u)" = "0" ] || { echo "root で実行してください" >&2; exit 2; }
[ ! -e /opt/webproxied-agent ] || { echo "エージェントが入っている環境では実行できません" >&2; exit 2; }

BINARY="${1:-}"
INSTALL="$(cd "$(dirname "$0")/.." && pwd)/packaging/install.sh"
AGENT=/opt/webproxied-agent/webproxied-agent
CONFIG=/etc/webproxied-agent/agent.conf
AGENT_USER=webproxied-agent
URL=http://127.0.0.1:18080
WORK="$(mktemp -d)"
SERVER=""
BUSY=""

finish() {
    [ -z "$BUSY" ] || kill "$BUSY" 2>/dev/null || true
    [ -z "$SERVER" ] || kill "$SERVER" 2>/dev/null || true
    rm -rf "$WORK"
}
trap finish EXIT

fail() {
    echo "失敗: $1" >&2
    echo "--- 直前の出力" >&2
    tail -n 30 "$WORK/out" >&2 || true
    echo "--- サービスの記録" >&2
    journalctl -u webproxied-agent --no-pager -o cat 2>/dev/null | tail -n 20 >&2 || true
    exit 1
}

step() {
    echo "== $1"
}

wait_report() {
    : > "$WORK/reports"
    i=0
    until grep -qx "$1" "$WORK/reports"; do
        i=$((i + 1))
        [ "$i" -le 60 ] || fail "$1 からの送信が届かない"
        sleep 1
    done
}

active() {
    [ "$(systemctl is-active "$1")" = "active" ] || fail "$1 が動いていない"
}

has_acl() {
    getfacl -Rnp /var/log /etc/ssh 2>/dev/null | grep "^\(default:\)\?user:$1:" > /dev/null
}

gone() {
    for p; do
        [ ! -e "$p" ] || fail "$p が残っている"
    done
}

cat > "$WORK/app.py" <<'PY'
import http.server
import json
import sys


class App(http.server.BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        ok = self.headers.get("Authorization") == "Bearer wpa_installtest"
        if ok:
            with open(sys.argv[1], "a") as f:
                f.write(body["agent_version"] + "\n")
        data = json.dumps({"server_id": 1, "interval_seconds": 30, "auto_update": False}).encode()
        self.send_response(200 if ok else 401)
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)


http.server.ThreadingHTTPServer(("127.0.0.1", 18080), App).serve_forever()
PY
: > "$WORK/reports"
: > "$WORK/out"
python3 "$WORK/app.py" "$WORK/reports" &
SERVER=$!
sleep 1
echo wpa_installtest > "$WORK/token"

step "新しく入れる"
sh "$INSTALL" --api-url "$URL" --token-file "$WORK/token" > "$WORK/out" 2>&1 || fail "導入できない"
active webproxied-agent
version="$("$AGENT" version)"
wait_report "$version"
pid="$(systemctl show -p MainPID --value webproxied-agent)"
[ "$(ps -o user:32= -p "$pid" | tr -d ' ')" = "$AGENT_USER" ] || fail "エージェントのユーザーで動いていない"
[ "$(stat -c '%a %G' "$CONFIG")" = "640 $AGENT_USER" ] || fail "設定の権限が違う: $(stat -c '%a %G' "$CONFIG")"
echo "$version"

if [ -n "$BINARY" ]; then
    step "このコードで作った実行ファイルに置き換える"
    systemctl stop webproxied-agent
    install -o "$AGENT_USER" -g "$AGENT_USER" -m 0755 "$BINARY" "$AGENT"
    systemctl start webproxied-agent
    wait_report "$("$AGENT" version)"
    active webproxied-agent
fi

step "トークンを入れずに、入れ直す"
before="$(grep '^TOKEN=' "$CONFIG" | sha256sum)"
setsid sh "$INSTALL" --api-url "$URL" < /dev/null > "$WORK/out" 2>&1 || fail "入れ直せない"
[ "$before" = "$(grep '^TOKEN=' "$CONFIG" | sha256sum)" ] || fail "トークンが変わった"
active webproxied-agent
wait_report "$version"

step "OSの更新の仕組みを足す"
setsid sh "$INSTALL" --api-url "$URL" --enable-os-update < /dev/null > "$WORK/out" 2>&1 || fail "仕組みを足せない"
active webproxied-agent-os-update.path
active webproxied-agent

step "消す"
uid="$(id -u "$AGENT_USER")"
has_acl "$uid" || fail "読み取りの権限が足されていない"
sh "$INSTALL" --uninstall > "$WORK/out" 2>&1 || fail "消せない"
gone /opt/webproxied-agent /etc/webproxied-agent /etc/systemd/system/webproxied-agent.service \
    /usr/local/libexec/webproxied-agent /var/lib/webproxied-agent-os-update
! id "$AGENT_USER" > /dev/null 2>&1 || fail "ユーザーが残っている"
grep -qx "  ユーザー $AGENT_USER" "$WORK/out" || fail "ユーザーを消したことを表示しない"
! has_acl "$uid" || fail "読み取りの権限が残っている"

step "ユーザーの処理が残っているときに消す"
sh "$INSTALL" --api-url "$URL" --token-file "$WORK/token" > "$WORK/out" 2>&1 || fail "もう一度入れられない"
setpriv --reuid "$AGENT_USER" --regid "$AGENT_USER" --clear-groups sleep 300 &
BUSY=$!
sleep 1
sh "$INSTALL" --uninstall > "$WORK/out" 2>&1 || fail "消せない"
id "$AGENT_USER" > /dev/null 2>&1 || fail "使用中のユーザーが消えた"
grep -qx "消せなかったもの:" "$WORK/out" || fail "残ったことを表示しない"
! sed '/^消せなかったもの:/,$d' "$WORK/out" | grep -qx "  ユーザー $AGENT_USER" || fail "消したと表示している"
kill "$BUSY"
wait "$BUSY" 2>/dev/null || true
BUSY=""
userdel "$AGENT_USER"

echo "すべて成功しました"
