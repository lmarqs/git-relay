package relay.branches

import data.relay.lib

# A merge of more than two branches at once is hard to review.
max_parents := 2

deny contains sprintf("%s: commit %s merges more than %d parents", [input.name, commit.id, max_parents]) if {
	not lib.unrestricted(input.actor, input.on_github)
	some commit in input.commits
	commit.parents > max_parents
}
