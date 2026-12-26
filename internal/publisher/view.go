package publisher

import (
	"fmt"
	"os"
	"path/filepath"
)

// viewObjects makes a directory of the daemon's, inside parent, that shows git
// the packs and loose objects of dir and nothing else of it. Git follows
// info/alternates and echoes what it cannot parse there, and the git user, who
// owns dir, could link it to any file the daemon reads.
func viewObjects(parent, dir string) (string, error) {
	view, err := os.MkdirTemp(parent, "objects-")
	if err != nil {
		return "", err
	}
	names := []string{"pack"}
	for first := range 256 {
		names = append(names, fmt.Sprintf("%02x", first))
	}
	for _, name := range names {
		if err := os.Symlink(filepath.Join(dir, name), filepath.Join(view, name)); err != nil {
			os.RemoveAll(view)
			return "", err
		}
	}
	return view, nil
}
