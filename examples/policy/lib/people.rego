package relay.lib

# Your own keys do as they like in a repository that has no GitHub address. To hold
# them to every rule there too, delete the body and write: unrestricted(_, _) := false
unrestricted(actor, on_github) if {
	startswith(actor, "user-")
	on_github == false
}
