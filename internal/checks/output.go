package checks

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode"

	"github.com/lmarqs/git-relay/internal/relay"
)

const (
	outputLimit = 1 << 20
	tailBytes   = 2 << 10
	tailLines   = 5
)

// A shortened ID would match no commit that a policy compares it with.
var objectID = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

var errExceeded = errors.New("wrote over 1 MiB")

// limited keeps what is written to it, and calls exceeded once that is too much.
type limited struct {
	written  []byte
	exceeded func(error)
}

func (l *limited) Write(p []byte) (int, error) {
	if len(l.written)+len(p) > outputLimit {
		l.exceeded(errExceeded)
		return 0, errExceeded
	}
	l.written = append(l.written, p...)
	return len(p), nil
}

// tail keeps the end of what is written to it.
type tail struct{ kept []byte }

func (t *tail) Write(p []byte) (int, error) {
	t.kept = append(t.kept, p...)
	t.kept = t.kept[max(0, len(t.kept)-tailBytes):]
	return len(p), nil
}

// String returns the last lines, fit for the terminal of whoever pushes.
func (t *tail) String() string {
	text := strings.TrimSpace(strings.Map(printable, string(t.kept)))
	lines := strings.Split(text, "\n")
	return strings.Join(lines[max(0, len(lines)-tailLines):], "\n")
}

func printable(r rune) rune {
	if r == '\n' || unicode.IsPrint(r) {
		return r
	}
	return ' '
}

func parse(output []byte) ([]relay.Finding, error) {
	var printed struct {
		Findings []relay.Finding `json:"findings"`
	}
	err := json.Unmarshal(output, &printed,
		json.RejectUnknownMembers(true), json.WithUnmarshalers(json.UnmarshalFromFunc(refuseNull)))
	if err != nil {
		return nil, unusable(err)
	}
	if printed.Findings == nil {
		return nil, errors.New(`its output has no "findings"`)
	}
	for _, finding := range printed.Findings {
		if finding.Rule == "" {
			return nil, errors.New(`a finding has no "rule"`)
		}
		if finding.Message == "" {
			return nil, errors.New(`a finding has no "message"`)
		}
		if finding.Commit != "" && !objectID.MatchString(finding.Commit) {
			return nil, errors.New(`a finding has a "commit" that is not a full object ID`)
		}
	}
	return printed.Findings, nil
}

// refuseNull sees every value: null would pass for one that is missing.
func refuseNull(value *jsontext.Decoder, _ any) error {
	if value.PeekKind() != jsontext.KindNull {
		return errors.ErrUnsupported
	}
	if _, err := value.ReadToken(); err != nil {
		return err
	}
	return errors.New("null is not allowed")
}

// unusable shortens err, which may quote the output.
func unusable(err error) error {
	var detail tail
	fmt.Fprint(&detail, err)
	return fmt.Errorf("its output is not the JSON expected: %s", detail.String())
}
