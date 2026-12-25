# WebProxied Agent

[WebProxied](https://webproxied.com) のエージェントです。サーバーに常駐し、サーバーの情報を集めて、WebProxiedへHTTPSで送ります。

- **読み取りだけ**を行います。サーバーの設定を変えたり、コマンドを実行したりする機能はありません。
- 専用のユーザー `webproxied-agent` で動き、そのユーザーが読めるものだけを読みます。書き込めるのは `/opt/webproxied-agent` だけです。
- エージェントからWebProxiedへ送るだけなので、サーバーで受信用のポートを開ける必要はありません。
- 対応：Linux（amd64・arm64）、systemd、OpenSSL 3.0以降。Ubuntu 22.04以降・Debian 12以降・RHEL／Rocky Linux／AlmaLinux 9以降・Amazon Linux 2023。
  - RHEL系 8 では、EPEL の `openssl3` を入れれば使えます（`sudo dnf install epel-release && sudo dnf install openssl3`）。

## 導入

WebProxiedのサーバーの画面に表示されるコマンドを実行し、画面のトークンを貼り付けます。

```sh
curl -fsSL https://webproxied.com/agent/install.sh | sudo sh
```

- 実行ファイルは GitHub Releases から取得し、当社の署名を検証してから入れます。
- 入れ直し（版の更新・トークンの作り直し）も、同じコマンドです。トークンを聞かれたら、何も入れずにEnterで、今のトークンを使い続けます。
- ログ・SSHの設定を読めるよう、専用のユーザーに読み取りだけの権限（ACL）を足します（下の「読めないとき」）。`setfacl` が無ければ、`acl` のパッケージを入れます（dnf・yum・apt-get・apk。入れられなくても導入は続け、何も足さずに案内します）。
- オプション：
  - `--token-file <ファイル>`：端末の無い環境（cloud-init・SSM Run Command・Ansibleなど）で、トークンをファイルで渡します。
  - `--api-url <URL>`：送り先を変えます（開発環境用）。`http://` は、localhost・プライベートIP・`.test` などの開発環境の送り先だけで使えます。トークンが暗号化されずに送られるため、注意してください。

## 削除

```sh
curl -fsSL https://webproxied.com/agent/install.sh | sudo sh -s -- --uninstall
```

サービス・ファイル・ユーザーと、導入で足したログ・SSHの設定の読み取りの権限（付け直しのタイマー・systemd-journal のグループを含む）を消します（`acl` のパッケージは残します）。

## 集める情報

| いつ | 何を |
|---|---|
| 1分ごと | CPU・ロードアベレージ・メモリ・スワップ・ディスク・プロセスの数・時刻の同期・OOMの回数・稼働時間・IPアドレス |
| WebProxiedの画面で指定したとき | サービスの状態、ログの件数（下の表） |
| 起動の後と、WebProxiedが求めたとき | パッケージの一覧・ミドルウェアの版・サービスの一覧・SSHの設定・再起動を待っている更新、画面で指定したディレクトリのアプリケーションのライブラリ（Composer・npm・WordPress）、アプリケーションのディレクトリの候補（パス・種類・ドメイン名・読めるか）、ログの候補（場所・種類・形式・ドメイン名・読めるか） |

- 実行するコマンドは決まったもの（`dpkg`・`rpm`・`systemctl` など）だけで、時間と出力の量に上限があります。
- ファイルの中身そのもの（`.env`・`wp-config.php` など）は送りません。ライブラリは、ロックファイルなどから名前と版だけを読みます。
- WordPress では、本体の版（`wp-includes/version.php`）、プラグイン（`wp-content/plugins` の主ファイルの見出し）、mu-plugins（`wp-content/mu-plugins` の直下の `.php`）、テーマ（`style.css`）の名前と版を読みます。あわせて、3つのディレクトリそれぞれについて、読めたか・無いか・読めないものがあったかと、読めた数を送ります。主ファイルの無いプラグインのディレクトリ（消し残しなど）は、その数だけを送ります。
- アプリケーションのディレクトリの候補は、Web サーバーの設定ファイル（nginx の `/etc/nginx/nginx.conf`、Apache の `/etc/apache2/apache2.conf`・`/etc/httpd/conf/httpd.conf` と、そこから include するもの）の公開ディレクトリ・ドメイン名と、よくある場所（`/var/www`・`/srv`・`/usr/share/nginx/html`・`/home/*/public_html`・`/home/*/www`）のディレクトリの名前だけを読んで探します。目印（WordPress の本体の `wp-includes`・`composer.lock`・`package-lock.json` など）があるかと、読めるかだけを確かめ、設定ファイル・ファイルの中身は送りません。root で実行するコマンド（`nginx -T` など）は使わず、読めない設定は飛ばします。探す時間は10秒まで、候補は50件までです。画面で「加える」を押すと、そのディレクトリのライブラリを読みます。
- ログは、行を数えるのと、伏せた型・上位の一覧（下）を作るだけで、ログの本文は送りません。IPアドレス・User-Agent は、アクセスログの、件数の多い送信元IPアドレス・User-Agent の上位（件数つき）と、上位のIPアドレスごとの多いパス・User-Agent だけを送ります。読むのは `/var/log` の下のログと、journald（rsyslog の無い OS のシステムのログ）だけです。数えるもの：

  | ログ | 数えるもの |
  |---|---|
  | nginx・Apache のアクセスログ | 件数・4xx・5xx |
  | nginx・Apache のエラーログ | 重大度（emerg〜warn）ごとの件数、上流のタイムアウト・接続の失敗、Too many open files |
  | PHP のエラーログ | Fatal error・Parse error・Warning |
  | php-fpm のエラーログ・slowlog | pm.max_children に達した回数・ERROR・WARNING、遅いリクエストの件数 |
  | MariaDB（MySQL）のエラーログ・スロークエリログ | ERROR・Too many connections・InnoDB の破損・クラッシュからの回復、スロークエリの件数 |
  | システムのログ（syslog・messages・journald） | ディスクの I/O エラー・ファイルシステムのエラー・OOM・segfault・systemd のユニットの失敗 |
  | 認証のログ（auth.log・secure・journald） | SSH のログインの失敗の件数と、同じIPアドレスからの失敗の最大の件数、sudo の失敗 |

- AIログ分析のため、送るたびに、そのあいだに多かったものを20件まで、件数と合わせて送ります。
  - アクセスログ：メソッド・パス・状態のコードの区分（2xx〜5xx）ごとの件数。パスは、クエリ文字列を除き、数字の並び・UUID・16進数の長い列・メールアドレスを伏せます。
  - アクセスログ：件数の多い送信元IPアドレス（件数と、4xx・5xx の件数つき）と、User-Agent（件数つき）。送信元IPアドレスには、そのアドレスからの多いリクエスト（メソッド・伏せたパス・状態のコードの区分。最大5件）と、多い User-Agent（最大3件）を付けます。どのアドレスが、どのパスへ、どの User-Agent でアクセスしたかが分かります。内訳の合計が約1MBを超えたら、超えた分のアドレスは内訳を空にして送ります。User-Agent は、制御文字を除いて300文字で切り、記録が `-`・空なら `-` として数えます。User-Agent を記録しない形式（common）では、User-Agent は送りません。
  - そのほかのログ：日時・プロセスの番号などの前置きを除いた行を、伏せた型にしたものと、重大度ごとの件数。型は500文字までです。
  - 型では、次の値を記号に置き換えます。

    | 値 | 記号 |
    |---|---|
    | 日時・IPアドレス（v4・v6）・MAC アドレス | `<time>`・`<ip>`・`<mac>` |
    | メールアドレス・URL・クエリ文字列 | `<email>`・`<url>`・`?<query>` |
    | UUID・16進数の長い列・数字の並び | `<uuid>`・`<hex>`・`<n>` |
    | 引用符の中の値 | `<str>` |
    | nginx の `server:` のドメイン名 | `<host>` |
    | `password=`・`token=` などの値、sudo の `COMMAND=`、cron の `CMD (…)` | `<str>` |
    | `/home/` の下のユーザー名、システム・認証のログのユーザー名 | `<user>` |

    リクエストの行（`"GET /path HTTP/1.1"`）は、パスを伏せて残します。

- WebProxied 自身の診断・監視のアクセスは、ログの件数にも、多いリクエスト・伏せた型にも数えません（結果が歪まないように）。
  - 除く条件（IPアドレス・CIDR と、User-Agent）は、WebProxied から受け取ります。
  - アクセスログ：行のクライアントのIPアドレス（先頭のフィールド。先頭に応答の時間などを足した形式では、日時の前の `<IP> <ident> <user>` の並び。`<IP> -` の形が並ぶときは、そのすべて）が条件のどれかに当てはまり、かつ User-Agent が条件のどれかを含む（大文字・小文字は区別しない）行だけを除きます。どちらか一方だけでは除きません。User-Agent を記録しない形式（common）のログでは、除きません。
  - nginx・Apache のエラーログ：行のクライアントのIPアドレス（nginx の `client: 1.2.3.4,`、Apache の `[client 1.2.3.4:5678]`）が条件のどれかに当てはまる行を除きます（エラーログには User-Agent が残らないため）。1つの行に client が複数あるときは、すべてが当てはまるときだけ除きます。
  - PHP・php-fpm・MariaDB・システム・認証のログは、今までどおり数えます。

- ログの候補は、設定ファイル（nginx の `access_log`・`error_log`・`log_format`、Apache の `CustomLog`・`ErrorLog`・`LogFormat`、php.ini・php-fpm の `error_log`・`slowlog`、MariaDB の `log_error`・`slow_query_log_file`）と、よくある場所（`/var/log/nginx`・`apache2`・`httpd`・`php-fpm`・`mariadb`・`mysql`、`/var/log/syslog`・`messages`・`auth.log`・`secure`）から探します。アクセスログの形式は、状態のコードの位置が combined・common と同じものだけを示します。
- IPアドレスは、インターフェースに付いたものだけです（コンテナ・VPNのものは除きます）。EC2 のパブリックIPのように、サーバーの外で付くアドレスは見えません。
- EC2 では、インスタンスID・リージョン・AWS のアカウントIDを送ります（WebProxied で、サーバーをクラウド監視のインスタンスに自動で紐づけるため）。
  - インスタンスメタデータサービスの IMDSv2（トークンを使う形）で、インスタンスの識別の文書（`/latest/dynamic/instance-identity/document`）だけを読みます。ユーザーデータ・IAM の認証情報・タグなどは読みません。トークンを使わない IMDSv1 では読みません。
  - 読むのは、起動の後と6時間ごとです（毎回の送信では読みません）。読めなかったとき（EC2 でない・メタデータサービスを無効にしているなど）は、送らず、間隔を延ばしながら（最長6時間ごと）試します。一度読めたら、後で一時的に読めなくても、最後に読めた値を送ります。
  - プロキシ（`HTTP_PROXY` など）は使わず、`169.254.169.254` へ直接、短い時間（全体で2秒まで）だけ問い合わせます。

## 読めないとき

エージェントは専用のユーザーで動くため、そのユーザーが読めないものは「確認できず」になります。

- **ログ**：導入スクリプトが、次のものに読み取りだけの権限を足します。`/var/log` の下のほかの場所のログは、読み取りの権限を与えてください（`/var/log` の外のログは読みません）。
  - ログのディレクトリ：`/var/log/nginx`・`apache2`・`httpd`・`php-fpm`・`mariadb`・`mysql`
  - ログのファイル：`/var/log/syslog`・`messages`・`auth.log`・`secure`・`php*-fpm.log`・`mysqld.log`・`mariadb.log`
  - rsyslog の無い OS（`/var/log/syslog`・`messages` が無い）では、専用のユーザーを `systemd-journal` のグループに加えます（journald のすべての記録を読めます）。
  - ローテーションで作り直されたログには、root のタイマー（`webproxied-agent-log-acl.timer`。5分ごと）が読み取りを付け直します。付け直すまでの数分は読めませんが、行は読み落としません。
- **SSHの設定（RHEL系）**：`/etc/ssh/sshd_config` などが root だけ読める権限のため、そのままでは読めません。導入スクリプトが、読めないもの（`sshd_config`・`sshd_config.d` と、その中の `*.conf`）にだけ、読み取りの権限を足します（`sshd_config.d` には、後から足したファイルに引き継ぐ権限も足します）。すでに `webproxied-agent` の ACL を付けているものは変えません。
  - `openssh-server` を更新すると、ファイルの権限が戻り、読めなくなることがあります。WebProxiedの画面でSSHの設定が「確認できず」になったら、導入のコマンドを実行し直してください。
  - ACL を足すと、`ls`・`stat` で表示される権限が `0600` から `0640` のように変わります（実際にグループが読めるようにはなりません）。CIS・OpenSCAP などの「`sshd_config` の権限は 0600」の確認で指摘されて気になる場合は、`--uninstall`（または `sudo setfacl -x u:webproxied-agent <ファイル>`）で外せます。外すと、画面のSSHの設定は「確認できず」になります。
  - 自動で足せなかったとき（`acl` のパッケージを入れられないなど）は、導入スクリプトが、次の手順を表示します。

  ```sh
  sudo setfacl -m u:webproxied-agent:r /etc/ssh/sshd_config
  sudo setfacl -m u:webproxied-agent:rx /etc/ssh/sshd_config.d
  sudo setfacl -m u:webproxied-agent:r /etc/ssh/sshd_config.d/*.conf
  sudo systemctl restart webproxied-agent
  ```
- **アプリケーションのディレクトリ**：一般的な権限（ディレクトリ755・ファイル644）なら読めます。読めないときは、読むファイル（`composer.lock`・`package.json` など）と、そこまでのディレクトリにだけ権限を与えてください。`.env`・`wp-config.php` には与えないでください。

  ```sh
  sudo setfacl -m u:webproxied-agent:x /var/www /var/www/example
  sudo setfacl -m u:webproxied-agent:r /var/www/example/composer.lock /var/www/example/composer.json
  ```

## 自動更新

1日1回新しい版を確かめ、当社の署名を検証できたときだけ更新します。

- WebProxiedの画面の「今すぐ更新する」で、1日を待たずに、すぐ確かめさせられます（画面で自動更新をオフにしていても、依頼すれば確かめます）。
- 止めるには、WebProxiedの画面で自動更新をオフにします。
- サーバーの管理者が止めるには、`/etc/webproxied-agent/agent.conf` を `AUTO_UPDATE=false` にして、`sudo systemctl restart webproxied-agent` を実行します。このときは、画面から依頼されても更新しません。

## 開発者向け

テスト：

```sh
docker run --rm -v "$PWD":/src -w /src golang:1.27.5-bookworm go test ./...
```

リリース：

1. `v1.2.3` の形のタグを付けて push すると、GitHub Actions が下書きのリリースを作ります。
2. 秘密鍵を持つ人が `sh scripts/sign-release.sh v1.2.3 <秘密鍵>` を実行します。手元で作り直してハッシュが一致することを確かめてから、署名を添付して公開します。
3. 鍵は `scripts/gen-key.sh` で作ります（公開鍵は `internal/update/keys/release.pub` と `packaging/install.sh` に入れます）。

版の番号（`v0.X.Y`）：

- **2つ目（X）を上げる**：機能を足したとき。WebProxied との受け渡しに新しいキーが増えた・送るものや動きが変わったとき（例：v0.7.0 のログ監視）。3つ目は 0 に戻します。
- **3つ目（Y）を上げる**：不具合の直しだけで、受け渡しの形が変わらないとき（例：v0.6.1）。
- 1つ目は、1.0.0 を出すまで 0 のままです。
