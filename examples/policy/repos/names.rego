package relay.repos

# Which repositories are added from GitHub the first time they are named. Put
# your own owner's name, in lower case, in place of acme, here and in
# names_test.rego.
deny contains "only repositories below acme/ are added on first use" if {
	not input.on_server
	not startswith(input.repo, "acme/")
}
