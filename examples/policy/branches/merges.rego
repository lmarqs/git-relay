package relay.branches

import data.relay.lib

# A merge of more than two branches at once is hard to review. One that GitHub has
# already, as when a branch merges main, is not looked at again.
max_parents := 2

deny contains sprintf("commit %s merges more than %d parents", [commit.id, max_parents]) if {
	not lib.unrestricted(input.actor.name, input.remote.host)
	some commit in input.commits
	commit.new
	count(commit.parents) > max_parents
}
