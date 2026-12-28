package gitrepo

import (
	"context"
	"errors"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/lmarqs/git-relay/internal/relay"
)

// ErrUnknownRemote says that an address cannot be told. It leaves the address out: it may hold a password.
var ErrUnknownRemote = errors.New("the address in remote.github.url names no host, owner and repository")

var (
	hostName = regexp.MustCompile(`^[A-Za-z0-9._:-]+$`) // ":" for IPv6
	// scpLike is Git's "[user@]host:path". A second "@" or ":" could be a password's.
	scpLike = regexp.MustCompile(`^(?:[^@:/]+@)?([^@:/]+):([^@:]+)$`)

	remoteSchemes = []string{"https", "http", "ssh", "git", "file"}
)

// Remote is what the repository's upstream address names; the zero Remote without
// an upstream. It contacts nothing.
func (r *Repo) Remote(ctx context.Context) (relay.Remote, error) {
	address, err := r.upstreamURL(ctx)
	if err != nil {
		return relay.Remote{}, err
	}
	return RemoteOf(address)
}

// RemoteOf returns what address names; "" names nothing. An address that does not
// say its host, owner and name is an error, so that no policy takes it for none.
func RemoteOf(address string) (relay.Remote, error) {
	if address == "" {
		return relay.Remote{}, nil
	}
	host, repo, ok := splitAddress(address)
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	repo = strings.TrimSuffix(strings.Trim(repo, "/"), ".git")
	named := relay.RepoNamed(repo)
	// A client or the host may take "..", or an empty part, for another repository.
	if !ok || !hostName.MatchString(host) || path.Clean("/"+repo) != "/"+repo || named.Owner.Name == "" || named.Name == "" {
		return relay.Remote{}, ErrUnknownRemote
	}
	return relay.Remote{Host: host, Repo: named}, nil
}

func splitAddress(address string) (host, repo string, ok bool) {
	if !strings.Contains(address, "://") {
		parts := scpLike.FindStringSubmatch(address)
		if parts == nil {
			return "", "", false
		}
		return parts[1], parts[2], true
	}
	parsed, err := url.Parse(address)
	if err != nil || !slices.Contains(remoteSchemes, parsed.Scheme) ||
		parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" ||
		// An escaped "/" is a part of a name to some hosts and splits it for others.
		strings.Contains(strings.ToLower(parsed.EscapedPath()), "%2f") {
		return "", "", false
	}
	if parsed.Scheme == "file" {
		return "localhost", parsed.Path, true
	}
	return parsed.Hostname(), parsed.Path, true
}
