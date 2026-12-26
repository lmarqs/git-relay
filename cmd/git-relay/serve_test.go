package main

import (
	"maps"
	"testing"
)

func TestWithoutReceiveGC(t *testing.T) {
	const upstream = "https://github.com/o/r.git"
	first := map[string]string{
		"GIT_CONFIG_COUNT": "1", "GIT_CONFIG_KEY_0": "receive.autogc", "GIT_CONFIG_VALUE_0": "false",
	}
	third := map[string]string{
		"GIT_CONFIG_COUNT": "3", "GIT_CONFIG_KEY_2": "receive.autogc", "GIT_CONFIG_VALUE_2": "false",
	}
	for _, test := range []struct {
		name, service, upstream, count string
		want                           map[string]string
	}{
		{"push", "git-receive-pack", upstream, "", first},
		{"push, spelled apart", "git receive-pack", upstream, "0", first},
		{"after what is already set", "git-receive-pack", upstream, "2", third},
		{"push without an upstream", "git-receive-pack", "", "", nil},
		{"fetch", "git-upload-pack", upstream, "", nil},
		{"archive", "git-upload-archive", upstream, "", nil},
	} {
		got, err := withoutReceiveGC(test.service, test.upstream, test.count)
		if err != nil || !maps.Equal(got, test.want) {
			t.Errorf("%s: withoutReceiveGC = %v, %v, want %v", test.name, got, err, test.want)
		}
	}
	for _, count := range []string{"two", "-1", "1 "} {
		if got, err := withoutReceiveGC("git-receive-pack", upstream, count); err == nil {
			t.Errorf("with GIT_CONFIG_COUNT=%q, withoutReceiveGC = %v, want an error", count, got)
		}
	}
}
