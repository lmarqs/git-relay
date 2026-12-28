package relay.branches

import data.relay.lib

# What may not be done to a branch. The other actions are create and update.
refused_actions := {"delete", "rewrite"}

deny contains sprintf("%s: this policy does not let you %s a branch", [input.name, input.action]) if {
	not lib.unrestricted(input.actor, input.on_github)
	input.action in refused_actions
}
