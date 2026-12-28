package relay.repos_test

import data.relay.repos

facts(owner, on_server) := {
	"actor": {"name": "worker-1"}, "operation": "fetch", "repo": {"owner": {"name": owner}, "name": "api"},
	"remote": {"host": "github.com", "repo": {"owner": {"name": owner}, "name": "api"}}, "on_server": on_server,
}

test_only_the_owners_repositories_are_added if {
	count(repos.deny) == 0 with input as facts("acme", false)
	repos.deny == {"only repositories below acme/ are added on first use"} with input as facts("other", false)
}

test_any_repository_on_the_server_may_be_used if {
	count(repos.deny) == 0 with input as facts("acme", true)
	count(repos.deny) == 0 with input as facts("other", true)
}
