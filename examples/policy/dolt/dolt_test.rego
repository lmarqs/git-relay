package relay.dolt_test

import data.relay.dolt

push(actor, host) := {
	"actor": {"name": actor}, "action": "update", "remote": {"host": host},
	"ref": {"type": "dolt", "name": "data"}, "files": [],
}

restricted := [push("worker-1", "github.com"), push("user-1", "github.com"), push("worker-1", "")]

unrestricted := push("user-1", "")

refuses(change) if {
	every ref in restricted {
		count(dolt.deny) == 1 with input as object.union(ref, change)
	}
	count(dolt.deny) == 0 with input as object.union(unrestricted, change)
}

accepts(change) if {
	every ref in array.concat(restricted, [unrestricted]) {
		count(dolt.deny) == 0 with input as object.union(ref, change)
	}
}

part(size) := {"files": [{"path": "part", "after": {"id": "1f", "size": size}}]}

test_delete_is_refused if refuses({"action": "delete"})

says(change, reason) if dolt.deny == {reason} with input as object.union(push("worker-1", "github.com"), change)

test_reasons_leave_out_the_ref if {
	says({"action": "delete"}, "this policy does not let you delete Dolt refs")
	says(part(104857601), "part is over 100MiB")
}

test_other_actions_are_accepted if {
	every action in ["create", "update", "rewrite"] {
		accepts({"action": action})
	}
}

# An action that git-relay does not have yet.
test_an_unknown_action_is_refused if refuses({"action": "archive"})

test_a_file_over_100_mib_is_refused if refuses(part(104857601))

test_a_file_of_100_mib_is_accepted if accepts(part(104857600))
