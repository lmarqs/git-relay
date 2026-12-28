package relay.branches_test

import data.relay.branches

# An ordinary push, which each test changes in one place.
mirrored := {
	"actor": {"name": "worker-1"}, "action": "update",
	"repo": {"owner": {"name": "acme"}, "name": "api"},
	"remote": {"host": "github.com", "repo": {"owner": {"name": "acme"}, "name": "api"}},
	"ref": {"type": "branch", "name": "fix"}, "target": {"name": "agents/fix"}, "default_branch": {"name": "main"},
	"commits": [commit(1, true)], "files": [file("src/a.go", 10)],
}

local := object.union(mirrored, {"remote": {"host": "", "repo": {"owner": {"name": ""}, "name": ""}}, "target": {"name": "fix"}})

user := {"actor": {"name": "user-1"}}

commit(parents, new) := {"id": "c1", "new": new, "parents": [{"id": "p"} | some _ in numbers.range(1, parents)]}

state(size) := {"type": "file", "executable": false, "id": "1f", "size": size}

no_file := {"type": "", "executable": false, "id": "", "size": 0}

file(path, size) := {"path": path, "source": "commit", "action": "create", "conflict": false, "before": no_file, "after": state(size)}

# Everyone the rules apply to, and the one they do not.
restricted := [mirrored, object.union(mirrored, user), local]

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

changes(path, size) := {"files": [file("a", 1), file(path, size)]}

merge(parents) := {"commits": [commit(parents, true)]}

pushes(name) := {"ref": {"type": "branch", "name": name}, "target": {"name": name}}

says(change, reason) if branches.deny == {reason} with input as object.union(mirrored, change)

test_reasons_leave_out_the_branch if {
	says({"action": "delete", "commits": [], "files": []}, "this policy does not let you delete a branch")
	says({"action": "rewrite"}, "this policy does not let you rewrite a branch")
	says({"target": {"name": "main"}}, "a push may only write to agents/ on GitHub")
	says(changes(".github/x", 1), "changes .github/x, which is protected")
	says(changes("big.bin", 5242881), "big.bin is over 5MiB")
	says(merge(3), "commit c1 merges more than 2 parents")
	branches.deny == {"this is the default branch; push a new branch"} with input as object.union(local, pushes("main"))
}

test_create_and_update_are_accepted if {
	accepts_from_all({"action": "create"})
	accepts_from_all({"action": "update"})
}

test_delete_is_refused if refuses({"action": "delete", "commits": [], "files": []})

test_rewrite_is_refused if refuses({"action": "rewrite"})

# An action that git-relay does not have yet.
test_an_unknown_action_is_refused if refuses({"action": "archive"})

test_a_target_outside_agents_is_refused_with_an_upstream if {
	every push in [mirrored, object.union(mirrored, user)] {
		every target in ["main", "agents", "agentsx/fix", "x/agents/fix"] {
			count(branches.deny) == 1 with input as object.union(push, {"target": {"name": target}})
		}
	}
}

test_any_target_is_accepted_elsewhere if {
	accepts(local, pushes("topic"))
	accepts(unrestricted, pushes("topic"))
}

test_a_worker_does_not_push_the_default_branch_elsewhere if {
	count(branches.deny) == 1 with input as object.union(local, pushes("main"))
}

test_a_worker_pushes_nothing_elsewhere_without_a_known_default_branch if {
	branches.deny == {"the default branch is not known"} with input as object.union(local, {"default_branch": {"name": ""}})
}

test_the_first_push_to_an_empty_upstream_is_accepted if accepts(mirrored, {"default_branch": {"name": ""}})

test_a_user_pushes_the_default_branch_elsewhere if accepts(unrestricted, pushes("main"))

test_protected_files_are_refused if {
	every path in [".github", ".github/workflows/ci.yaml"] {
		refuses(changes(path, 1))
	}
}

test_similar_files_are_accepted if {
	every path in [".gitignore", ".github.md", "docs/.github/a"] {
		accepts_from_all(changes(path, 1))
	}
}

test_a_file_over_5_mib_is_refused if refuses(changes("big.bin", 5242881))

test_a_file_of_5_mib_is_accepted if accepts_from_all(changes("big.bin", 5242880))

test_a_merge_of_three_is_refused if refuses(merge(3))

test_a_merge_of_two_is_accepted if accepts_from_all(merge(2))

test_a_merge_of_three_that_is_not_new_is_accepted if accepts_from_all({"commits": [commit(3, false)]})

# Git joined two edits, and no commit names the file.
test_content_without_a_path_is_called_by_its_id if {
	says({"files": [object.union(file("", 5242881), {"source": "clean_merge", "action": ""})]}, "1f is over 5MiB")
}

deletion(size, conflict) := {"files": [{
	"path": "big.bin", "source": "merge_preview", "action": "delete", "conflict": conflict,
	"before": state(size), "after": no_file,
}]}

test_a_big_file_that_a_conflict_leaves_is_refused if refuses(deletion(5242881, true))

test_deleting_a_big_file_is_accepted if accepts_from_all(deletion(5242881, false))
