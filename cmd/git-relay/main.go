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
	"syscall"

	"github.com/lmarqs/git-relay/internal/gitrepo"
	"github.com/lmarqs/git-relay/internal/relay"
)

const usage = "usage: git-relay serve|pre-receive|sync [OWNER/REPO]|publisher|" +
	"status OWNER/REPO|policy test [DIR]|policy OWNER/REPO [--add REF]... [--remove REF]... [--protect PATH]... [--unprotect PATH]..."

func main() { os.Exit(run(os.Args)) }

func run(args []string) int {
	command, operands := invocation(args)
	signals := []os.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP}
	// Not the daemon: once notified, SIGPIPE also comes from a socket, and a
	// client that left before its answer would stop the daemon for everyone.
	if command != "publisher" {
		signals = append(signals, syscall.SIGPIPE)
	}
	load := loadSettings
	var start func(context.Context, settings) int
	switch {
	case command == "serve" && len(operands) == 0:
		start = serve
	case command == "pre-receive" && len(operands) == 0:
		start = preReceive
	case command == "sync" && len(operands) <= 1:
		start = func(ctx context.Context, s settings) int { return syncRepos(ctx, s, operands) }
	case command == "publisher" && len(operands) == 0:
		start = runPublisher
	case command == "status" && len(operands) == 1:
		start = func(ctx context.Context, s settings) int { return status(ctx, s, operands[0]) }
	case command == "policy" && len(operands) == 1 && operands[0] == "test":
		start = func(ctx context.Context, s settings) int { return testPolicy(ctx, s.policy, checkNames(s)) }
	case command == "policy" && len(operands) == 2 && operands[0] == "test":
		load = func(ctx context.Context) (settings, error) { return unlessMissing(loadSettings(ctx)) }
		start = func(ctx context.Context, s settings) int { return testPolicy(ctx, operands[1], checkNames(s)) }
	case command == "policy" && len(operands) > 1:
		edit, ok := policyFlags(operands[1:])
		if !ok {
			say(usage)
			return 2
		}
		start = func(ctx context.Context, s settings) int { return editPolicy(ctx, s, operands[0], edit) }
	default:
		say(usage)
		return 2
	}
	gitrepo.KeepLockFromChildren()
	ctx, stop := signal.NotifyContext(context.Background(), signals...)
	defer stop()
	s, err := load(ctx)
	if err != nil {
		say("git-relay: %v", err)
		return 1
	}
	return start(ctx, s)
}

// invocation returns the subcommand and its operands. The binary is linked as
// git-serve and as pre-receive, names that stand for a subcommand by themselves.
func invocation(args []string) (command string, operands []string) {
	switch filepath.Base(args[0]) {
	case "git-serve":
		return "serve", nil
	case "pre-receive":
		return "pre-receive", nil
	}
	if len(args) < 2 {
		return "", nil
	}
	return args[1], args[2:]
}

// say writes a line for whoever runs git-relay, often someone pushing or
// fetching. bd sync retries on some phrases, which only the refusal of a ref
// that moved may carry.
func say(format string, args ...any) {
	fmt.Fprintln(os.Stderr, relay.WithoutRetryPhrases(fmt.Sprintf(format, args...)))
}
