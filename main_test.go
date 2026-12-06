package main

// テスト用のトークンサーバーの URL を埋め込んだバイナリをビルドし、
// pass を PATH 上のスタブに差し替えて実行する

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// URL エンコードが必要な文字を含むダミーの値
const (
	clientID     = "123-abc.apps.googleusercontent.com"
	clientSecret = "cs-SECRET+/=&x"
	refreshToken = "1//rt-SECRET+/=&?"
	accessToken  = "ya29.AT-SECRET" // gitleaks:allow
	idToken      = "eyJ.ID-SECRET"
)

var secrets = []string{clientSecret, refreshToken, accessToken, idToken}

const passStub = `#!/bin/sh
printf '%s\n' "$*" >>"$STUB_DIR/pass.argv"
[ "$1" = show ] && [ "$2" = -- ] || exit 1
f="$STUB_DIR/entries/$3"
[ -f "$f" ] || { echo "Error: $3 is not in the password store." >&2; exit 1; }
cat "$f"
`

var (
	binPath string

	mu       sync.Mutex
	handler  http.HandlerFunc
	requests []url.Values
)

func TestMain(m *testing.M) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		mu.Lock()
		requests = append(requests, r.PostForm)
		h := handler
		mu.Unlock()
		h(w, r)
	}))
	dir, err := os.MkdirTemp("", "gcp-vault-test-")
	if err != nil {
		panic(err)
	}
	binPath = filepath.Join(dir, "gcp-vault")
	// -buildvcs=false: git の情報から擬似バージョンが記録されると -version の出力が環境で変わるため
	build := exec.Command("go", "build", "-buildvcs=false", "-o", binPath, "-ldflags", "-X main.tokenURL="+srv.URL+"/token", ".")
	if out, err := build.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "build failed: %v\n%s", err, out)
		os.Exit(1)
	}
	code := m.Run()
	srv.Close()
	os.RemoveAll(dir)
	os.Exit(code)
}

// ---------------------------------------------------------------------------
// ヘルパー

type testEnv struct {
	t     *testing.T
	dir   string
	vars  []string
	stdin string
}

type result struct {
	stdout, stderr string
	code           int
}

func newEnv(t *testing.T) *testEnv {
	t.Helper()
	e := &testEnv{t: t, dir: t.TempDir()}
	e.writeFile("bin/pass", passStub, 0o755)
	e.writeEntry("gcp-vault/dev", map[string]any{
		"type": "authorized_user", "client_id": clientID, "client_secret": clientSecret,
		"refresh_token": refreshToken, "project": "my-project",
	})
	respond(200, map[string]any{
		"access_token": accessToken, "expires_in": 3599, "id_token": idToken, "token_type": "Bearer",
	})
	mu.Lock()
	requests = nil
	mu.Unlock()
	return e
}

func (e *testEnv) writeFile(name, content string, perm os.FileMode) {
	e.t.Helper()
	path := filepath.Join(e.dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), perm); err != nil {
		e.t.Fatal(err)
	}
}

func (e *testEnv) writeEntry(name string, v any) {
	e.t.Helper()
	s, ok := v.(string)
	if !ok {
		b, _ := json.Marshal(v)
		s = string(b)
	}
	e.writeFile("entries/"+name, s+"\n", 0o644)
}

func (e *testEnv) readFile(name string) string {
	b, _ := os.ReadFile(filepath.Join(e.dir, name))
	return string(b)
}

// 親の環境に左右されないよう、最小限の環境変数で実行する
func (e *testEnv) run(args ...string) result {
	e.t.Helper()
	cmd := exec.Command(binPath, args...)
	cmd.Env = append([]string{
		"PATH=" + filepath.Join(e.dir, "bin") + ":/usr/bin:/bin",
		"HOME=" + e.dir,
		"STUB_DIR=" + e.dir,
	}, e.vars...)
	cmd.Stdin = strings.NewReader(e.stdin)
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		e.t.Fatal(err)
	}
	return result{stdout.String(), stderr.String(), code}
}

func respond(status int, body any) {
	respondRaw(status, "application/json", func() string { b, _ := json.Marshal(body); return string(b) }())
}

func respondRaw(status int, contentType, body string) {
	mu.Lock()
	defer mu.Unlock()
	handler = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}
}

func requestCount() int {
	mu.Lock()
	defer mu.Unlock()
	return len(requests)
}

// env の出力を map にする
func parseEnv(s string) map[string]string {
	m := map[string]string{}
	for line := range strings.Lines(s) {
		if k, v, ok := strings.Cut(strings.TrimSuffix(line, "\n"), "="); ok {
			m[k] = v
		}
	}
	return m
}

func assertCode(t *testing.T, r result, want int) {
	t.Helper()
	if r.code != want {
		t.Errorf("exit code = %d, want %d\nstderr: %s", r.code, want, r.stderr)
	}
}

func assertContains(t *testing.T, name, s, sub string) {
	t.Helper()
	if !strings.Contains(s, sub) {
		t.Errorf("%s does not contain %q\n%s: %s", name, sub, name, s)
	}
}

func assertNotContains(t *testing.T, name, s, sub string) {
	t.Helper()
	if strings.Contains(s, sub) {
		t.Errorf("%s contains %q", name, sub)
	}
}

// stdout / stderr にシークレットが出ていないこと
func assertNoSecrets(t *testing.T, r result) {
	t.Helper()
	for _, s := range secrets {
		if strings.Contains(r.stdout, s) || strings.Contains(r.stderr, s) {
			t.Errorf("output leaks a secret")
		}
	}
}

// エントリを読んでいない（GPG のパスフレーズを聞かれない）こと
func assertPassNotCalled(t *testing.T, e *testEnv) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(e.dir, "pass.argv")); err == nil {
		t.Errorf("pass was called")
	}
}

// ---------------------------------------------------------------------------
// 正常系

func TestSetsEnvAndPassesArgs(t *testing.T) {
	e := newEnv(t)
	for _, k := range unsetVars {
		e.vars = append(e.vars, k+"=stale")
	}
	before := time.Now()
	r := e.run("exec", "dev", "--", "sh", "-c", `printf 'arg=[%s]\n' "$@"; env`, "sh", "a b", "", "--flag", "$HOME", "*")
	after := time.Now()

	assertCode(t, r, 0)
	if r.stderr != "" {
		t.Errorf("stderr is not empty: %s", r.stderr)
	}

	// 引数がそのまま渡る
	if !strings.HasPrefix(r.stdout, "arg=[a b]\narg=[]\narg=[--flag]\narg=[$HOME]\narg=[*]\n") {
		t.Errorf("args mismatch:\n%s", r.stdout)
	}

	env := parseEnv(r.stdout)
	for k, want := range map[string]string{
		"CLOUDSDK_AUTH_ACCESS_TOKEN": accessToken,
		"GOOGLE_OAUTH_ACCESS_TOKEN":  accessToken,
		"GOOGLE_WORKSPACE_CLI_TOKEN": accessToken,
		"GCP_VAULT":                  "dev",
		"GCP_VAULT_ID_TOKEN":         idToken,
		"CLOUDSDK_CORE_PROJECT":      "my-project",
		"GOOGLE_CLOUD_PROJECT":       "my-project",
	} {
		if env[k] != want {
			t.Errorf("%s = %q, want %q", k, env[k], want)
		}
	}
	for _, k := range unsetVars {
		if k == "GCP_VAULT_EXPIRATION" || k == "GCP_VAULT_ID_TOKEN" {
			continue
		}
		if _, ok := env[k]; ok {
			t.Errorf("%s is not unset", k)
		}
	}

	// 有効期限は ISO 8601（UTC）で、実行時刻 + expires_in の範囲に入る
	exp := env["GCP_VAULT_EXPIRATION"]
	if !regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z$`).MatchString(exp) {
		t.Errorf("invalid GCP_VAULT_EXPIRATION: %q", exp)
	} else {
		got, _ := time.Parse(time.RFC3339, exp)
		lo := before.Add(3599 * time.Second).Truncate(time.Second)
		hi := after.Add(3599 * time.Second)
		if got.Before(lo) || got.After(hi) {
			t.Errorf("GCP_VAULT_EXPIRATION out of range: %s", exp)
		}
	}

	if got := e.readFile("pass.argv"); got != "show -- gcp-vault/dev\n" {
		t.Errorf("pass argv = %q", got)
	}
}

func TestRequestParameters(t *testing.T) {
	e := newEnv(t)
	r := e.run("exec", "dev", "--", "true")
	assertCode(t, r, 0)

	mu.Lock()
	defer mu.Unlock()
	if len(requests) != 1 {
		t.Fatalf("requests = %d, want 1", len(requests))
	}
	for k, want := range map[string]string{
		"grant_type":    "refresh_token",
		"client_id":     clientID,
		"client_secret": clientSecret,
		"refresh_token": refreshToken,
	} {
		if got := requests[0].Get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
}

func TestNoSecretsInOutputOnSuccess(t *testing.T) {
	e := newEnv(t)
	r := e.run("exec", "dev", "--", "true")

	assertCode(t, r, 0)
	if r.stdout != "" || r.stderr != "" {
		t.Errorf("output is not empty: stdout=%q stderr=%q", r.stdout, r.stderr)
	}
}

func TestPassPrefix(t *testing.T) {
	e := newEnv(t)
	e.writeEntry("work/gcp/dev", strings.TrimSpace(e.readFile("entries/gcp-vault/dev")))
	e.vars = []string{"GCP_VAULT_PASS_PREFIX=work/gcp"}
	r := e.run("exec", "dev", "--", "true")

	assertCode(t, r, 0)
	if got := e.readFile("pass.argv"); got != "show -- work/gcp/dev\n" {
		t.Errorf("pass argv = %q", got)
	}
}

func TestWithoutIDTokenAndProject(t *testing.T) {
	e := newEnv(t)
	e.writeEntry("gcp-vault/dev", map[string]any{
		"client_id": clientID, "client_secret": clientSecret, "refresh_token": refreshToken,
	})
	respond(200, map[string]any{"access_token": accessToken, "expires_in": 3599})
	e.vars = []string{"GCP_VAULT_ID_TOKEN=stale"}
	r := e.run("exec", "dev", "--", "env")

	assertCode(t, r, 0)
	env := parseEnv(r.stdout)
	for _, k := range []string{"GCP_VAULT_ID_TOKEN", "CLOUDSDK_CORE_PROJECT", "GOOGLE_CLOUD_PROJECT"} {
		if _, ok := env[k]; ok {
			t.Errorf("%s should not be set", k)
		}
	}
	if env["CLOUDSDK_AUTH_ACCESS_TOKEN"] != accessToken {
		t.Errorf("CLOUDSDK_AUTH_ACCESS_TOKEN is not set")
	}
}

func TestStartsShellWithoutCommand(t *testing.T) {
	for _, args := range [][]string{{"exec", "dev"}, {"exec", "dev", "--"}} {
		e := newEnv(t)
		e.vars = []string{"SHELL=/usr/bin/env"}
		r := e.run(args...)

		assertCode(t, r, 0)
		if parseEnv(r.stdout)["GCP_VAULT"] != "dev" {
			t.Errorf("%v: shell was not started with GCP_VAULT=dev:\n%s", args, r.stdout)
		}
	}
}

func TestFallsBackToBinSh(t *testing.T) {
	e := newEnv(t)
	e.stdin = `echo "sh:$GCP_VAULT"` + "\n"
	r := e.run("exec", "dev")

	assertCode(t, r, 0)
	if r.stdout != "sh:dev\n" {
		t.Errorf("stdout = %q", r.stdout)
	}
}

func TestReplacesProcess(t *testing.T) {
	// exec で置き換わっていれば、コマンドの親はこのテストのプロセスになる
	e := newEnv(t)
	r := e.run("exec", "dev", "--", "sh", "-c", `echo "$PPID"`)

	assertCode(t, r, 0)
	if got := strings.TrimSpace(r.stdout); got != strconv.Itoa(os.Getpid()) {
		t.Errorf("parent pid = %s, want %d", got, os.Getpid())
	}
}

func TestPropagatesExitStatus(t *testing.T) {
	e := newEnv(t)
	assertCode(t, e.run("exec", "dev", "--", "sh", "-c", "exit 7"), 7)
}

func TestCommandNotFound(t *testing.T) {
	e := newEnv(t)
	r := e.run("exec", "dev", "--", "no-such-command")

	assertCode(t, r, 127)
	assertContains(t, "stderr", r.stderr, "command not found: no-such-command")
	assertNoSecrets(t, r)
}

// ---------------------------------------------------------------------------
// トークン交換のエラー

func TestTokenErrors(t *testing.T) {
	tests := []struct {
		name        string
		status      int
		contentType string
		body        string
		want        []string
		notWant     []string
	}{
		{
			name: "invalid_grant", status: 400, contentType: "application/json",
			body: `{"error":"invalid_grant","error_description":"Token has been expired or revoked."}`,
			want: []string{
				"token request failed (HTTP 400): invalid_grant (Token has been expired or revoked.)",
				"Log in again and update the pass entry 'gcp-vault/dev'",
			},
		},
		{
			name: "invalid_client", status: 401, contentType: "application/json",
			body: `{"error":"invalid_client","error_description":"The OAuth client was not found."}`,
			want: []string{"invalid_client", "Check that client_id / client_secret"},
		},
		{
			name: "other error", status: 400, contentType: "application/json",
			body:    `{"error":"invalid_request"}`,
			want:    []string{"token request failed (HTTP 400): invalid_request"},
			notWant: []string{"Log in again", "Check that"},
		},
		{
			name: "non-JSON error", status: 502, contentType: "text/html",
			body:    "<html>Bad Gateway</html>",
			want:    []string{"token request failed (HTTP 502): unexpected response"},
			notWant: []string{"<html>"},
		},
		{
			name: "no access_token", status: 200, contentType: "application/json",
			body: `{"expires_in":3599}`,
			want: []string{"token response does not contain access_token"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			respondRaw(tt.status, tt.contentType, tt.body)
			r := e.run("exec", "dev", "--", "env")

			assertCode(t, r, 1)
			if r.stdout != "" {
				t.Errorf("stdout is not empty: %s", r.stdout)
			}
			for _, s := range tt.want {
				assertContains(t, "stderr", r.stderr, s)
			}
			for _, s := range tt.notWant {
				assertNotContains(t, "stderr", r.stderr, s)
			}
			assertNoSecrets(t, r)
		})
	}
}

func TestNetworkError(t *testing.T) {
	e := newEnv(t)
	mu.Lock()
	handler = func(w http.ResponseWriter, r *http.Request) {
		conn, _, _ := w.(http.Hijacker).Hijack()
		conn.Close()
	}
	mu.Unlock()
	r := e.run("exec", "dev", "--", "env")

	assertCode(t, r, 1)
	assertContains(t, "stderr", r.stderr, "token request failed")
	assertNoSecrets(t, r)
}

// ---------------------------------------------------------------------------
// 入力の検証

func TestRejectsNestedExec(t *testing.T) {
	e := newEnv(t)
	e.vars = []string{"GCP_VAULT=prod"}
	r := e.run("exec", "dev", "--", "env")

	assertCode(t, r, 1)
	assertContains(t, "stderr", r.stderr, "already running inside gcp-vault (GCP_VAULT=prod)")
	assertPassNotCalled(t, e)
}

func TestRejectsInvalidProfileNames(t *testing.T) {
	for _, p := range []string{"..", ".", ".hidden", "-x", "_x", "a/b", "../x", "a b", "a;b", "a*", "a\nb", ""} {
		e := newEnv(t)
		r := e.run("exec", p, "--", "env")
		if r.code != 2 {
			t.Errorf("profile %q: exit code = %d, want 2", p, r.code)
		}
		if r.stdout != "" {
			t.Errorf("profile %q: stdout is not empty", p)
		}
		assertPassNotCalled(t, e)
	}
}

func TestAcceptsValidProfileNames(t *testing.T) {
	e := newEnv(t)
	for _, p := range []string{"dev", "prod_1", "dev.v2", "my-proj", "0x"} {
		e.writeEntry("gcp-vault/"+p, strings.TrimSpace(e.readFile("entries/gcp-vault/dev")))
		if r := e.run("exec", p, "--", "true"); r.code != 0 {
			t.Errorf("profile %q: exit code = %d, want 0\nstderr: %s", p, r.code, r.stderr)
		}
	}
}

func TestRequiresDoubleDashBeforeCommand(t *testing.T) {
	e := newEnv(t)
	r := e.run("exec", "dev", "env")

	assertCode(t, r, 2)
	assertContains(t, "stderr", r.stderr, "expected '--' before the command")
	assertPassNotCalled(t, e)
}

func TestEntryNotFound(t *testing.T) {
	e := newEnv(t)
	r := e.run("exec", "missing", "--", "env")

	assertCode(t, r, 1)
	assertContains(t, "stderr", r.stderr, "failed to read pass entry: gcp-vault/missing")
}

func TestEntryNotJSON(t *testing.T) {
	for _, entry := range []string{
		`{"refresh_token": "` + refreshToken + `", broken`,
		`["` + refreshToken + `"]`,
	} {
		e := newEnv(t)
		e.writeEntry("gcp-vault/dev", entry)
		r := e.run("exec", "dev", "--", "env")

		assertCode(t, r, 1)
		assertContains(t, "stderr", r.stderr, "pass entry is not a valid authorized_user JSON: gcp-vault/dev")
		assertNoSecrets(t, r)
	}
}

func TestEntryMissingKeys(t *testing.T) {
	e := newEnv(t)
	e.writeEntry("gcp-vault/dev", map[string]any{"client_id": clientID, "refresh_token": ""})
	r := e.run("exec", "dev", "--", "env")

	assertCode(t, r, 1)
	assertContains(t, "stderr", r.stderr, "missing required key(s) in pass entry gcp-vault/dev: client_secret, refresh_token")
	assertNoSecrets(t, r)
	if n := requestCount(); n != 0 {
		t.Errorf("token endpoint was called %d times", n)
	}
}

func TestMissingPass(t *testing.T) {
	e := newEnv(t)
	// 本物の pass も見つからないよう、PATH を空のディレクトリだけにする（後の値が優先される）
	os.Remove(filepath.Join(e.dir, "bin/pass"))
	e.vars = []string{"PATH=" + filepath.Join(e.dir, "bin")}
	r := e.run("exec", "dev", "--", "true")

	assertCode(t, r, 1)
	assertContains(t, "stderr", r.stderr, "required command not found: pass")
}

// ---------------------------------------------------------------------------
// usage

func TestHelp(t *testing.T) {
	// flag の流儀どおり、ヘルプは stderr に出して終了コード 0
	for _, args := range [][]string{{"-h"}, {"-help"}, {"--help"}, {"exec", "-h"}} {
		e := newEnv(t)
		r := e.run(args...)
		assertCode(t, r, 0)
		assertContains(t, "stderr", r.stderr, "Usage: gcp-vault [flags] exec <profile>")
		assertContains(t, "stderr", r.stderr, "-version")
	}

	// 入れ子の中でもヘルプは見られる
	e := newEnv(t)
	e.vars = []string{"GCP_VAULT=prod"}
	assertCode(t, e.run("exec", "-h"), 0)
}

func TestVersion(t *testing.T) {
	e := newEnv(t)
	r := e.run("-version")

	assertCode(t, r, 0)
	if r.stdout != "dev\n" {
		t.Errorf("stdout = %q, want %q", r.stdout, "dev\n")
	}
}

func TestUsageErrors(t *testing.T) {
	tests := []struct {
		args []string
		want string
	}{
		{nil, "missing command"},
		{[]string{"unknown"}, "unknown command: unknown"},
		{[]string{"-unknown"}, "flag provided but not defined: -unknown"},
		{[]string{"exec"}, "missing profile"},
		{[]string{"exec", "-unknown", "dev"}, "flag provided but not defined: -unknown"},
	}
	for _, tt := range tests {
		e := newEnv(t)
		r := e.run(tt.args...)

		assertCode(t, r, 2)
		assertContains(t, "stderr", r.stderr, tt.want)
		assertContains(t, "stderr", r.stderr, "Usage: gcp-vault")
		assertPassNotCalled(t, e)
	}
}
