# gcp-vault

[日本語](README_jp.md)

An aws-vault-like wrapper that exchanges a Google OAuth refresh token stored in [pass](https://www.passwordstore.org/) for a short-lived access token and passes it to a child process via environment variables.

gcloud stores refresh tokens in plain text under `~/.config/gcloud/`. With gcp-vault, long-lived credentials are encrypted with GPG in pass, and an access token (valid for 1 hour) is handed out only when a command runs.

## Features

- **No authentication or authorization flow**: browser login and consent screens are left to gcloud and gws. gcp-vault only uses the tokens they issue
- **Plain-text tokens are moved into pass and deleted**: tokens that gcloud and gws save in plain-text files are stored in pass (encrypted with GPG), and the original files are deleted
- **Tokens are received via environment variables**: gcloud / gws / Terraform get the access token from environment variables that gcp-vault passes to the child process. Credentials in local files are not used
- **gcp-vault refreshes the tokens**: on every run, it uses the refresh token in pass to obtain a new access token. gcloud and gws do not refresh tokens themselves (there is no automatic renewal while a command is running; see [Limitations and notes](#limitations-and-notes))

## Requirements

- Linux or macOS (Windows is not supported)
- pass (GPG)

## Installation

Install a prebuilt binary (linux / darwin, amd64 / arm64) from GitHub Releases with [mise](https://mise.jdx.dev/):

```sh
mise use -g github:ngyuki/gcp-vault
```

Or build from source with `go install`:

```sh
go install github.com/ngyuki/gcp-vault@latest
```

With `go install`, add `$(go env GOPATH)/bin` to `PATH` if it is not already there.

## Importing credentials

Store a JSON in authorized_user format in the pass entry `gcp-vault/<profile>`. The required keys are `client_id` / `client_secret` / `refresh_token`.

The entry name prefix (`gcp-vault`) can be changed with the environment variable `GCP_VAULT_PASS_PREFIX` (`gcp-vault` if unset or empty). Profile names may only contain `[A-Za-z0-9][A-Za-z0-9._-]*` (the first character must be alphanumeric).

### For gcloud / Terraform

```sh
gcloud auth application-default login
pass insert -m gcp-vault/gcloud < ~/.config/gcloud/application_default_credentials.json
shred -u ~/.config/gcloud/application_default_credentials.json

gcp-vault exec gcloud -- gcloud projects list --limit=5
```

**Do not run `gcloud auth application-default revoke`.** It also revokes the refresh token stored in pass. Just delete the file.

The gcloud CLI's own credentials created by `gcloud auth login` (`credentials.db` / `access_tokens.db` / `legacy_credentials/`) also store a refresh token in plain text. They are not needed when using gcp-vault, so remove them with `gcloud auth revoke`. They use a different OAuth client from ADC, so the token stored in pass is not affected.

### For gws (Google Workspace CLI)

```sh
gws auth login
gws auth export --unmasked | pass insert -m gcp-vault/gws
gws auth logout

gcp-vault exec gws -- gws auth status
gcp-vault exec gws -- gws gmail users messages list --params '{"userId": "me"}'
gcp-vault exec gws -- gws calendar calendarList list
```

Workspace APIs (Drive / Gmail, etc.) require their own scopes. An entry created with `gcloud auth application-default login` usually has only scopes such as `cloud-platform`, so create a separate entry for Workspace by logging in with `gws auth login` with the required scopes.

If `gws auth logout` revokes the token on the server side, the token stored in pass also becomes unusable. In that case, delete the credential files in `~/.config/gws/` instead of running `gws auth logout`.

### Specifying a project

If the entry has a `project` key, it is set to `CLOUDSDK_CORE_PROJECT` and `GOOGLE_CLOUD_PROJECT`.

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

## Usage

```sh
gcp-vault [flags] exec <profile> [-- <command> [args...]]
```

| Flag       | Description                 |
|------------|-----------------------------|
| `-version` | Print the version and exit  |
| `-h`       | Print the usage and exit    |

```sh
gcp-vault exec dev -- gcloud projects list
gcp-vault exec dev -- terraform plan
gcp-vault exec gws -- gws drive files list
```

`--` is required before the command. If the command is omitted, a subshell of `$SHELL` (`/bin/sh` if unset or empty) is started.

```sh
gcp-vault exec dev
```

### Environment variables set for the child process

| Variable                     | Description                                       |
|------------------------------|---------------------------------------------------|
| `CLOUDSDK_AUTH_ACCESS_TOKEN` | Access token (gcloud / bq)                        |
| `GOOGLE_OAUTH_ACCESS_TOKEN`  | Access token (Terraform google provider)          |
| `GOOGLE_WORKSPACE_CLI_TOKEN` | Access token (gws)                                |
| `GCP_VAULT`                  | Name of the running profile                       |
| `GCP_VAULT_EXPIRATION`       | Expiration of the access token (ISO 8601, UTC)    |
| `GCP_VAULT_ID_TOKEN`         | id_token (only if included in the response)       |
| `CLOUDSDK_CORE_PROJECT`      | `project` in the pass entry (only if present)     |
| `GOOGLE_CLOUD_PROJECT`       | `project` in the pass entry (only if present)     |

The following environment variables are unset so that the child process does not use other credentials.

- `GOOGLE_APPLICATION_CREDENTIALS`
- `GOOGLE_CREDENTIALS` / `GOOGLE_CLOUD_KEYFILE_JSON` / `GCLOUD_KEYFILE_JSON`
- `CLOUDSDK_AUTH_ACCESS_TOKEN_FILE` / `CLOUDSDK_AUTH_CREDENTIAL_FILE_OVERRIDE`
- `GOOGLE_WORKSPACE_CLI_CREDENTIALS_FILE`

Nested execution is refused when `GCP_VAULT` is set to a non-empty value (inside a gcp-vault subshell).

## Limitations and notes

- The access token is valid for 1 hour. It is not renewed automatically, so long-running operations such as `terraform apply` or long-lived subshells fail with authentication errors partway through. Run gcp-vault again in that case
- Refresh tokens may be revoked by policies such as organization re-authentication policies. If `invalid_grant` appears, log in again and update the pass entry
- The access token is passed via environment variables, so processes of the same user can read it from `/proc/<pid>/environ` (the same limitation as aws-vault)
- ADC for client libraries (reading a JSON file via `GOOGLE_APPLICATION_CREDENTIALS`) is not supported
- `gcloud auth print-identity-token` does not work (gcloud authenticated with `CLOUDSDK_AUTH_ACCESS_TOKEN` cannot obtain an ID token). Use `GCP_VAULT_ID_TOKEN` instead (e.g. `gcp-vault exec gcloud -- printenv GCP_VAULT_ID_TOKEN`). Note that the `aud` of this ID token is the entry's `client_id`, so its audience differs from the token obtained by `gcloud auth print-identity-token` and it may be rejected
- `quota_project_id` in the entry is not used. If a quota project is required, specify it in the child command
