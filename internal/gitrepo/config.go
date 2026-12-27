package gitrepo

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"strings"
)

// Config is a file in Git's config format, as it was when it was read.
type Config struct {
	file    string
	content []byte
}

// ConfigEntry is one value of a Config. Key is in lower case, except for a
// subsection.
type ConfigEntry struct{ Key, Value string }

// ReadConfig fails where Git would carry on: Git takes a file that it cannot open
// for an empty one, and ends a value at a NUL byte.
func ReadConfig(file string) (Config, error) {
	content, err := os.ReadFile(file)
	if err != nil {
		return Config{}, err
	}
	if bytes.IndexByte(content, 0) >= 0 {
		return Config{}, fmt.Errorf("%s: holds a NUL byte", file)
	}
	return Config{file: file, content: content}, nil
}

// Entries returns the values in the order of the file, and follows no include.
func (c Config) Entries(ctx context.Context) ([]ConfigEntry, error) {
	call := newGitCommand(ctx, "git", "config", "config", "--file", "-", "--no-includes", "-z", "--list")
	call.cmd.Stdin = bytes.NewReader(c.content)
	out, err := call.run()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", c.file, err)
	}
	var entries []ConfigEntry
	for entry := range strings.SplitSeq(out, "\x00") {
		if entry == "" {
			continue
		}
		key, value, _ := strings.Cut(entry, "\n")
		entries = append(entries, ConfigEntry{Key: key, Value: value})
	}
	return entries, nil
}

func valuesOf(entries []ConfigEntry, key string) []string {
	var values []string
	for _, entry := range entries {
		if strings.EqualFold(entry.Key, key) {
			values = append(values, entry.Value)
		}
	}
	return values
}
