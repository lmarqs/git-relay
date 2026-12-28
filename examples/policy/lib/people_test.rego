package relay.lib_test

import data.relay.lib

test_a_user_without_github_is_unrestricted if lib.unrestricted("user-1", false)

test_everyone_else_is_restricted if {
	not lib.unrestricted("user-1", true)
	not lib.unrestricted("worker-1", false)
	not lib.unrestricted("worker-1", true)
}
