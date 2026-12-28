package relay.branches

# Refuses every secret that gitleaks finds. First list the check in git-relay's
# configuration, as [check "gitleaks"]: a policy that names a check that is not
# listed does not load. Then uncomment what is below.
#
# import data.relay.lib
#
# deny contains sprintf("%s: %s", [input.name, found.message]) if {
# 	not lib.unrestricted(input.actor, input.on_github)
# 	some found in input.checks.gitleaks
# }
