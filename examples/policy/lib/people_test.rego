package relay.lib_test

import data.relay.lib

test_a_user_without_github_is_unrestricted if lib.unrestricted("user-1", "")

test_everyone_else_is_restricted if {
	not lib.unrestricted("user-1", "github.com")
	not lib.unrestricted("worker-1", "")
	not lib.unrestricted("worker-1", "github.com")
}
