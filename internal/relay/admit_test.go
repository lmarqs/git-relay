package relay

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestAdmit(t *testing.T) {
	long := make([]string, 22)
	for i := range long {
		long[i] = "no"
	}
	for name, c := range map[string]struct {
		operation string
		reasons   []string
		err       error
		want      string
	}{
		"admitted":                  {"fetch", nil, nil, ""},
		"a reason":                  {"fetch", []string{"unknown key"}, nil, "fetch refused: o/r: unknown key"},
		"two reasons":               {"push", []string{"a", ""}, nil, "push refused: o/r: a\npush refused: o/r: "},
		"an error":                  {"push", nil, errors.New("p.rego:1: broken"), "push refused: o/r: p.rego:1: broken"},
		"an error beside no reason": {"fetch", []string{}, errors.New("broken"), "fetch refused: o/r: broken"},
		"control characters":        {"fetch", []string{"a\nb\r\tc\x1b[2Jd\u0085e"}, nil, "fetch refused: o/r: a b  c [2Jd e"},
		"a phrase of bd's":          {"fetch", []string{"stale\x01info"}, nil, "fetch refused: o/r: s-tale info"},
		"too many": {"fetch", long, nil,
			strings.Repeat("fetch refused: o/r: no\n", 20) + "fetch refused: o/r: 2 more reasons were left out"},
	} {
		var folder string
		var input map[string]any
		ask := func(_ context.Context, f string, in map[string]any) ([]string, error) {
			folder, input = f, in
			return c.reasons, c.err
		}

		onServer := c.operation == "fetch"

		got := Admit(t.Context(), ask, "o/r", "worker-1", c.operation, onServer)

		if got != c.want {
			t.Errorf("%s: Admit = %q, want %q", name, got, c.want)
		}
		want := map[string]any{"repo": "o/r", "actor": "worker-1", "operation": c.operation, "on_server": onServer}
		if folder != "repos" || !reflect.DeepEqual(input, want) {
			t.Errorf("%s: asked %q %v, want repos %v", name, folder, input, want)
		}
	}
}
