package publisher

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"strconv"
	"strings"
)

const maxCommit = 16 << 20

// history reads commits from the objects the git user wrote. Git does not hash
// what it walks through, so only content that hashes to the ID asked for is
// believed.
type history struct {
	stop    func()
	request io.Writer
	reply   *bufio.Reader
}

// openHistory starts the git that reads the commits; cancelling ctx kills it.
func openHistory(ctx context.Context, env []string) (*history, error) {
	ctx, cancel := context.WithCancel(ctx)
	cmd := gitCommand(ctx, env, "cat-file", "--batch")
	request, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	reply, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, err
	}
	stop := func() {
		cancel()
		cmd.Wait()
	}
	return &history{stop: stop, request: request, reply: bufio.NewReader(reply)}, nil
}

// reaches reports whether old is tip or one of its ancestors.
func (h *history) reaches(tip, old string) (bool, error) {
	if tip == old {
		return true, nil
	}
	seen := map[string]bool{tip: true}
	for queue := []string{tip}; len(queue) > 0; queue = queue[1:] {
		parents, err := h.parents(queue[0])
		if err != nil {
			return false, err
		}
		for _, parent := range parents {
			if parent == old {
				return true, nil
			}
			if !seen[parent] {
				seen[parent] = true
				queue = append(queue, parent)
			}
		}
	}
	return false, nil
}

func (h *history) parents(id string) ([]string, error) {
	commit, err := h.commit(id)
	if err != nil {
		return nil, err
	}
	return parentsOf(commit, len(id))
}

// commit returns the content of the commit id, verified against its ID.
func (h *history) commit(id string) ([]byte, error) {
	if _, err := io.WriteString(h.request, id+"\n"); err != nil {
		return nil, err
	}
	header, err := h.reply.ReadString('\n')
	if err != nil {
		return nil, err
	}
	// "<id> <type> <size>", or "<id> missing".
	fields := strings.Fields(header)
	if len(fields) != 3 || fields[1] != "commit" {
		return nil, fmt.Errorf("%s is not a commit", id)
	}
	size, err := strconv.Atoi(fields[2])
	if err != nil || size < 0 || size > maxCommit {
		return nil, fmt.Errorf("%s has an unusable size", id)
	}
	// A line feed follows the content.
	content := make([]byte, size+1)
	if _, err := io.ReadFull(h.reply, content); err != nil {
		return nil, err
	}
	content = content[:size]
	if objectHash(content, len(id)) != id {
		return nil, fmt.Errorf("%s does not hash to its ID", id)
	}
	return content, nil
}

// objectHash is the ID of a commit holding content, of the kind that is
// idLength hex digits long.
func objectHash(content []byte, idLength int) string {
	var h hash.Hash = sha1.New()
	if idLength == hex.EncodedLen(sha256.Size) {
		h = sha256.New()
	}
	fmt.Fprintf(h, "commit %d\x00", len(content))
	h.Write(content)
	return hex.EncodeToString(h.Sum(nil))
}

// parentsOf returns the parents Git honours: the parent lines directly after the
// tree line. To Git, and so to the upstream, a later one means nothing.
func parentsOf(commit []byte, idLength int) ([]string, error) {
	tree, rest, _ := bytes.Cut(commit, []byte("\n"))
	if !bytes.HasPrefix(tree, []byte("tree ")) {
		return nil, errors.New("commit without a tree")
	}
	var parents []string
	for {
		var line []byte
		line, rest, _ = bytes.Cut(rest, []byte("\n"))
		parent, found := bytes.CutPrefix(line, []byte("parent "))
		if !found {
			return parents, nil
		}
		// Anything but an ID would be read by cat-file as a revision expression.
		if len(parent) != idLength || !isObjectID(string(parent)) {
			return nil, errors.New("malformed parent")
		}
		parents = append(parents, string(parent))
	}
}
