package relay.branches

import data.relay.lib

# The largest file a push may add.
max_file := "5MiB"

deny contains sprintf("%s is over %s", [lib.file_name(file.path, file.after.id), max_file]) if {
	not lib.unrestricted(input.actor.name, input.remote.host)
	limit := units.parse_bytes(max_file)
	some file in input.files
	file.after.size > limit
}

# A conflict over a file that the branch deleted: the default branch's is still there.
deny contains sprintf("%s is over %s", [file.path, max_file]) if {
	not lib.unrestricted(input.actor.name, input.remote.host)
	limit := units.parse_bytes(max_file)
	some file in input.files
	file.conflict
	file.after.type == ""
	file.before.size > limit
}
