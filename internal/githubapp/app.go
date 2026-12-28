// Package githubapp turns the publishing App's key into tokens that each reach
// one repository on github.com.
package githubapp

import (
	"bytes"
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
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/lmarqs/git-relay/internal/relay"
)

const (
	host           = "github.com"
	githubAPI      = "https://api.github.com"
	callTimeout    = 30 * time.Second
	readTokenReuse = 30 * time.Minute
	maxResponse    = 1 << 20
)

// App is the GitHub App installed for publishing. The zero App is no App: it
// mints no token, so GitHub is read without credentials and not pushed to.
type App struct {
	API string // base URL of GitHub's REST API; "" is https://api.github.com

	id  string
	key []byte // in PEM
	now func() time.Time

	mu         sync.Mutex
	readTokens map[repository]readToken
}

type readToken struct {
	value  string
	minted time.Time
}

// New returns the App with the ID id and the private key key, in PEM. Both are
// empty when no App is installed; only one of them empty is half an install.
func New(id string, key []byte) (*App, error) {
	id = strings.TrimSpace(id)
	if len(bytes.TrimSpace(key)) == 0 {
		key = nil
	}
	switch {
	case id == "" && key != nil:
		return nil, errors.New("the App key is set and its ID is empty")
	case id != "" && key == nil:
		return nil, errors.New("the App ID is set and its key is empty")
	}
	return &App{id: id, key: key}, nil
}

// Address is the address of the repository name, OWNER/REPO.
func Address(name string) string { return "https://" + host + "/" + name }

// ReadLogin returns the login that reads the repository at url. It is the zero
// Login when url is not on github.com, and has no token when the App is absent or
// not installed.
func (a *App) ReadLogin(ctx context.Context, url string) (relay.Login, error) {
	repo, ok := parseRepository(url)
	if !ok {
		return relay.Login{}, nil
	}
	if a.key == nil {
		return loginWith(""), nil
	}
	if token := a.cached(repo); token != "" {
		return loginWith(token), nil
	}
	jwt, err := a.jwt()
	if err != nil {
		return relay.Login{}, err
	}
	minted := a.clock()
	token, err := a.mint(ctx, jwt, repo, "read")
	if errors.Is(err, errNotInstalled) {
		return loginWith(""), nil
	}
	if err != nil {
		return relay.Login{}, err
	}
	a.remember(repo, readToken{token, minted})
	return loginWith(token), nil
}

// PushLogin returns a login with a new token that writes to the repository at
// url, or the zero Login when url is not on github.com. A push to github.com
// needs one, so an address there that no token can be minted for is refused.
func (a *App) PushLogin(ctx context.Context, url string) (relay.Login, error) {
	if !mayBeGitHub(url) {
		return relay.Login{}, nil
	}
	if a.key == nil {
		return relay.Login{}, refusal("no GitHub App on this server")
	}
	repo, ok := parseRepository(url)
	if !ok {
		// url is not quoted: it may hold a password.
		return relay.Login{}, refusal("unsupported GitHub address: use https://github.com/<owner>/<repo>")
	}
	jwt, err := a.jwt()
	if err != nil {
		return relay.Login{}, err
	}
	token, err := a.mint(ctx, jwt, repo, "write")
	if errors.Is(err, errNotInstalled) {
		return relay.Login{}, refusal(fmt.Sprintf("the GitHub App is not installed on %s/%s", repo.owner, repo.name))
	}
	if err != nil {
		return relay.Login{}, err
	}
	return loginWith(token), nil
}

func loginWith(token string) relay.Login {
	return relay.Login{Host: host, User: "x-access-token", Token: token}
}

// mayBeGitHub reports whether address leads to github.com, or cannot be read to
// tell. It decides what needs a token; parseRepository alone, what gets one.
func mayBeGitHub(address string) bool {
	parsed, err := url.Parse(address)
	if err != nil {
		return true
	}
	return strings.EqualFold(strings.TrimSuffix(parsed.Hostname(), "."), host)
}

type repository struct{ owner, name string }

// Anchored on the whole URL, so userinfo, a port, a query, a fragment and
// escapes cannot slip past: a token goes to github.com only.
var repositoryURL = regexp.MustCompile(`^https://(?i:github\.com)/([A-Za-z0-9._-]+)/([A-Za-z0-9._-]+)$`)

func parseRepository(url string) (repository, bool) {
	match := repositoryURL.FindStringSubmatch(url)
	if match == nil {
		return repository{}, false
	}
	repo := repository{match[1], strings.TrimSuffix(match[2], ".git")}
	for _, name := range []string{repo.owner, repo.name} {
		if name == "" || name == "." || name == ".." {
			return repository{}, false
		}
	}
	return repo, true
}

// GitHub compares names ignoring case.
func (r repository) folded() repository {
	return repository{strings.ToLower(r.owner), strings.ToLower(r.name)}
}

func (a *App) clock() time.Time {
	if a.now == nil {
		return time.Now()
	}
	return a.now()
}

func (a *App) cached(repo repository) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	token, ok := a.readTokens[repo.folded()]
	if !ok || a.clock().Sub(token.minted) >= readTokenReuse {
		return ""
	}
	return token.value
}

func (a *App) remember(repo repository, token readToken) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.readTokens == nil {
		a.readTokens = map[repository]readToken{}
	}
	a.readTokens[repo.folded()] = token
}

// jwt signs the App's own credential.
func (a *App) jwt() (string, error) {
	key, err := parseKey(a.key)
	if err != nil {
		return "", marked{err, relay.ErrNotAsked}
	}
	now := a.clock().Unix()
	claims, err := json.Marshal(struct {
		Iat int64  `json:"iat"`
		Exp int64  `json:"exp"`
		Iss string `json:"iss"`
	}{now - 60, now + 540, a.id})
	if err != nil {
		return "", err
	}
	encode := base64.RawURLEncoding.EncodeToString
	signed := encode([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + encode(claims)
	digest := sha256.Sum256([]byte(signed))
	signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		return "", err
	}
	return signed + "." + encode(signature), nil
}

// The parsers' errors are dropped so that nothing about the key reaches a log.
func parseKey(data []byte) (*rsa.PrivateKey, error) {
	if block, _ := pem.Decode(data); block != nil {
		if key, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
			return key, nil
		}
		if parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
			if key, ok := parsed.(*rsa.PrivateKey); ok {
				return key, nil
			}
		}
	}
	return nil, errors.New("the App key is not an RSA private key")
}

var errNotInstalled = errors.New("the GitHub App is not installed")

type permissions struct {
	Contents string `json:"contents"`
	Metadata string `json:"metadata"`
}

// mint asks for a token that reaches only repo, with access to its contents.
func (a *App) mint(ctx context.Context, jwt string, repo repository, access string) (string, error) {
	var installation struct {
		ID int64 `json:"id"`
	}
	path := "/repos/" + repo.owner + "/" + repo.name + "/installation"
	err := a.call(ctx, jwt, http.MethodGet, path, nil, &installation)
	var status statusError
	if errors.As(err, &status) && status.status == http.StatusNotFound {
		return "", errNotInstalled
	}
	if err != nil {
		return "", err
	}
	if installation.ID <= 0 {
		return "", undecodable(http.MethodGet, path)
	}

	body, err := json.Marshal(struct {
		Repositories []string    `json:"repositories"`
		Permissions  permissions `json:"permissions"`
	}{[]string{repo.name}, permissions{Contents: access, Metadata: "read"}})
	if err != nil {
		return "", err
	}
	var granted struct {
		Token string `json:"token"`
	}
	path = fmt.Sprintf("/app/installations/%d/access_tokens", installation.ID)
	if err := a.call(ctx, jwt, http.MethodPost, path, body, &granted); err != nil {
		return "", err
	}
	// A line break would inject lines into git's credential protocol.
	if granted.Token == "" || strings.ContainsFunc(granted.Token, spaceOrControl) {
		return "", fmt.Errorf("%s %s: malformed token", http.MethodPost, path)
	}
	return granted.Token, nil
}

func spaceOrControl(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }

// A redirect is not followed: the credential goes to the configured API only.
var client = &http.Client{
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// call sends one API request and decodes a 2xx answer into out. Its errors hold
// no part of the response, which may carry a token. They match
// relay.ErrUnreachable when the API gave no answer or failed with a 5xx, and
// relay.ErrRefused when its answer is final.
func (a *App) call(ctx context.Context, jwt, method, path string, body []byte, out any) error {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	base := a.API
	if base == "" {
		base = githubAPI
	}
	request, err := http.NewRequestWithContext(ctx, method, base+path, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	request.Header.Set("Authorization", "Bearer "+jwt)
	request.Header.Set("Accept", "application/vnd.github+json")
	response, err := client.Do(request)
	if err != nil {
		return unanswered(ctx, method, path, err)
	}
	defer response.Body.Close()
	if response.StatusCode/100 != 2 {
		failed := statusError{method + " " + path, response.StatusCode}
		switch {
		case failed.status >= http.StatusInternalServerError:
			return marked{failed, relay.ErrUnreachable}
		case failed.status == http.StatusUnauthorized, failed.status == http.StatusNotFound,
			failed.status == http.StatusUnprocessableEntity:
			return marked{failed, relay.ErrRefused}
		}
		return failed
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maxResponse))
	if err != nil {
		return unanswered(ctx, method, path, err)
	}
	// The decoder's errors quote the input.
	if json.Unmarshal(data, out) != nil {
		return undecodable(method, path)
	}
	return nil
}

// marked makes an error one of relay's kinds without changing its text.
type marked struct {
	error
	kind error
}

func (m marked) Unwrap() []error { return []error{m.error, m.kind} }

// unanswered is the error of a call that got no whole answer. A caller that gave
// up says nothing about the API.
func unanswered(ctx context.Context, method, path string, err error) error {
	if errors.Is(ctx.Err(), context.Canceled) {
		return fmt.Errorf("%s %s: %w", method, path, context.Canceled)
	}
	return marked{fmt.Errorf("%s %s: %w", method, path, transportCause(err)), relay.ErrUnreachable}
}

// net/http quotes a malformed response in its error text, so only causes known
// to hold none of it are passed on.
func transportCause(err error) error {
	var network *net.OpError
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return context.DeadlineExceeded
	case errors.As(err, &network):
		return network
	}
	return errors.New("no valid response")
}

func undecodable(method, path string) error {
	return fmt.Errorf("%s %s: undecodable response", method, path)
}

// statusError is an answer of the API other than 2xx.
type statusError struct {
	request string
	status  int
}

func (e statusError) Error() string {
	return fmt.Sprintf("%s: %d %s", e.request, e.status, http.StatusText(e.status))
}

// refusal is a final answer that the App gives itself.
func refusal(text string) error { return marked{errors.New(text), relay.ErrRefused} }
