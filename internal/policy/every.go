package policy

import "github.com/open-policy-agent/opa/v1/ast"

// checkEvery finds the type errors inside "every", where OPA does not look, in a copy
// of the files that says "some" in a comprehension, where it does.
func checkEvery(compiler *ast.Compiler, files modules) error {
	copies := modules{}
	for name, module := range files {
		copies[name] = module.Copy()
		ast.WalkExprs(copies[name], asComprehension)
	}
	if compiler.Compile(copies); compiler.Failed() {
		return compiler.Errors
	}
	return nil
}

func asComprehension(expr *ast.Expr) bool {
	every, ok := expr.Terms.(*ast.Every)
	if !ok {
		return false
	}
	// The domain is read outside the scope of key and value, which may share its names.
	domain := ast.VarTerm("every$domain").SetLocation(expr.Location)
	bind := ast.Assign.Expr(domain, every.Domain)
	bind.Location = expr.Location
	in := ast.Member.Call(every.Value, domain)
	if every.Key != nil {
		in = ast.MemberWithKey.Call(every.Key, every.Value, domain)
	}
	some := &ast.Expr{Location: expr.Location, Terms: &ast.SomeDecl{Location: expr.Location, Symbols: []*ast.Term{in}}}
	body := ast.NewExpr(comprehension(append([]*ast.Expr{some}, every.Body...)...))
	body.Location = expr.Location
	expr.Terms = comprehension(bind, body)
	return false
}

func comprehension(body ...*ast.Expr) *ast.Term {
	return ast.SetComprehensionTerm(ast.BooleanTerm(true), ast.NewBody(body...))
}
