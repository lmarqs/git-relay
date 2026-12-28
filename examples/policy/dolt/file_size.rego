package relay.dolt

import data.relay.lib

# The largest file a push may add. The limit in branches/ would refuse a sync: Dolt
# writes parts of up to 50 MiB. GitHub refuses a file over 100 MiB.
max_file := "100MiB"

deny contains sprintf("%s is over %s", [lib.file_name(file.path, file.after.id), max_file]) if {
	not lib.unrestricted(input.actor.name, input.remote.host)
	limit := units.parse_bytes(max_file)
	some file in input.files
	file.after.size > limit
}
