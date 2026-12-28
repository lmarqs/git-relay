package relay.branches

import data.relay.lib

# On GitHub, pushed branches live below this prefix, away from your own. It goes
# with the setting relay.branchPrefix: change both.
prefix := "agents/"

deny contains sprintf("a push may only write to %s on GitHub", [prefix]) if {
	input.remote.host != ""
	not startswith(input.target.name, prefix)
}

# Without a GitHub address, only your own keys push to the default branch.
deny contains "this is the default branch; push a new branch" if {
	input.remote.host == ""
	not lib.unrestricted(input.actor.name, input.remote.host)
	input.target.name == input.default_branch.name
}

# The rule above cannot tell which branch that is when HEAD names none.
deny contains "the default branch is not known" if {
	input.remote.host == ""
	not lib.unrestricted(input.actor.name, input.remote.host)
	input.default_branch.name == ""
}
