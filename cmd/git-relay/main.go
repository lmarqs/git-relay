// Command git-relay is a Git server that writes through to each repo's upstream:
// OpenSSH runs it as git-serve, Git as the pre-receive hook, and systemd as the
// publisher daemon.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/lmarqs/git-relay/internal/gitrepo"
	"github.com/lmarqs/git-relay/internal/relay"
)

type command struct {
	name string // the words after git-relay
	// operands are spelled as the usage shows them, in brackets one that may be
	// left out.
	operands string
	// A command given an operand it can do without a configuration for.
	needsNoSettings bool
	start           func(ctx context.Context, s settings, operands []string) int
}

// commands are spelled and ordered as docs/interfaces/command-line.md has them.
var commands = []command{
	{name: "policy test", operands: "[DIR]", needsNoSettings: true, start: policyTest},
	{name: "repo status", operands: "OWNER/REPO", start: repoStatus},
	{name: "repo sync", operands: "[OWNER/REPO]", start: syncRepos},
	{name: "serve", start: func(ctx context.Context, s settings, _ []string) int { return serve(ctx, s) }},
	{name: "pre-receive", start: func(ctx context.Context, s settings, _ []string) int { return preReceive(ctx, s) }},
	{name: "publisher", start: func(ctx context.Context, s settings, _ []string) int { return runPublisher(ctx, s) }},
}

func (c command) line() string { return strings.TrimSpace("git-relay " + c.name + " " + c.operands) }

func (c command) takes(operands int) bool {
	most := len(strings.Fields(c.operands))
	return operands <= most && operands >= most-strings.Count(c.operands, "[")
}

// commandOf returns the command that words ask for, and its operands.
func commandOf(words []string) (c command, operands []string, typedRight bool) {
	for _, c := range commands {
		name := strings.Fields(c.name)
		if len(words) >= len(name) && slices.Equal(words[:len(name)], name) {
			operands = words[len(name):]
			return c, operands, c.takes(len(operands))
		}
	}
	return command{}, nil, false
}

func usage() string {
	var lines []string
	for _, c := range commands {
		lines = append(lines, c.line())
	}
	return "usage: " + strings.Join(lines, "\n       ")
}

func main() { os.Exit(run(os.Args)) }

func run(args []string) int {
	c, operands, typedRight := commandOf(invocation(args))
	if !typedRight {
		say("%s", usage())
		return 2
	}
	signals := []os.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP}
	// Not the daemon: once notified, SIGPIPE also comes from a socket, and a
	// client that left before its answer would stop the daemon for everyone.
	if c.name != "publisher" {
		signals = append(signals, syscall.SIGPIPE)
	}
	load := loadSettings
	if c.needsNoSettings && len(operands) > 0 {
		load = func(ctx context.Context) (settings, error) { return unlessMissing(loadSettings(ctx)) }
	}
	gitrepo.KeepLockFromChildren()
	ctx, stop := signal.NotifyContext(context.Background(), signals...)
	defer stop()
	s, err := load(ctx)
	if err != nil {
		say("git-relay: %v", err)
		return 1
	}
	return c.start(ctx, s, operands)
}

// invocation returns the words that name the command and its operands. The
// binary is linked as git-serve and as pre-receive, names that stand for a
// command by themselves.
func invocation(args []string) []string {
	switch filepath.Base(args[0]) {
	case "git-serve":
		return []string{"serve"}
	case "pre-receive":
		return []string{"pre-receive"}
	}
	return args[1:]
}

// refuse tells whoever fetches or pushes why they may not, and returns the exit
// code.
func refuse(operation, subject, why string) int {
	fmt.Fprintln(os.Stderr, relay.Refusal(operation, subject, why))
	return 1
}

// say writes a line that is no refusal for whoever runs git-relay, often someone
// pushing or fetching. bd sync retries on some phrases, which only the refusal of a
// ref that moved may carry.
func say(format string, args ...any) {
	fmt.Fprintln(os.Stderr, relay.WithoutRetryPhrases(fmt.Sprintf(format, args...)))
}
