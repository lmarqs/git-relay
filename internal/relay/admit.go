package relay

import "context"

// Admit asks the policy whether actor may fetch from repo, or push to it, as
// operation says. An empty refusal admits. A policy that cannot answer refuses.
func Admit(ctx context.Context, ask Ask, repo, actor, operation string) (refusal string) {
	whys, err := ask(ctx, "repos", map[string]any{"repo": repo, "actor": actor, "operation": operation})
	if err != nil {
		whys = []string{err.Error()}
	}
	if len(whys) == 0 {
		return ""
	}
	var reasons []reason
	for _, why := range whys {
		reasons = append(reasons, reason{repo, why})
	}
	return refusalText(operation, repo, reasons)
}
