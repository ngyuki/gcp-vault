# gcp-vault

[English](README.md)

[pass](https://www.passwordstore.org/) に保存した Google の OAuth リフレッシュトークンを短命のアクセストークンに交換し、環境変数で子プロセスに渡す aws-vault 風のラッパー。

gcloud は `~/.config/gcloud/` にリフレッシュトークンを平文で保存する。gcp-vault を使うと、長期の認証情報は GPG で暗号化して pass に置き、コマンドの実行時だけアクセストークン（有効期限 1 時間）を渡せる。

## 特徴

- **認証・認可のフローは実装していない**：ブラウザでのログインや同意の画面は gcloud や gws に任せる。gcp-vault は、それらが発行したトークンを使うだけ
- **平文のトークンは pass に移して消す**：gcloud や gws がファイルに平文で保存したトークンを pass（GPG で暗号化）に保存し、元のファイルは削除する
- **トークンは環境変数で受け取る**：gcloud / gws / Terraform は、gcp-vault が子プロセスに渡す環境変数からアクセストークンを得る。手元のファイルの認証情報は使わない
- **トークンのリフレッシュは gcp-vault が行う**：実行のたびに、pass のリフレッシュトークンを使って新しいアクセストークンを取得する。gcloud や gws は自分ではリフレッシュしない（実行中の自動更新は無い。[制限事項と注意](#制限事項と注意)を参照）

## 必要なもの

- Linux または macOS（Windows には対応していない）
- pass（GPG）

## インストール

[mise](https://mise.jdx.dev/) で GitHub Releases のビルド済みバイナリ（linux / darwin の amd64 / arm64）を入れる。

```sh
mise use -g github:ngyuki/gcp-vault
```

または `go install` でソースからビルドして入れる。

```sh
go install github.com/ngyuki/gcp-vault@latest
```

`go install` の場合は、`$(go env GOPATH)/bin` が `PATH` に入っていなければ追加する。

## 認証情報の取り込み

pass のエントリ `gcp-vault/<profile>` に authorized_user 形式の JSON を保存する。必須のキーは `client_id` / `client_secret` / `refresh_token`。

エントリ名の先頭（`gcp-vault`）は環境変数 `GCP_VAULT_PASS_PREFIX` で変えられる（未設定または空なら `gcp-vault`）。profile 名に使えるのは `[A-Za-z0-9][A-Za-z0-9._-]*`（先頭は英数字）だけ。

### gcloud / Terraform 用

```sh
gcloud auth application-default login
pass insert -m gcp-vault/gcloud < ~/.config/gcloud/application_default_credentials.json
shred -u ~/.config/gcloud/application_default_credentials.json

gcp-vault exec gcloud -- gcloud projects list --limit=5
```

**`gcloud auth application-default revoke` は実行しないこと。** pass に入れたリフレッシュトークンまで失効する。ファイルを消すだけにする。

`gcloud auth login` で作った gcloud CLI 自身の認証情報（`credentials.db` / `access_tokens.db` / `legacy_credentials/`）もリフレッシュトークンを平文で保存している。gcp-vault を使うなら不要なので、`gcloud auth revoke` で削除する。ADC とは OAuth クライアントが別なので、pass に入れたトークンには影響しない。

### gws（Google Workspace CLI）用

```sh
gws auth login
gws auth export --unmasked | pass insert -m gcp-vault/gws
gws auth logout

gcp-vault exec gws -- gws auth status
gcp-vault exec gws -- gws gmail users messages list --params '{"userId": "me"}'
gcp-vault exec gws -- gws calendar calendarList list
```

Workspace の API（Drive / Gmail など）を使うには、それぞれのスコープが別に必要になる。`gcloud auth application-default login` で作ったエントリには通常 `cloud-platform` などのスコープしか付いていないので、Workspace 用には `gws auth login` で必要なスコープを付けてログインしたエントリを別に作る。

`gws auth logout` がサーバー側でトークンを失効させる場合は、pass に入れたトークンも使えなくなる。その場合は `gws auth logout` の代わりに `~/.config/gws/` の認証情報ファイルを削除する。

### プロジェクトの指定

エントリに `project` キーがあると、`CLOUDSDK_CORE_PROJECT` と `GOOGLE_CLOUD_PROJECT` に設定される。

```sh
pass edit gcp-vault/dev
```

```json
{
    "type": "authorized_user",
    "client_id": "...",
    "client_secret": "...",
    "refresh_token": "...",
    "project": "my-project"
}
```

## 使い方

```sh
gcp-vault [flags] exec <profile> [-- <command> [args...]]
```

| フラグ     | 説明                         |
|------------|------------------------------|
| `-version` | バージョンを表示して終了する |
| `-h`       | 使い方を表示して終了する     |

```sh
gcp-vault exec dev -- gcloud projects list
gcp-vault exec dev -- terraform plan
gcp-vault exec gws -- gws drive files list
```

コマンドを渡すときは `--` が必須。コマンドを省略すると `$SHELL`（未設定または空なら `/bin/sh`）のサブシェルが起動する。

```sh
gcp-vault exec dev
```

### 子プロセスに設定する環境変数

| 変数                         | 用途                                          |
|------------------------------|-----------------------------------------------|
| `CLOUDSDK_AUTH_ACCESS_TOKEN` | アクセストークン（gcloud / bq）               |
| `GOOGLE_OAUTH_ACCESS_TOKEN`  | アクセストークン（Terraform google provider） |
| `GOOGLE_WORKSPACE_CLI_TOKEN` | アクセストークン（gws）                       |
| `GCP_VAULT`                  | 実行中の profile 名                           |
| `GCP_VAULT_EXPIRATION`       | アクセストークンの有効期限（ISO 8601、UTC）   |
| `GCP_VAULT_ID_TOKEN`         | id_token（レスポンスに含まれる場合のみ）      |
| `CLOUDSDK_CORE_PROJECT`      | pass のエントリの `project`（ある場合のみ）   |
| `GOOGLE_CLOUD_PROJECT`       | pass のエントリの `project`（ある場合のみ）   |

子プロセスが別の認証情報を使わないように、次の環境変数は unset する。

- `GOOGLE_APPLICATION_CREDENTIALS`
- `GOOGLE_CREDENTIALS` / `GOOGLE_CLOUD_KEYFILE_JSON` / `GCLOUD_KEYFILE_JSON`
- `CLOUDSDK_AUTH_ACCESS_TOKEN_FILE` / `CLOUDSDK_AUTH_CREDENTIAL_FILE_OVERRIDE`
- `GOOGLE_WORKSPACE_CLI_CREDENTIALS_FILE`

`GCP_VAULT` が空でない値で設定された環境（gcp-vault のサブシェルの中）では、入れ子の実行を拒否する。

## 制限事項と注意

- アクセストークンの有効期限は 1 時間。期限が切れても自動では更新しないので、`terraform apply` のような長い処理や長時間のサブシェルでは途中で認証エラーになる。そのときは gcp-vault を実行しなおす
- リフレッシュトークンは組織の再認証ポリシーなどで失効することがある。`invalid_grant` が出たら、再ログインして pass のエントリを更新する
- アクセストークンは環境変数で渡すので、同じユーザーのプロセスからは `/proc/<pid>/environ` で読める（aws-vault と同じ制約）
- クライアントライブラリ向けの ADC（`GOOGLE_APPLICATION_CREDENTIALS` で JSON を読むもの）には対応していない
- `gcloud auth print-identity-token` は使えない（`CLOUDSDK_AUTH_ACCESS_TOKEN` で認証した gcloud は ID トークンを取得できない）。代わりに `GCP_VAULT_ID_TOKEN` を使う（例：`gcp-vault exec gcloud -- printenv GCP_VAULT_ID_TOKEN`）。ただしこの ID トークンの `aud` はエントリの `client_id` なので、`gcloud auth print-identity-token` で得られるトークンとは宛先が異なり、受け付けられない場合がある
- エントリの `quota_project_id` は使わない。quota project が必要な場合は、子コマンド側で指定する
