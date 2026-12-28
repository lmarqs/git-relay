package relay.tags_test

import data.relay.tags

push(actor, on_github) := {
	"repo": "acme/api", "actor": actor, "name": "v1", "target": "v1", "action": "create",
	"on_github": on_github, "default_branch": "main", "commits": [], "files": [],
}

test_nobody_pushes_tags_to_github if {
	tags.deny["this policy lets nobody push tags to GitHub"] with input as push("worker-1", true)
	count(tags.deny) == 1 with input as push("user-1", true)
}

test_a_worker_pushes_no_tags_elsewhere if {
	tags.deny == {"only user- keys push tags"} with input as push("worker-1", false)
}

test_a_user_pushes_tags_elsewhere if count(tags.deny) == 0 with input as push("user-1", false)
