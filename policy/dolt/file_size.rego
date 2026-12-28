package relay.dolt

import data.relay.lib

# The largest file a push may add. Dolt writes parts of 50 MiB, and GitHub refuses
# a file over 100 MiB.
max_file := "100MiB"

deny contains sprintf("%s: %s is over %s", [input.name, file.path, max_file]) if {
	not lib.unrestricted(input.actor, input.on_github)
	limit := units.parse_bytes(max_file)
	some file in input.files
	file.size > limit
}
