package gitrepo

import (
	"strings"
	"testing"

	"github.com/lmarqs/git-relay/internal/relay"
)

func TestRemoteOf(t *testing.T) {
	remote := func(host, owner, name string) relay.Remote {
		return relay.Remote{Host: host, Repo: relay.RepoName{Owner: relay.Named{Name: owner}, Name: name}}
	}
	for address, want := range map[string]relay.Remote{
		"":                                    {},
		"https://github.com/acme/x":           remote("github.com", "acme", "x"),
		"https://GitHub.com.:443/Acme/x.git/": remote("github.com", "Acme", "x"),
		"https://user:secret@github.com/acme/x.git": remote("github.com", "acme", "x"),
		"http://127.0.0.1:8080/o/r.git":             remote("127.0.0.1", "o", "r"),
		"ssh://git@git.example:2222/group/sub/x":    remote("git.example", "group/sub", "x"),
		"ssh://git@[::1]:22/acme/x":                 remote("::1", "acme", "x"),
		"git@github.com:acme/x.git":                 remote("github.com", "acme", "x"),
		"github.com:/acme/x":                        remote("github.com", "acme", "x"),
		"file:///srv/up/r.git":                      remote("localhost", "srv/up", "r"),
		"https://github.com/acme/my%20x":            remote("github.com", "acme", "my x"),
	} {
		if got, err := RemoteOf(address); err != nil || got != want {
			t.Errorf("RemoteOf(%q) = %+v, %v; want %+v", address, got, err, want)
		}
	}
}

func TestRemoteOfAnAddressThatCannotBeToldIsAnErrorWithoutIt(t *testing.T) {
	for _, address := range []string{
		" ", "secret", "/srv/secret/r.git", "../secret/r.git", "https://github.com", "https://github.com/secret",
		"https://github.com/secret/.git", "https:///secret/x", "https://user:secret@/acme/x",
		"https://github.com/acme/../secret/x", "https://github.com/acme//secret", "https://github.com/acme%2Fsecret/x",
		"https://github.com/acme/x?secret", "https://github.com/acme/x#secret", "https://user:secret@git%zz/acme/x",
		"user:secret@github.com:acme/x", "git@github.com:secret", "ext::sh -c secret", "secret::https://github.com/acme/x",
		"https://github.com:secret/acme/x",
	} {
		got, err := RemoteOf(address)
		if err == nil || got != (relay.Remote{}) || strings.Contains(err.Error(), "secret") {
			t.Errorf("RemoteOf(%q) = %+v, %v; want an error that does not hold the address", address, got, err)
		}
	}
}
