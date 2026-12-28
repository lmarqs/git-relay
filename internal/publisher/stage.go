package publisher

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/lmarqs/git-relay/internal/relay"
)

// stage makes in parent the bare repository that one push is made from, holding
// the refs to publish under their real names and nothing else: a destination
// that git is given by name, it may resolve to another ref. It is written by
// hand so that its refs are read from packed-refs, whatever format git would
// choose.
func stage(parent string, pubs []relay.Publication) (string, error) {
	dir, err := os.MkdirTemp(parent, "publish-")
	if err != nil {
		return "", err
	}
	var refs strings.Builder
	for _, pub := range pubs {
		if pub.New != "" {
			fmt.Fprintf(&refs, "%s %s\n", pub.New, pub.Ref)
		}
	}
	err = errors.Join(
		os.Mkdir(filepath.Join(dir, "refs"), 0o700),
		os.WriteFile(filepath.Join(dir, "HEAD"), []byte("ref: refs/heads/main\n"), 0o600),
		os.WriteFile(filepath.Join(dir, "config"), []byte("[core]\n\trepositoryformatversion = 0\n\tbare = true\n"), 0o600),
		os.WriteFile(filepath.Join(dir, "packed-refs"), []byte(refs.String()), 0o600),
	)
	if err != nil {
		os.RemoveAll(dir)
		return "", err
	}
	return dir, nil
}
