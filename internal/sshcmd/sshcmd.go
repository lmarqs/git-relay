// Package sshcmd reads the command an SSH client asked for and hands it to
// git-shell.
package sshcmd

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

var (
	// ErrNotAllowed says that the command is none of Git's transport commands.
	ErrNotAllowed = errors.New("command not allowed")
	// ErrNoPath says that a transport command's argument is not one '...'.
	ErrNoPath = errors.New("the command names no quoted path")
)

var (
	transportCommand = regexp.MustCompile(`^(git[- ](?:upload-pack|receive-pack|upload-archive)) (?s:(.*))$`)
	// One argument quoted as git-shell reads it: in single quotes, which a ' or a
	// ! leaves and resumes around a backslash.
	quotedArgument = regexp.MustCompile(`^'((?:[^']|'\\['!]')*)'$`)
	unescape       = strings.NewReplacer(`'\''`, `'`, `'\!'`, `!`)
)

// lockVariable tells the pre-receive hook which descriptor holds the
// repository's lock file.
const lockVariable = "GIT_RELAY_LOCK_FD"

// Parse reads SSH_ORIGINAL_COMMAND. service is the verb as written, such as
// "git-upload-pack" or "git upload-pack", and repo the path git-shell would
// open.
func Parse(command string) (service, repo string, err error) {
	parts := transportCommand.FindStringSubmatch(command)
	if parts == nil {
		// git-shell would run any other name from git-shell-commands, git-serve
		// itself included.
		return "", "", ErrNotAllowed
	}
	quoted := quotedArgument.FindStringSubmatch(parts[2])
	if quoted == nil {
		return parts[1], "", ErrNoPath
	}
	return parts[1], unescape.Replace(quoted[1]), nil
}

// Exec replaces this process with git-shell running service on repoPath, which
// holds no quote. See Shell for lock.
func Exec(service, repoPath string, lock *os.File) error {
	return Shell(service+" '"+repoPath+"'", lock)
}

// Shell replaces this process with git-shell running command, or an interactive
// git-shell when command is "". With a lock, git-shell inherits it and finds its
// descriptor in GIT_RELAY_LOCK_FD. It returns only on failure.
func Shell(command string, lock *os.File) error {
	path, err := exec.LookPath(cmp.Or(os.Getenv("GIT_SHELL"), "git-shell"))
	if err != nil {
		return err
	}
	args := []string{path}
	if command != "" {
		args = append(args, "-c", command)
	}
	env := slices.DeleteFunc(os.Environ(), func(variable string) bool {
		return strings.HasPrefix(variable, lockVariable+"=")
	})
	if lock != nil {
		// The duplicate, unlike lock's own descriptor, is not close-on-exec.
		descriptor, err := syscall.Dup(int(lock.Fd()))
		if err != nil {
			return fmt.Errorf("pass on %s: %w", lock.Name(), err)
		}
		env = append(env, lockVariable+"="+strconv.Itoa(descriptor))
	}
	return fmt.Errorf("run %s: %w", path, syscall.Exec(path, args, env))
}
