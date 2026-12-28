package relay.tags_test

import data.relay.tags

push(actor, host) := {"actor": {"name": actor}, "action": "create", "remote": {"host": host}, "ref": {"type": "tag", "name": "v1"}}

test_nobody_pushes_tags_to_github if {
	tags.deny["this policy lets nobody push tags to GitHub"] with input as push("worker-1", "github.com")
	count(tags.deny) == 1 with input as push("user-1", "github.com")
}

test_a_worker_pushes_no_tags_elsewhere if {
	tags.deny == {"only user- keys push tags"} with input as push("worker-1", "")
}

test_a_user_pushes_tags_elsewhere if count(tags.deny) == 0 with input as push("user-1", "")
