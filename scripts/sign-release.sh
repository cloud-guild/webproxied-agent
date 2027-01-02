#!/bin/sh
# リリース（下書き）を手元で作り直してハッシュを照らし合わせ、一致したときだけ checksums.txt に署名し、公開する。
# 秘密鍵は手元で使い、GitHubへは送らない。ビルドの環境（GitHub Actions）が乗っ取られても、作り直した結果と違えば署名しない。
#   sh scripts/sign-release.sh v1.2.3 ~/secure/webproxied-agent-release.key
# OpenSSL 3.0以降・GitHub CLI（gh）・Docker（ビルドの環境をそろえる）が必要。
set -eu
TAG="${1:?リリースのタグを指定してください（例: v1.2.3）}"
KEY="${2:?秘密鍵を指定してください}"
REPO="cloud-guild/webproxied-agent"

case "$TAG" in
    v[0-9]*) ;;
    *) echo "エラー: タグは v1.2.3 の形で指定してください: ${TAG}" >&2; exit 2 ;;
esac
case "$TAG" in
    *[!A-Za-z0-9.-]*) echo "エラー: タグに使えない文字があります: ${TAG}" >&2; exit 2 ;;
esac

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

gh release download "$TAG" --repo "$REPO" --pattern checksums.txt --dir "$WORK"

# タグのコードを取り出し、リリースと同じ方法で作り直す
git clone --quiet --depth 1 --branch "$TAG" "https://github.com/${REPO}.git" "$WORK/src"

LOCAL="$(git rev-parse --verify --quiet "refs/tags/${TAG}^{commit}")" || {
    echo "エラー: 手元のリポジトリに、タグ ${TAG} がありません。このリポジトリの中で、タグを付けた後に実行してください。" >&2
    exit 1
}
REMOTE="$(git -C "$WORK/src" rev-parse HEAD)"
if [ "$LOCAL" != "$REMOTE" ]; then
    echo "エラー: タグ ${TAG} の指すコミットが、手元（${LOCAL}）と GitHub（${REMOTE}）で違います。署名しません。" >&2
    exit 1
fi

GO_VERSION="$(sed -n 's/^toolchain go\([0-9.]*\)$/\1/p' "$WORK/src/go.mod")"
[ -n "$GO_VERSION" ] || { echo "エラー: go.mod の toolchain を読めません。署名しません。" >&2; exit 1; }
GO_IMAGE="golang:${GO_VERSION}-bookworm"
docker run --rm -v "$WORK/src":/src -w /src -e CGO_ENABLED=0 "$GO_IMAGE" sh -c "
  for arch in amd64 arm64; do
    GOOS=linux GOARCH=\$arch go build -trimpath -buildvcs=false -ldflags '-s -w -X main.version=${TAG}' -o dist/webproxied-agent_linux_\$arch ./cmd/webproxied-agent
  done"
cp "$WORK/src/packaging/os-update.sh" "$WORK/src/dist/webproxied-agent-os-update"
(cd "$WORK/src/dist" && { echo "version: ${TAG}"; sha256sum webproxied-agent_linux_* webproxied-agent-os-update; }) > "$WORK/rebuilt.txt"

if ! diff -u "$WORK/rebuilt.txt" "$WORK/checksums.txt"; then
    echo "エラー: 手元で作り直した結果と、リリースのchecksums.txtが一致しません。署名しません。" >&2
    exit 1
fi

echo "作り直した結果と一致しました。署名します:"
cat "$WORK/checksums.txt"

openssl pkeyutl -sign -inkey "$KEY" -rawin -in "$WORK/checksums.txt" -out "$WORK/checksums.txt.sig"
openssl pkey -in "$KEY" -pubout > "$WORK/pub.pem"
openssl pkeyutl -verify -pubin -inkey "$WORK/pub.pem" -rawin -in "$WORK/checksums.txt" -sigfile "$WORK/checksums.txt.sig"

gh release upload "$TAG" "$WORK/checksums.txt.sig" --repo "$REPO" --clobber
gh release edit "$TAG" --repo "$REPO" --draft=false
echo "署名を添付して、公開しました: $TAG"
