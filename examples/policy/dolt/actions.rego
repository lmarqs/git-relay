package relay.dolt

import data.relay.lib

# What may be done to a Dolt ref. Dolt replaces its refs as it compacts them, so a
# rewrite may. The other action is delete.
accepted_actions := {"create", "update", "rewrite"}

deny contains sprintf("this policy does not let you %s Dolt refs", [input.action]) if {
	not lib.unrestricted(input.actor.name, input.remote.host)
	not input.action in accepted_actions
}
