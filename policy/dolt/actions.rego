package relay.dolt

import data.relay.lib

# Dolt replaces its refs as it compacts them, so only deleting is refused.
deny contains sprintf("%s: this policy does not let you delete Dolt refs", [input.name]) if {
	not lib.unrestricted(input.actor, input.on_github)
	input.action == "delete"
}
