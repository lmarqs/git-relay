package githubapp

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lmarqs/git-relay/internal/relay"
)

const (
	writeB = `{"repositories":["b"],"permissions":{"contents":"write","metadata":"read"}}`
	readB  = `{"repositories":["b"],"permissions":{"contents":"read","metadata":"read"}}`
	readC  = `{"repositories":["c"],"permissions":{"contents":"read","metadata":"read"}}`
	repoAB = "https://github.com/a/b"
)

var testKey = sync.OnceValue(func() *rsa.PrivateKey {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return key
})

func pkcs1() []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(testKey())})
}

func pkcs8(t *testing.T) []byte {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(testKey())
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
}

const (
	installationID = "7"
	mintPath       = "/app/installations/" + installationID + "/access_tokens"
)

type request struct{ method, path, body string }

// fake is GitHub's API: it checks each request's credential and records it.
type fake struct {
	t *testing.T

	mu       sync.Mutex
	now      time.Time
	requests []request
	jwts     []string
	minted   int
	override http.HandlerFunc
}

func newFake(t *testing.T) (*fake, *App) {
	t.Helper()
	f := &fake{t: t, now: time.Unix(1_700_000_000, 0)}
	server := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(server.Close)
	return f, &App{id: "12345", key: pkcs1(), API: server.URL, now: f.clock}
}

func (f *fake) clock() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

func (f *fake) advance(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.now = f.now.Add(d)
}

func (f *fake) answer(override http.HandlerFunc) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.override = override
}

func (f *fake) seen() []request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.requests)
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		f.t.Error(err)
	}
	jwt, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		f.t.Error("request without a bearer credential")
	}
	f.checkJWT(jwt)
	if got := r.Header.Get("Accept"); got != "application/vnd.github+json" {
		f.t.Errorf("Accept = %q", got)
	}

	f.mu.Lock()
	f.requests = append(f.requests, request{r.Method, r.URL.Path, string(body)})
	f.jwts = append(f.jwts, jwt)
	override := f.override
	f.mu.Unlock()

	switch {
	case override != nil:
		override(w, r)
	default:
		f.github(w, r)
	}
}

func (f *fake) github(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/installation"):
		io.WriteString(w, `{"id":`+installationID+`,"account":{"login":"a"}}`)
	case r.Method == http.MethodPost && r.URL.Path == mintPath:
		f.mu.Lock()
		f.minted++
		n := f.minted
		f.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_%d","expires_at":"2030-01-01T00:00:00Z"}`, n)
	default:
		w.WriteHeader(http.StatusBadRequest)
	}
}

func (f *fake) checkJWT(jwt string) {
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		f.t.Errorf("the JWT has %d parts", len(parts))
		return
	}
	var decoded [3][]byte
	for i, part := range parts {
		data, err := base64.RawURLEncoding.DecodeString(part)
		if err != nil {
			f.t.Errorf("JWT part %d: %v", i, err)
			return
		}
		decoded[i] = data
	}
	if got := string(decoded[0]); got != `{"alg":"RS256","typ":"JWT"}` {
		f.t.Errorf("JWT header = %s", got)
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(&testKey().PublicKey, crypto.SHA256, digest[:], decoded[2]); err != nil {
		f.t.Errorf("JWT signature: %v", err)
	}
	var claims struct {
		Iat, Exp int64
		Iss      string
	}
	if err := json.Unmarshal(decoded[1], &claims); err != nil {
		f.t.Errorf("JWT claims: %v", err)
	}
	now := f.clock().Unix()
	if claims.Iat != now-60 || claims.Exp != now+540 || claims.Iss != "12345" {
		f.t.Errorf("JWT claims = %+v at %d", claims, now)
	}
}

func refused(err error) bool { return errors.Is(err, relay.ErrRefused) }

type method func(context.Context, string) (relay.Login, error)

func methods(app *App) map[string]method {
	return map[string]method{"ReadLogin": app.ReadLogin, "PushLogin": app.PushLogin}
}

func mustToken(t *testing.T, get method, url, want string) {
	t.Helper()
	got, err := get(context.Background(), url)
	if err != nil || got.Token != want {
		t.Fatalf("token for %s = %q, %v; want %q", url, got.Token, err, want)
	}
}

func TestTokens(t *testing.T) {
	f, app := newFake(t)

	mustToken(t, app.PushLogin, repoAB, "ghs_1")
	want := []request{
		{"GET", "/repos/a/b/installation", ""},
		{"POST", mintPath, writeB},
	}
	if got := f.seen(); !slices.Equal(got, want) {
		t.Fatalf("push requests = %q, want %q", got, want)
	}
	mustToken(t, app.PushLogin, repoAB, "ghs_2")

	mustToken(t, app.ReadLogin, "https://GitHub.com/a/b.git", "ghs_3")
	if got := f.seen(); got[len(got)-1].body != readB || len(got) != 6 {
		t.Fatalf("read requests = %q", got)
	}

	f.advance(29*time.Minute + 59*time.Second)
	mustToken(t, app.ReadLogin, repoAB, "ghs_3")
	mustToken(t, app.ReadLogin, "https://github.com/A/B", "ghs_3")
	if got := f.seen(); len(got) != 6 {
		t.Fatalf("a cached token still asked the API: %q", got[6:])
	}

	f.advance(time.Second)
	mustToken(t, app.ReadLogin, repoAB, "ghs_4")

	mustToken(t, app.ReadLogin, "https://github.com/a/c", "ghs_5")
	if got := f.seen(); got[len(got)-1].body != readC {
		t.Fatalf("another repository's request = %q", got[len(got)-1])
	}
}

// Addresses no token is minted for, by where they lead.
var (
	otherHosts = []string{
		"https://github.com.evil.test/a/b",
		"https://github.com@evil.test/a/b",
		"https://api.github.com/a/b",
		"https://gitlab.com/a/b",
		"file:///srv/x.git",
		"",
	}
	// On github.com, or unreadable so that they could be.
	unsupportedGitHub = []string{
		"https://github.com/o/r.git/",
		"https://github.com:443/o/r.git",
		"https://GitHub.com./a/b",
		"http://github.com/a/b",
		"https://u:p@github.com/a/b",
		"https://github.com:8443/a/b",
		"ssh://git@github.com/a/b",
		"https://github.com",
		"https://github.com/a",
		"https://github.com/a/b/c",
		"https://github.com/a/b/",
		"https://github.com/a/..",
		"https://github.com/a/.",
		"https://github.com/../b",
		"https://github.com/a/.git",
		"https://github.com/a/...git",
		"https://github.com/a/b%2Fc",
		"https://github.com/a/b?x=1",
		"https://github.com/a/b#x",
		"git@github.com:a/b.git",
		"https://github.com/a/b\n",
		"https://u:p@github.com:port/a/b",
		"https://github%2ecom/a/b",
	}
)

// Only the exact address of a repository gets a token, but every push to
// github.com needs one.
func TestAddressesThatGetNoToken(t *testing.T) {
	const unsupported = "unsupported GitHub address: use https://github.com/<owner>/<repo>"
	for name, c := range map[string]struct {
		installed bool
		refusal   string
	}{
		"with an App":    {true, unsupported},
		"without an App": {false, "no GitHub App on this server"},
	} {
		t.Run(name, func(t *testing.T) {
			f, app := newFake(t)
			if !c.installed {
				app.id, app.key = "", nil
			}
			for _, url := range slices.Concat(otherHosts, unsupportedGitHub) {
				mustToken(t, app.ReadLogin, url, "")
			}
			for _, url := range otherHosts {
				mustToken(t, app.PushLogin, url, "")
			}
			for _, url := range unsupportedGitHub {
				login, err := app.PushLogin(context.Background(), url)
				// The message is fixed: an address may hold a password.
				if login != (relay.Login{}) || err == nil || err.Error() != c.refusal || !refused(err) {
					t.Errorf("PushLogin(%q) = %q, %v, want the refusal %q", url, login, err, c.refusal)
				}
			}
			if got := f.seen(); len(got) != 0 {
				t.Errorf("asked the API: %q", got)
			}
		})
	}
}
func TestNotInstalled(t *testing.T) {
	f, app := newFake(t)
	f.answer(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) })

	mustToken(t, app.ReadLogin, repoAB, "")
	_, err := app.PushLogin(context.Background(), repoAB+".git")
	if err == nil || err.Error() != "the GitHub App is not installed on a/b" || !refused(err) {
		t.Fatalf("PushLogin = %v", err)
	}

	f.answer(nil)
	mustToken(t, app.ReadLogin, repoAB, "ghs_1")
}

// An installed server always has both the ID and the key: empty, both of them,
// when there is no App.
func TestNew(t *testing.T) {
	for name, c := range map[string]struct {
		id  string
		key []byte
	}{
		"both empty": {"", nil},
		"both blank": {" \n", []byte("\n\t\n")},
	} {
		t.Run(name, func(t *testing.T) {
			f, fakeApp := newFake(t)
			app, err := New(c.id, c.key)
			if err != nil {
				t.Fatal(err)
			}
			app.API = fakeApp.API

			// Public repositories are read without a token; a push to
			// github.com needs one, and other hosts never get one.
			const elsewhere = "https://git.example.test/o/r.git"
			mustToken(t, app.ReadLogin, repoAB, "")
			mustToken(t, app.ReadLogin, elsewhere, "")
			mustToken(t, app.PushLogin, elsewhere, "")
			login, err := app.PushLogin(context.Background(), repoAB)
			if login != (relay.Login{}) || err == nil || err.Error() != "no GitHub App on this server" || !refused(err) {
				t.Errorf("PushLogin = %q, %v, want a refusal", login, err)
			}
			if got := f.seen(); len(got) != 0 {
				t.Errorf("asked the API: %q", got)
			}
		})
	}
	t.Run("both set", func(t *testing.T) {
		f, fakeApp := newFake(t)
		app, err := New("12345\n", pkcs1())
		if err != nil {
			t.Fatal(err)
		}
		app.API, app.now = fakeApp.API, f.clock

		mustToken(t, app.PushLogin, repoAB, "ghs_1")
	})
	for name, c := range map[string]struct {
		id   string
		key  []byte
		want string
	}{
		"only the ID":           {"12345", nil, "the App ID is set and its key is empty"},
		"an ID and a blank key": {"12345", []byte("\n"), "the App ID is set and its key is empty"},
		"only the key":          {"", pkcs1(), "the App key is set and its ID is empty"},
		"a key and a blank ID":  {" \n", pkcs1(), "the App key is set and its ID is empty"},
	} {
		t.Run(name, func(t *testing.T) {
			app, err := New(c.id, c.key)

			if app != nil || err == nil || err.Error() != c.want {
				t.Errorf("New = %v, %v, want %q", app, err, c.want)
			}
		})
	}
}

// An unusable key fails before GitHub is asked, and says so.
func TestAnUnusableKeyIsALocalFailure(t *testing.T) {
	local := func(err error) bool { return errors.Is(err, relay.ErrNotAsked) }
	f, app := newFake(t)
	app.key = []byte("no key")
	for name, get := range methods(app) {
		if _, err := get(context.Background(), repoAB); !local(err) || refused(err) {
			t.Errorf("%s = %v, want a local failure", name, err)
		}
	}
	app.key = pkcs1()
	f.answer(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) })
	for name, get := range methods(app) {
		if _, err := get(context.Background(), repoAB); err == nil || local(err) {
			t.Errorf("%s = %v, want GitHub's failure", name, err)
		}
	}
}

func TestConcurrentReadTokens(t *testing.T) {
	_, app := newFake(t)
	var all sync.WaitGroup
	for _, url := range []string{repoAB, "https://github.com/A/B.git", "https://github.com/a/c"} {
		for range 8 {
			all.Go(func() {
				// The second call reads the cache while other goroutines write it.
				for range 2 {
					login, err := app.ReadLogin(context.Background(), url)
					if err != nil || !strings.HasPrefix(login.Token, "ghs_") {
						t.Errorf("ReadLogin(%s) = %q, %v", url, login, err)
					}
				}
			})
		}
	}
	all.Wait()
}

func TestRefusalsAndTransientErrors(t *testing.T) {
	const (
		get  = "GET /repos/a/b/installation"
		post = "POST " + mintPath
	)
	for _, c := range []struct {
		request string
		status  int
		body    string
		want    string
		refused bool
	}{
		{get, 401, "", get + ": 401 Unauthorized", true},
		{get, 422, "", get + ": 422 Unprocessable Entity", true},
		{post, 401, "", post + ": 401 Unauthorized", true},
		{post, 404, "", post + ": 404 Not Found", true},
		{post, 422, "", post + ": 422 Unprocessable Entity", true},
		{get, 500, "", get + ": 500 Internal Server Error", false},
		{get, 403, "", get + ": 403 Forbidden", false},
		{get, 429, "", get + ": 429 Too Many Requests", false},
		{post, 500, "", post + ": 500 Internal Server Error", false},
		{get, 200, "<html>", get + ": undecodable response", false},
		{get, 200, "{}", get + ": undecodable response", false},
		{post, 201, "<html>", post + ": undecodable response", false},
	} {
		f, app := newFake(t)
		f.answer(func(w http.ResponseWriter, r *http.Request) {
			if r.Method+" "+r.URL.Path != c.request {
				f.github(w, r)
				return
			}
			w.WriteHeader(c.status)
			io.WriteString(w, c.body)
		})
		for name, token := range methods(app) {
			got, err := token(context.Background(), repoAB)
			if got != (relay.Login{}) || err == nil || err.Error() != c.want || refused(err) != c.refused {
				t.Errorf("%s after %d %q on %s = %q, %v (refused %v)",
					name, c.status, c.body, c.request, got, err, refused(err))
			}
		}
	}
}

func TestUnreachableAPIIsTransient(t *testing.T) {
	_, app := newFake(t)
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	app.API = closed.URL
	for name, get := range methods(app) {
		_, err := get(context.Background(), repoAB)
		if !unreachable(err) || refused(err) || !strings.HasPrefix(err.Error(), "GET /repos/a/b/installation: ") {
			t.Errorf("%s = %v", name, err)
		}
	}
}

func unreachable(err error) bool { return errors.Is(err, relay.ErrUnreachable) }

func TestNoAnswerIsUnreachable(t *testing.T) {
	status := func(code int) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }
	}
	cases := map[string]struct {
		request string // the one that fails
		answer  http.HandlerFunc
	}{
		"500 on the installation": {"GET", status(500)},
		"502 on the installation": {"GET", status(502)},
		"503 on the token":        {"POST", status(503)},
		"not HTTP":                {"GET", hijack(t, "no\r\n\r\n")},
		"a body cut short":        {"GET", hijack(t, "HTTP/1.1 200 OK\r\nContent-Length: 100\r\n\r\n{")},
		"a token cut short":       {"POST", hijack(t, "HTTP/1.1 201 Created\r\nContent-Length: 100\r\n\r\n{")},
	}
	for name, c := range cases {
		f, app := newFake(t)
		f.answer(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != c.request {
				f.github(w, r)
				return
			}
			c.answer(w, r)
		})
		for method, get := range methods(app) {
			login, err := get(context.Background(), repoAB)
			if login.Token != "" || !unreachable(err) || refused(err) {
				t.Errorf("%s with %s = %q, %v; want an unreachable API", method, name, login, err)
			}
		}
	}
}

func TestAnAnswerIsNotUnreachable(t *testing.T) {
	answer := func(code int, body string) func(*testing.T, *fake, *App) {
		return func(_ *testing.T, f *fake, _ *App) {
			f.answer(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(code)
				io.WriteString(w, body)
			})
		}
	}
	cases := map[string]func(*testing.T, *fake, *App){
		"401":             answer(401, ""),
		"403":             answer(403, ""),
		"404":             answer(404, ""),
		"422":             answer(422, ""),
		"429":             answer(429, ""),
		"not JSON":        answer(200, "<html>"),
		"no installation": answer(200, "{}"),
		"a bad key":       func(t *testing.T, _ *fake, app *App) { app.key = []byte("no key") },
	}
	for name, arrange := range cases {
		f, app := newFake(t)
		arrange(t, f, app)
		for method, get := range methods(app) {
			if _, err := get(context.Background(), repoAB); unreachable(err) {
				t.Errorf("%s with %s = %v; the API is not unreachable", method, name, err)
			}
		}
	}
}

// hang is an API that never answers: entered gets a value for each request.
func hang() (handler http.HandlerFunc, entered <-chan struct{}) {
	requests := make(chan struct{}, 1)
	return func(_ http.ResponseWriter, r *http.Request) {
		requests <- struct{}{}
		<-r.Context().Done()
	}, requests
}

func TestHangingAPIIsUnreachableByTheDeadline(t *testing.T) {
	for _, method := range []string{"ReadLogin", "PushLogin"} {
		f, app := newFake(t)
		handler, _ := hang()
		f.answer(handler)
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		started := time.Now()

		_, err := methods(app)[method](ctx, repoAB)

		if !unreachable(err) || !errors.Is(err, context.DeadlineExceeded) || refused(err) {
			t.Errorf("%s = %v", method, err)
		}
		if took := time.Since(started); took > 5*time.Second {
			t.Errorf("%s took %s", method, took)
		}
	}
}

func TestCancelledCallIsNotUnreachable(t *testing.T) {
	for _, method := range []string{"ReadLogin", "PushLogin"} {
		f, app := newFake(t)
		handler, entered := hang()
		f.answer(handler)
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			<-entered
			cancel()
		}()

		_, err := methods(app)[method](ctx, repoAB)

		if !errors.Is(err, context.Canceled) || unreachable(err) || refused(err) {
			t.Errorf("%s = %v", method, err)
		}
	}
}

func TestHonoursTheContext(t *testing.T) {
	_, app := newFake(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for name, get := range methods(app) {
		if _, err := get(ctx, repoAB); !errors.Is(err, context.Canceled) || refused(err) || unreachable(err) {
			t.Errorf("%s = %v", name, err)
		}
	}
}

func hijack(t *testing.T, response string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		io.WriteString(conn, response)
	}
}

func TestErrorsHoldNoSecret(t *testing.T) {
	answers := map[string]http.HandlerFunc{
		"500": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			io.WriteString(w, `{"token":"ghs_secret"}`)
		},
		"truncated 201": hijack(t, "HTTP/1.1 201 Created\r\nContent-Length: 100\r\n\r\n{\"token\":\"ghs_secret\""),
		// net/http quotes these two in its own error text.
		"malformed status line": hijack(t, "HTTP/1.1 ghs_secret\r\n\r\n"),
		"malformed redirect":    hijack(t, "HTTP/1.1 302 Found\r\nLocation: :ghs_secret\r\nContent-Length: 0\r\n\r\n"),
	}
	for name, respond := range answers {
		for _, failing := range []string{http.MethodGet, http.MethodPost} {
			f, app := newFake(t)
			f.answer(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == failing {
					respond(w, r)
					return
				}
				f.github(w, r)
			})
			for methodName, get := range methods(app) {
				login, err := get(context.Background(), repoAB)
				if login.Token != "" || err == nil {
					t.Fatalf("%s, %s on %s = %q, %v", name, methodName, failing, login, err)
				}
				f.mu.Lock()
				secrets := append([]string{"ghs_secret", "Bearer"}, f.jwts...)
				f.mu.Unlock()
				for _, secret := range secrets {
					if strings.Contains(err.Error(), secret) {
						t.Errorf("%s, %s on %s: the error holds a secret: %v", name, methodName, failing, err)
					}
				}
			}
		}
	}
}

func TestDoesNotFollowRedirects(t *testing.T) {
	f, app := newFake(t)
	var followed sync.Map
	elsewhere := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		followed.Store(r.Header.Get("Authorization"), true)
	}))
	t.Cleanup(elsewhere.Close)
	f.answer(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.URL, http.StatusTemporaryRedirect)
	})

	_, err := app.PushLogin(context.Background(), repoAB)
	if err == nil || err.Error() != "GET /repos/a/b/installation: 307 Temporary Redirect" || refused(err) {
		t.Errorf("PushLogin = %v", err)
	}
	followed.Range(func(_, _ any) bool {
		t.Error("followed the redirect")
		return false
	})
}

func TestRefusesAMalformedToken(t *testing.T) {
	for _, token := range []string{"", "ab\ncd", "ab\rcd", "ab cd", "ab\x00cd", "abcd\n"} {
		f, app := newFake(t)
		answer, err := json.Marshal(map[string]string{"token": token})
		if err != nil {
			t.Fatal(err)
		}
		f.answer(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet {
				f.github(w, r)
				return
			}
			w.Write(answer)
		})
		for name, get := range methods(app) {
			got, err := get(context.Background(), repoAB)
			if got != (relay.Login{}) || err == nil || refused(err) {
				t.Errorf("%s with token %q = %q, %v", name, token, got, err)
			}
			if err != nil && token != "" && strings.Contains(err.Error(), token) {
				t.Errorf("%s: the error holds the token: %v", name, err)
			}
		}
		f.answer(nil)
		mustToken(t, app.ReadLogin, repoAB, "ghs_1")
	}
}

func TestReadsBothKeyFormats(t *testing.T) {
	for name, key := range map[string][]byte{"PKCS#1": pkcs1(), "PKCS#8": pkcs8(t)} {
		t.Run(name, func(t *testing.T) {
			_, app := newFake(t)
			app.key = key
			mustToken(t, app.PushLogin, repoAB, "ghs_1")
		})
	}
	_, app := newFake(t)
	app.key = []byte("not a key")
	for name, get := range methods(app) {
		_, err := get(context.Background(), repoAB)
		if err == nil || err.Error() != "the App key is not an RSA private key" || refused(err) {
			t.Errorf("%s = %v", name, err)
		}
	}
}

func TestLoginsNameTheirHost(t *testing.T) {
	f, app := newFake(t)
	read := func(url string) relay.Login {
		t.Helper()
		login, err := app.ReadLogin(context.Background(), url)
		if err != nil {
			t.Fatal(err)
		}
		return login
	}
	if got, want := read(repoAB), (relay.Login{Host: "github.com", User: "x-access-token", Token: "ghs_1"}); got != want {
		t.Errorf("ReadLogin = %+v, want %+v", got, want)
	}
	for _, url := range slices.Concat(otherHosts, unsupportedGitHub) {
		if got := read(url); got != (relay.Login{}) {
			t.Errorf("ReadLogin(%q) = %+v, want none", url, got)
		}
	}
	f.answer(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) })
	if got := read("https://github.com/not/installed"); got.Host != "github.com" || got.Token != "" {
		t.Errorf("ReadLogin without an installation = %+v, want the host and no token", got)
	}
}

func TestAddress(t *testing.T) {
	got := Address("acme/api")
	if want := "https://github.com/acme/api"; got != want {
		t.Errorf("Address = %q, want %q", got, want)
	}
	if repo, ok := parseRepository(got); !ok || repo != (repository{"acme", "api"}) {
		t.Errorf("parseRepository(%q) = %v, %t", got, repo, ok)
	}
}
