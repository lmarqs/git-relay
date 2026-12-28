package gitrepo

import (
	"context"
	"fmt"
	"strings"

	"github.com/lmarqs/git-relay/internal/relay"
)

// maxTags is how many tag objects may lie between a ref and its commit. Each takes
// a process to read, and whoever pushes chooses how many there are.
const maxTags = 100

// Peel reads each tag object as the one before it names it.
func (c commits) Peel(ctx context.Context, object string) (tags []relay.Annotation, commit string, err error) {
	out, err := c.repo.git(ctx, "cat-file", "-t", object)
	if err != nil {
		return nil, "", err
	}
	objectType := strings.TrimSpace(out)
	for objectType == "tag" {
		if len(tags) == maxTags {
			return nil, "", fmt.Errorf("%s leads to its commit over more than %d tags", tags[0].ID, maxTags)
		}
		content, err := c.repo.git(ctx, "cat-file", "tag", object)
		if err != nil {
			return nil, "", err
		}
		headers, message, _ := strings.Cut(content, "\n\n")
		tag := relay.Annotation{ID: object, Message: validUTF8(strings.TrimRight(message, "\n"))}
		// Git takes no tag whose first lines are not these three.
		lines := strings.SplitN(headers, "\n", 4)
		if len(lines) < 3 {
			return nil, "", fmt.Errorf("cannot read the tag %s", object)
		}
		object = strings.TrimPrefix(lines[0], "object ")
		objectType = strings.TrimPrefix(lines[1], "type ")
		tag.Name = validUTF8(strings.TrimPrefix(lines[2], "tag "))
		if len(lines) == 4 {
			line, _, _ := strings.Cut(lines[3], "\n")
			if tagger, found := strings.CutPrefix(line, "tagger "); found {
				tag.Tagger = personOf(tagger)
			}
		}
		tags = append(tags, tag)
	}
	if objectType != "commit" {
		return tags, "", nil
	}
	return tags, object, nil
}

// personOf reads "Name <email> time zone".
func personOf(line string) relay.Person {
	name, rest, _ := strings.Cut(line, "<")
	email, _, _ := strings.Cut(rest, ">")
	return relay.Person{Name: validUTF8(strings.TrimSpace(name)), Email: validUTF8(email)}
}
