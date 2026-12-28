package relay.branches_test

import data.relay.branches

# An ordinary push, which each test changes in one place.
on_github := {
	"repo": "acme/api", "actor": "worker-1", "name": "fix", "target": "agents/fix", "action": "update",
	"on_github": true, "default_branch": "main",
	"commits": [{"id": "c1", "parents": 1, "author": "A <a@example.com>", "message": "Fix"}],
	"files": [{"path": "src/a.go", "size": 10, "commit": "c1"}],
}

local := object.union(on_github, {"on_github": false, "target": "fix"})

user := {"actor": "user-1"}

# Everyone the rules apply to, and the one they do not.
restricted := [on_github, object.union(on_github, user), local]

unrestricted := object.union(local, user)

refuses(change) if {
	every push in restricted {
		count(branches.deny) == 1 with input as object.union(push, change)
	}
	accepts(unrestricted, change)
}

accepts_from_all(change) if {
	every push in array.concat(restricted, [unrestricted]) {
		accepts(push, change)
	}
}

accepts(push, change) if count(branches.deny) == 0 with input as object.union(push, change)

file(path, size) := {"files": [{"path": "a", "size": 1, "commit": "c1"}, {"path": path, "size": size, "commit": ""}]}

merge(parents) := {"commits": [{"id": "c1", "parents": parents, "author": "", "message": ""}]}

says(change, reason) if branches.deny == {reason} with input as object.union(on_github, change)

test_reasons_leave_out_the_branch if {
	says({"action": "delete", "commits": [], "files": []}, "this policy does not let you delete a branch")
	says({"action": "rewrite"}, "this policy does not let you rewrite a branch")
	says({"target": "main"}, "a push may only write to agents/ on GitHub")
	says(file(".github/x", 1), "changes .github/x, which is protected")
	says(file("big.bin", 5242881), "big.bin is over 5MiB")
	says(merge(3), "commit c1 merges more than 2 parents")
	branches.deny == {"this is the default branch; push a new branch"} with input as object.union(local, {"name": "main", "target": "main"})
}

test_create_and_update_are_accepted if {
	accepts_from_all({"action": "create"})
	accepts_from_all({"action": "update"})
}

test_delete_is_refused if refuses({"action": "delete", "commits": [], "files": []})

test_rewrite_is_refused if refuses({"action": "rewrite"})

test_a_target_outside_agents_is_refused_on_github if {
	every push in [on_github, object.union(on_github, user)] {
		every target in ["main", "agents", "agentsx/fix", "x/agents/fix"] {
			count(branches.deny) == 1 with input as object.union(push, {"target": target})
		}
	}
}

test_any_target_is_accepted_elsewhere if {
	accepts(local, {"name": "topic", "target": "topic"})
	accepts(unrestricted, {"name": "topic", "target": "topic"})
}

test_a_worker_does_not_push_the_default_branch_elsewhere if {
	count(branches.deny) == 1 with input as object.union(local, {"name": "main", "target": "main"})
}

test_a_user_pushes_the_default_branch_elsewhere if accepts(unrestricted, {"name": "main", "target": "main"})

test_protected_files_are_refused if {
	every path in [".github", ".github/workflows/ci.yaml"] {
		refuses(file(path, 1))
	}
}

test_similar_files_are_accepted if {
	every path in [".gitignore", ".github.md", "docs/.github/a"] {
		accepts_from_all(file(path, 1))
	}
}

test_a_file_over_5_mib_is_refused if refuses(file("big.bin", 5242881))

test_a_file_of_5_mib_is_accepted if accepts_from_all(file("big.bin", 5242880))

test_a_merge_of_three_is_refused if refuses(merge(3))

test_a_merge_of_two_is_accepted if accepts_from_all(merge(2))
