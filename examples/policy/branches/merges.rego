package relay.branches

import data.relay.lib

# lib/content.rego sets the largest number of parents.
deny contains sprintf("commit %s merges more than %d parents", [commit.id, lib.max_parents]) if {
	not lib.unrestricted(input.actor.name, input.remote.host)
	some commit in input.commits
	commit.new
	count(commit.parents) > lib.max_parents
}
