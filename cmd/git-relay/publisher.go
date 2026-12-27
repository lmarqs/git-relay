package main

import (
	"context"
	"io"
	"os"

	"github.com/lmarqs/git-relay/internal/githubapp"
	"github.com/lmarqs/git-relay/internal/publisher"
)

// runPublisher is the daemon that alone holds the GitHub App's key. The key
// arrives on standard input, from a file the daemon may not open.
func runPublisher(ctx context.Context, s settings) int {
	key, err := io.ReadAll(os.Stdin)
	if err == nil {
		err = os.Stdin.Close()
	}
	if err != nil {
		say("git-relay publisher: read the App key: %v", err)
		return 1
	}
	app, err := githubapp.New(os.Getenv("GIT_RELAY_APP_ID"), key)
	if err != nil {
		say("git-relay publisher: %v", err)
		return 1
	}
	server := &publisher.Server{
		Root:           s.root,
		State:          s.state,
		PushToken:      app.PushToken,
		ReadToken:      app.ReadToken,
		Protocols:      s.protocols,
		PublishTimeout: s.pushTimeout,
	}
	if err := server.ListenAndServe(ctx, s.socket); err != nil {
		say("git-relay publisher: %v", err)
		return 1
	}
	return 0
}
