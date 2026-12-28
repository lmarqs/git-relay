package relay.repos_test

import data.relay.repos

request(actor, operation) := {
	"actor": {"name": actor}, "operation": operation, "repo": {"owner": {"name": "acme"}, "name": "api"},
	"remote": {"host": "github.com", "repo": {"owner": {"name": "acme"}, "name": "api"}}, "on_server": true,
}

test_unknown_keys_are_refused if {
	every actor in ["", "root", "worker", "a-worker-1", "User-1"] {
		count(repos.deny) == 1 with input as request(actor, "fetch")
	}
}

test_workers_and_users_are_accepted if {
	every actor in ["worker-1", "user-1"] {
		every operation in ["fetch", "push"] {
			count(repos.deny) == 0 with input as request(actor, operation)
		}
	}
}
