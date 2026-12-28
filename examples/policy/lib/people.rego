package relay.lib

# Your own keys do as they like in a repository that has no GitHub address. To hold
# them to every rule there too, delete the body and write: unrestricted(_, _) := false
unrestricted(actor, host) if {
	startswith(actor, "user-")
	host == ""
}
