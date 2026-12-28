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

store := "0123456789abcdefghijklmnopqrstuv"

file(path, size) := {"path": path, "after": {"type": "file", "id": "1f", "size": size}}

part(size) := {"files": [file(concat("/", [store, "0001"]), size)]}

changes(path) := {"files": [file("manifest", 1), file(path, 1)]}

merge(parents, new) := {"commits": [{"id": "c1", "new": new, "parents": [{"id": "p"} | some _ in numbers.range(1, parents)]}]}

# Also when another rule refuses the push too.
refuses_for(reason, change) if {
	every ref in restricted {
		reason in dolt.deny with input as object.union(ref, change)
	}
	count(dolt.deny) == 0 with input as object.union(unrestricted, change)
}

test_delete_is_refused if refuses({"action": "delete"})

says(change, reason) if dolt.deny == {reason} with input as object.union(push("worker-1", "github.com"), change)

test_reasons_leave_out_the_ref if {
	says({"action": "delete"}, "this policy does not let you delete Dolt refs")
	says(part(104857601), "0123456789abcdefghijklmnopqrstuv/0001 is over 100MiB")
	says(changes("big.bin"), "big.bin is not a file that Dolt writes")
	says(merge(3, true), "commit c1 merges more than 2 parents")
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

test_protected_files_are_refused if {
	every path in [".github", ".github/workflows/x.yml"] {
		refuses_for(sprintf("changes %s, which is protected", [path]), changes(path))
	}
}

test_a_merge_of_three_is_refused if refuses(merge(3, true))

test_a_merge_of_two_is_accepted if accepts(merge(2, true))

test_a_merge_of_three_that_is_not_new_is_accepted if accepts(merge(3, false))

test_what_dolt_writes_is_accepted if {
	every name in ["", ".darc", ".records", ".tail", ".darc.records", ".darc.tail"] {
		accepts(changes(concat("", [store, name])))
		accepts(changes(concat("", [store, name, "/0001"])))
	}
}

test_other_files_are_refused if {
	every path in [
		"big.bin", "Manifest", "manifest/0001", "a/manifest", "manifest\n",
		"0123456789abcdefghijklmnopqrstu", "0123456789abcdefghijklmnopqrstuvv",
		"0123456789abcdefghijklmnopqrstuw", "0123456789ABCDEFGHIJKLMNOPQRSTUV",
		"0123456789abcdefghijklmnopqrstuv.sh", "0123456789abcdefghijklmnopqrstuv/a", "a/0123456789abcdefghijklmnopqrstuv",
	] {
		refuses(changes(path))
	}
}

refuses_type(type) if {
	every path in ["manifest", store, concat("/", [store, "0001"])] {
		entry := {"files": [{"path": path, "after": {"type": type, "id": "1f", "size": 0}}]}
		refuses(entry)
		says(entry, sprintf("%s is a %s, and Dolt writes only regular files", [path, type]))
	}
}

test_a_symlink_is_refused if refuses_type("symlink")

test_a_submodule_is_refused if refuses_type("submodule")

# Dolt removes every file that its manifest does not name.
test_removing_another_file_is_accepted if {
	accepts({"files": [{"path": "big.bin", "after": {"type": "", "id": "", "size": 0}}]})
}

# Git joined two edits, and no commit names the file.
test_content_without_a_path_is_accepted if {
	accepts({"files": [{"path": "", "after": {"type": "", "id": "1f", "size": 1}}]})
}
