package publisher

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// shown names the directories of an object directory that git gets to see.
var shown = shownNames()

func shownNames() []string {
	names := []string{"pack"}
	for first := range 256 {
		names = append(names, fmt.Sprintf("%02x", first))
	}
	return names
}

// viewObjects makes a directory of the daemon's, inside parent, that shows git
// the packs and loose objects of dir and nothing else of it. Git follows
// info/alternates and echoes what it cannot parse there, and the git user, who
// owns dir, could link it to any file the daemon reads.
func viewObjects(parent, dir string) (string, error) {
	view, err := os.MkdirTemp(parent, "objects-")
	if err != nil {
		return "", err
	}
	for _, name := range shown {
		if err := os.Symlink(filepath.Join(dir, name), filepath.Join(view, name)); err != nil {
			os.RemoveAll(view)
			return "", err
		}
	}
	return view, nil
}

// refuseLinks fails if a directory that viewObjects shows of dir is a symbolic
// link or holds one: the git user could lead git to any objects the daemon
// reads. It follows no link, and its error does not say where one leads.
func refuseLinks(dir string) error {
	for _, name := range shown {
		// Git removes a directory it has emptied, at any time.
		if err := refuseLinksIn(filepath.Join(dir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

func refuseLinksIn(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return linkError(path)
	}
	if !info.IsDir() {
		return nil
	}
	// It may have become a link since.
	opened, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_DIRECTORY, 0)
	if err != nil {
		return err
	}
	defer opened.Close()
	entries, err := opened.ReadDir(-1)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Type()&fs.ModeSymlink != 0 {
			return linkError(filepath.Join(path, entry.Name()))
		}
	}
	return nil
}

func linkError(path string) error {
	return fmt.Errorf("%q is a symbolic link, and objects are not read through one", path)
}
