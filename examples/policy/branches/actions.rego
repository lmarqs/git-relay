package relay.branches

import data.relay.lib

# What may be done to a branch. The other actions are rewrite and delete.
accepted_actions := {"create", "update"}

deny contains sprintf("this policy does not let you %s a branch", [input.action]) if {
	not lib.unrestricted(input.actor.name, input.remote.host)
	not input.action in accepted_actions
}
