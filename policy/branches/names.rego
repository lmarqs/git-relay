package relay.branches

import data.relay.lib

# On GitHub, pushed branches live below this prefix, away from your own. It goes
# with the setting relay.branchPrefix: change both.
prefix := "agents/"

deny contains sprintf("%s: a push may only write to %s on GitHub", [input.target, prefix]) if {
	input.on_github
	not startswith(input.target, prefix)
}

# Without a GitHub address, only your own keys push to the default branch.
deny contains sprintf("%s is the default branch; push a new branch", [input.name]) if {
	not input.on_github
	not lib.unrestricted(input.actor, input.on_github)
	input.name == input.default_branch
}
