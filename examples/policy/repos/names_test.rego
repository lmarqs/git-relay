package relay.repos_test

import data.relay.repos

facts(repo, on_server) := {"repo": repo, "actor": "worker-1", "operation": "fetch", "on_server": on_server}

test_only_the_owners_repositories_are_added if {
	count(repos.deny) == 0 with input as facts("acme/api", false)
	repos.deny == {"only repositories below acme/ are added on first use"} with input as facts("other/api", false)
}

test_any_repository_on_the_server_may_be_used if {
	count(repos.deny) == 0 with input as facts("acme/api", true)
	count(repos.deny) == 0 with input as facts("other/api", true)
}
