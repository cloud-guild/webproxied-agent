# WebProxied Agent

[WebProxied](https://webproxied.com) のエージェントです。サーバーに常駐し、サーバーの情報を集めて、WebProxiedへHTTPSで送ります。

- **読み取りだけ**を行います。例外は「[OSの更新](#osの更新)」で、WebProxiedの画面で設定するか操作したときだけ、パッケージの更新と再起動を行います。任意のコマンドを実行する機能はありません。
- 専用のユーザー `webproxied-agent` で動き、そのユーザーが読めるものだけを読みます。
- エージェントから送るだけなので、受信用のポートを開ける必要はありません。

## 対応する環境

- Ubuntu 22.04以降・Debian 12以降・RHEL／Rocky Linux／AlmaLinux 9以降・Amazon Linux 2023（amd64・arm64）
- systemd と OpenSSL 3.0以降が必要です。RHEL系 8 では、EPEL の `openssl3` を入れれば使えます（`sudo dnf install epel-release && sudo dnf install openssl3`）。

## 導入

WebProxiedのサーバーの画面に表示されるコマンドを実行し、画面のトークンを貼り付けます。

```sh
curl -fsSL https://webproxied.com/agent/install.sh | sudo sh
```

- 実行ファイルは GitHub Releases から取得し、当社の署名を検証してから入れます。
- ログとSSHの設定を読めるよう、専用のユーザーに読み取りだけの権限（ACL）を足します。`setfacl` が無ければ、`acl` のパッケージも入れます。
- 入れ直すときも、同じコマンドです。トークンを聞かれたら、何も入れずにEnterで、今のトークンを使い続けます。
- 端末の無い環境（cloud-init・Ansibleなど）では、`--token-file <ファイル>` でトークンを渡します。

## 削除

```sh
curl -fsSL https://webproxied.com/agent/install.sh | sudo sh -s -- --uninstall
```

サービス・ファイル・専用のユーザー・導入のコマンドが足した読み取りの権限・OSの更新の仕組みを消します。OSの更新の実行中は、削除できません。

`acl` のパッケージと、手で足した読み取りの権限は残ります。手で足した権限は、削除の前に `sudo setfacl -x u:webproxied-agent <ファイル>` で外してください。

## 集める情報

| いつ | 何を |
|---|---|
| 1分ごと | ホスト名・OSとカーネルの版・CPU・ロードアベレージ・メモリ・スワップ・ディスク・プロセスの数・時刻の同期・OOMの回数・稼働時間・IPアドレス |
| 画面で指定したとき | サービスの状態、ログの集計 |
| 起動の後と、WebProxiedが求めたとき | パッケージ・ミドルウェア・サービスの一覧、SSHの設定、再起動を待っている更新、指定したディレクトリのライブラリ（Composer・npm・WordPress）の名前と版、アプリケーションとログの場所の候補 |

- ファイルの中身（`.env`・`wp-config.php`・設定ファイルなど）と、ログの本文の全文は送りません。
- 場所の候補は、Web サーバー・PHP・MariaDB の設定と、よくある場所から探し、パス・種類・ドメイン名・読めるかを送ります。画面で加えたものだけを集計します。
- EC2 では、インスタンスID・リージョン・AWSのアカウントIDを、インスタンスメタデータ（IMDSv2）から読んで送ります。

### ログ

`/var/log` の下のログと journald だけを読み、次の件数を数えます。

| ログ | 数えるもの |
|---|---|
| nginx・Apache のアクセスログ | 件数・4xx・5xx |
| nginx・Apache のエラーログ | 重大度ごとの件数、上流のタイムアウト・接続の失敗、Too many open files |
| PHP のエラーログ | Fatal error・Parse error・Warning |
| php-fpm のエラーログ・slowlog | pm.max_children に達した回数・ERROR・WARNING、遅いリクエスト |
| MariaDB（MySQL）のエラーログ・スロークエリログ | ERROR・Too many connections・InnoDB の破損・クラッシュからの回復、スロークエリ |
| システムのログ | ディスクの I/O エラー・ファイルシステムのエラー・OOM・segfault・systemd のユニットの失敗 |
| 認証のログ | SSH のログインの失敗と、同じIPアドレスからの失敗の最大の件数、sudo の失敗 |

あわせて、多かったものを、それぞれ20件まで件数つきで送ります。

- **アクセスログ**
  - 多いリクエスト（メソッド・パス・状態のコードの区分）。パスは、クエリ文字列を除き、数字の並び・ID・メールアドレスなどを伏せます。
  - 多い送信元IPアドレスと User-Agent。送信元IPアドレスには、そこからの多いリクエストと User-Agent も付けます。
- **そのほかのログ**
  - 多いメッセージの型。日時・IPアドレス・メールアドレス・URL・数字の並び・引用符の中の値・パスワードやトークンの値などを、記号に置き換えたものです。ユーザー名は、システム・認証のログと、`/home/` の下の名前を伏せます。
  - 伏せるのは、決まった形のものだけです。アプリケーションがログに書いた文、ファイルの場所、エラー番号、スロークエリの表や列の名前などは、そのまま送ることがあります。

WebProxied 自身の診断・監視のアクセスは、nginx・Apache のログの集計から除きます。

## 読めないとき

専用のユーザーが読めないものは、画面で「確認できず」になります。

- **ログ**：導入のコマンドが、nginx・Apache・php-fpm・MariaDB（MySQL）・システム・認証のログに、読み取りの権限を足します。後からミドルウェアを入れたときは、導入のコマンドを実行し直してください。ログのローテーションの後は、5分ごとのタイマーが権限を付け直します。
  - 権限を足すのは、`/var/log/nginx` などの標準の場所だけです。`/var/log` の下のほかの場所のログには、手で読み取りの権限を与えてください。`/var/log` の外のログは読みません。
  - syslog・messages の無い OS では、専用のユーザーを `systemd-journal` のグループに加えます（journald のすべての記録を読めます）。
- **SSHの設定**：`openssh-server` の更新で権限が戻り、読めなくなることがあります。導入のコマンドを実行し直してください。
  - 権限を足すと、`sshd_config` の表示が `0600` から `0640` のように変わります（実際にグループが読めるようにはなりません）。セキュリティの検査で指摘されて外したいときは、`sudo setfacl -x u:webproxied-agent <ファイル>` を実行します。
- **アプリケーションのディレクトリ**：一般的な権限（ディレクトリ755・ファイル644）なら読めます。読めないときは、必要なファイルと、そこまでのディレクトリにだけ権限を与えてください。`.env`・`wp-config.php` には与えないでください。

  ```sh
  sudo setfacl -m u:webproxied-agent:x /var/www
  sudo setfacl -m u:webproxied-agent:rx /var/www/example
  sudo setfacl -m u:webproxied-agent:r /var/www/example/composer.lock /var/www/example/composer.json
  ```

## OSの更新

WebProxiedの画面から、パッケージの更新（`dnf upgrade`・`apt upgrade` の範囲）と再起動ができます。画面で設定するか操作するまで、更新も再起動もしません。

- 更新は、root で動く専用のスクリプトが行います。受け付けるのは、更新・再起動の指示と、除くパッケージ・サービスの名前などだけです。任意のコマンドやリポジトリは受け付けません。
- apt では、パッケージの削除を伴う更新はせず、変更した設定ファイルは今のものを残します。dnf では、置き換えられた古いパッケージが消えることや、マイナーバージョンが上がることがあります。
- Amazon Linux 2023 では、リポジトリの最新の版（`--releasever=latest`）まで更新します。`/etc/dnf/vars/releasever` で版を指定していれば、それに従います。
- 「必要なときだけ再起動」では、OSの再起動が要るときはOSを、要らないときは、古いライブラリを使い続けているサービスだけを再起動します。
  - データベースも対象です。止めたくないサービスは、画面で除けます。
  - nginx・Apache・PHP-FPM・sshd は、先に設定を確かめ、誤りがあれば再起動しません。
  - ネットワーク・ファイアウォール・コンテナの基盤など、止めると影響が大きいサービスは再起動しません。
- 更新をせずに、古いライブラリを使い続けているサービスだけを選んで再起動することもできます。
- 送るのは、パッケージの名前と版、結果、サービスの名前、出力の末尾（8KBまで）です。
- 記録は `sudo journalctl -u webproxied-agent-os-update` で確かめられます。

## 自動更新

1日1回新しい版を確かめ、当社の署名を検証できたときだけ更新します。OSの更新のスクリプトも、一緒に新しくなります。

- 更新した版が送信に成功しないまま再起動を繰り返したら、元の版へ戻します。
- 画面の「今すぐ更新する」で、すぐに確かめさせられます。
- 止めるには、画面で自動更新をオフにします。サーバーの側で止めるには、`/etc/webproxied-agent/agent.conf` を `AUTO_UPDATE=false` にして、`sudo systemctl restart webproxied-agent` を実行します（画面から依頼しても、エージェントを更新しません。OSの更新は止まりません）。

## 脆弱性の報告

公開の Issue には書かず、[SECURITY.md](SECURITY.md) の方法で知らせてください。

## 開発

```sh
docker run --rm -v "$PWD":/src -w /src golang:1.27.5-bookworm go test ./...
```

導入スクリプトのテストは、使い捨ての環境だけで実行します（エージェントを入れ、最後に消します）。

```sh
sudo INSTALL_TEST=1 sh scripts/test-install.sh
```

開発環境のWebProxiedへ送るには、導入のコマンドに `--api-url <URL>` を付けます。リリースの手順は [docs/release.md](docs/release.md) にあります。
