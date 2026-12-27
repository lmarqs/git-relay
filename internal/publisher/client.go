package publisher

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/lmarqs/git-relay/internal/relay"
)

// Client is what the git user asks the daemon with. It sets no time limit of
// its own: ctx does.
type Client struct{ Socket string }

// Publish publishes what the session s pushed. An error, with a zero Outcome,
// means the daemon did not answer, was busy, or failed before it asked the
// upstream anything; an unreachable upstream is an Outcome. A push naming
// something that is not valid UTF-8 is Refused without asking the daemon.
func (c Client) Publish(s Session) relay.Publish {
	return func(ctx context.Context, pubs []relay.Publication) (relay.Outcome, error) {
		if !allUTF8(s, pubs) {
			return refused("a ref or path that is not valid UTF-8 cannot be published"), nil
		}
		var outcome relay.Outcome
		request := publishRequest{Repo: s.Repo, URL: s.URL, Quarantine: s.Quarantine, Publications: pubs}
		if err := c.call(ctx, publishPath, request, &outcome); err != nil {
			return relay.Outcome{}, err
		}
		if outcome.Result < relay.Accepted || outcome.Result > relay.Refused {
			return relay.Outcome{}, fmt.Errorf("publisher daemon: unknown result %d", outcome.Result)
		}
		return outcome, nil
	}
}

// JSON replaces bytes that are not UTF-8, which would rename what is published.
func allUTF8(s Session, pubs []relay.Publication) bool {
	names := []string{s.Repo, s.URL, s.Quarantine}
	for _, pub := range pubs {
		names = append(names, pub.Ref, pub.Old, pub.New)
	}
	return !slices.ContainsFunc(names, func(name string) bool { return !utf8.ValidString(name) })
}

// ReadToken returns a token that reads the repository at url, or "" when url
// gets none. The error matches relay.ErrUnreachable only when the daemon
// answered that GitHub could not be reached.
func (c Client) ReadToken(ctx context.Context, url string) (string, error) {
	if !utf8.ValidString(url) {
		return "", errors.New("the upstream URL is not valid UTF-8")
	}
	var reply tokenReply
	err := c.call(ctx, readTokenPath, tokenRequest{URL: url}, &reply)
	if err == nil {
		return reply.Token, nil
	}
	// A caller that gave up has learned nothing about GitHub.
	if ctx.Err() != nil {
		return "", fmt.Errorf("publisher daemon: %w", ctx.Err())
	}
	var answer answerError
	if errors.As(err, &answer) && answer.status == http.StatusGatewayTimeout {
		return "", fmt.Errorf("%w: %w", err, relay.ErrUnreachable)
	}
	return "", err
}

// answerError is an answer of the daemon other than 200.
type answerError struct {
	status int
	text   string
}

func (e answerError) Error() string { return "publisher daemon: " + e.text }

// call asks the daemon on a connection of its own, so that ending ctx closes it
// and the daemon stops working on the request.
func (c Client) call(ctx context.Context, path string, request, reply any) error {
	var body bytes.Buffer
	encoder := json.NewEncoder(&body)
	// Escaping would send each & of a ref name as six bytes, and the daemon reads
	// no more than maxBody.
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(request); err != nil {
		return err
	}
	transport := &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, "unix", c.Socket)
		},
	}
	// The host is not used: every connection goes to the socket.
	post, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://publisher"+path, &body)
	if err != nil {
		return err
	}
	post.Header.Set("Content-Type", "application/json")
	response, err := (&http.Client{Transport: transport}).Do(post)
	if err != nil {
		return fmt.Errorf("publisher daemon: %w", err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		return fmt.Errorf("publisher daemon: %w", err)
	}
	if response.StatusCode != http.StatusOK {
		return answerError{response.StatusCode, strings.TrimSpace(string(answer))}
	}
	if err := json.Unmarshal(answer, reply); err != nil {
		return fmt.Errorf("publisher daemon: %w", err)
	}
	return nil
}
