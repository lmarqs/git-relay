package relay.repos

# Who may fetch and push at all. A key's name is the GIT_ACTOR in its line of
# authorized_keys. To accept other names, add how they start.
known := {"worker-", "user-"}

deny contains "unknown key: its name starts with neither worker- nor user-" if {
	not strings.any_prefix_match(input.actor.name, known)
}
