// gcp-vault は pass に保存した Google の OAuth リフレッシュトークンを短命のアクセストークンに交換し、
// 環境変数で子プロセスに渡す aws-vault 風のラッパー。
//
// 注意: トークンやシークレットを stdout / stderr に出さないこと。
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"runtime/debug"
	"strings"
	"syscall"
	"time"
)

// ビルド時に -ldflags "-X main.version=..." で設定する
var version = "dev"

// getVersion は -ldflags で設定したバージョンを返す
// 未設定なら go install などでビルド情報に記録されたモジュールのバージョンを使う
func getVersion() string {
	if version != "dev" {
		return version
	}
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" && info.Main.Version != "(devel)" {
		return info.Main.Version
	}
	return version
}

// テストでは -ldflags "-X main.tokenURL=..." で差し替える
var tokenURL = "https://oauth2.googleapis.com/token"

var profileRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// 子プロセスが別の認証情報にフォールバックしないよう unset する環境変数
var unsetVars = []string{
	"GOOGLE_APPLICATION_CREDENTIALS",
	"GOOGLE_CREDENTIALS", "GOOGLE_CLOUD_KEYFILE_JSON", "GCLOUD_KEYFILE_JSON",
	"CLOUDSDK_AUTH_ACCESS_TOKEN_FILE", "CLOUDSDK_AUTH_CREDENTIAL_FILE_OVERRIDE",
	"GOOGLE_WORKSPACE_CLI_CREDENTIALS_FILE",
	"GCP_VAULT_EXPIRATION", "GCP_VAULT_ID_TOKEN",
}

// exitError は終了コードつきのエラー。code が 2 なら使い方の誤り
type exitError struct {
	code int
	msg  string
}

func (e *exitError) Error() string { return e.msg }

func usageErrorf(format string, a ...any) error {
	return &exitError{2, fmt.Sprintf(format, a...)}
}

func usage() {
	out := flag.CommandLine.Output()
	fmt.Fprintln(out, "Usage: gcp-vault [flags] exec <profile> [-- <command> [args...]]")
	fmt.Fprintln(out)
	fmt.Fprintln(out, "Flags:")
	flag.PrintDefaults()
}

func main() {
	flag.Usage = usage
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println(getVersion())
		return
	}

	// 成功すると run はコマンドに exec で置き換わって戻らないので、戻ってきたら必ずエラー
	err := run(flag.Args())
	fmt.Fprintf(os.Stderr, "gcp-vault: %v\n", err)
	code := 1
	var ee *exitError
	if errors.As(err, &ee) {
		code = ee.code
	}
	if code == 2 {
		usage()
	}
	os.Exit(code)
}

func run(args []string) error {
	if len(args) == 0 {
		return usageErrorf("missing command")
	}
	if args[0] != "exec" {
		return usageErrorf("unknown command: %s", args[0])
	}

	// exec 自体にフラグは無いが、-h と未定義のフラグを flag の流儀で扱う
	fs := flag.NewFlagSet("exec", flag.ExitOnError)
	fs.Usage = usage
	fs.Parse(args[1:])
	args = fs.Args()

	if len(args) == 0 {
		return usageErrorf("missing profile")
	}
	profile, command := args[0], args[1:]
	if !profileRE.MatchString(profile) {
		return usageErrorf("invalid profile name: '%s' (allowed: [A-Za-z0-9][A-Za-z0-9._-]*)", profile)
	}
	if len(command) > 0 {
		if command[0] != "--" {
			return usageErrorf("expected '--' before the command: %s", command[0])
		}
		command = command[1:]
	}

	// GPG のパスフレーズを聞く前に入れ子を拒否する
	if v := os.Getenv("GCP_VAULT"); v != "" {
		return fmt.Errorf("already running inside gcp-vault (GCP_VAULT=%s); exit the subshell first", v)
	}

	prefix := os.Getenv("GCP_VAULT_PASS_PREFIX")
	if prefix == "" {
		prefix = "gcp-vault"
	}
	entry := prefix + "/" + profile
	cred, err := readCredentials(entry)
	if err != nil {
		return err
	}
	tok, err := exchangeToken(cred, entry)
	if err != nil {
		return err
	}

	for _, k := range unsetVars {
		os.Unsetenv(k)
	}
	set := map[string]string{
		"CLOUDSDK_AUTH_ACCESS_TOKEN": tok.AccessToken,
		"GOOGLE_OAUTH_ACCESS_TOKEN":  tok.AccessToken,
		"GOOGLE_WORKSPACE_CLI_TOKEN": tok.AccessToken,
		"GCP_VAULT":                  profile,
	}
	if tok.ExpiresIn > 0 {
		set["GCP_VAULT_EXPIRATION"] = tok.issuedAt.Add(time.Duration(tok.ExpiresIn) * time.Second).UTC().Format("2006-01-02T15:04:05Z")
	}
	if tok.IDToken != "" {
		set["GCP_VAULT_ID_TOKEN"] = tok.IDToken
	}
	if cred.Project != "" {
		set["CLOUDSDK_CORE_PROJECT"] = cred.Project
		set["GOOGLE_CLOUD_PROJECT"] = cred.Project
	}
	for k, v := range set {
		os.Setenv(k, v)
	}

	if len(command) == 0 {
		shell := os.Getenv("SHELL")
		if shell == "" {
			shell = "/bin/sh"
		}
		command = []string{shell}
	}
	path, err := exec.LookPath(command[0])
	if err != nil {
		return &exitError{127, fmt.Sprintf("command not found: %s", command[0])}
	}
	err = syscall.Exec(path, command, os.Environ())
	return &exitError{126, fmt.Sprintf("failed to exec %s: %v", command[0], err)}
}

type credentials struct {
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret"`
	RefreshToken string `json:"refresh_token"`
	Project      string `json:"project"`
}

func readCredentials(entry string) (*credentials, error) {
	if _, err := exec.LookPath("pass"); err != nil {
		return nil, errors.New("required command not found: pass")
	}
	cmd := exec.Command("pass", "show", "--", entry)
	cmd.Stdin = os.Stdin
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("failed to read pass entry: %s", entry)
	}

	// json のエラーには入力の断片が含まれうるので表示しない
	var cred credentials
	if err := json.Unmarshal(out, &cred); err != nil {
		return nil, fmt.Errorf("pass entry is not a valid authorized_user JSON: %s", entry)
	}
	var missing []string
	for _, f := range [][2]string{
		{"client_id", cred.ClientID},
		{"client_secret", cred.ClientSecret},
		{"refresh_token", cred.RefreshToken},
	} {
		if f[1] == "" {
			missing = append(missing, f[0])
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("missing required key(s) in pass entry %s: %s", entry, strings.Join(missing, ", "))
	}
	return &cred, nil
}

type tokenResponse struct {
	AccessToken      string `json:"access_token"`
	ExpiresIn        int64  `json:"expires_in"`
	IDToken          string `json:"id_token"`
	Error            string `json:"error"`
	ErrorDescription string `json:"error_description"`
	issuedAt         time.Time
}

// exchangeToken はリフレッシュトークンをアクセストークンに交換する
// シークレットは POST のボディで送るので、argv や ps には出ない
func exchangeToken(cred *credentials, entry string) (*tokenResponse, error) {
	tok := tokenResponse{issuedAt: time.Now()}
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.PostForm(tokenURL, url.Values{
		"grant_type":    {"refresh_token"},
		"client_id":     {cred.ClientID},
		"client_secret": {cred.ClientSecret},
		"refresh_token": {cred.RefreshToken},
	})
	if err != nil {
		return nil, fmt.Errorf("token request failed: %w", err)
	}
	defer resp.Body.Close()
	jsonErr := json.NewDecoder(resp.Body).Decode(&tok)

	if resp.StatusCode != http.StatusOK || jsonErr != nil {
		if jsonErr != nil || tok.Error == "" {
			return nil, fmt.Errorf("token request failed (HTTP %d): unexpected response", resp.StatusCode)
		}
		msg := fmt.Sprintf("token request failed (HTTP %d): %s", resp.StatusCode, tok.Error)
		if tok.ErrorDescription != "" {
			msg += fmt.Sprintf(" (%s)", tok.ErrorDescription)
		}
		switch tok.Error {
		case "invalid_grant":
			msg += fmt.Sprintf("\nThe refresh token has expired or been revoked.\nLog in again and update the pass entry '%s'.", entry)
		case "invalid_client":
			msg += fmt.Sprintf("\nCheck that client_id / client_secret in the pass entry '%s' are correct.", entry)
		}
		return nil, errors.New(msg)
	}
	if tok.AccessToken == "" {
		return nil, errors.New("token response does not contain access_token")
	}
	return &tok, nil
}
