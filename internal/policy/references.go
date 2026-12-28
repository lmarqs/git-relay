package policy

import (
	"fmt"

	"github.com/open-policy-agent/opa/v1/ast"
)

// checkReferences refuses what OPA lets pass: a rule that reads something no file
// defines, and so never applies as written.
func checkReferences(compiled *ast.Compiler) error {
	var unknown error
	for _, module := range compiled.Modules {
		for _, rule := range module.Rules {
			ast.WalkRefs(rule, func(ref ast.Ref) bool {
				if ref.HasPrefix(ast.DefaultRootRef) && len(compiled.GetRulesDynamicWithOpts(ref, ast.RulesOptions{})) == 0 {
					unknown = fmt.Errorf("%s: no file of the folder or of %s defines %s", ref[0].Location, libFolder, ref.ConstantPrefix())
				}
				return unknown != nil
			})
		}
	}
	return unknown
}
