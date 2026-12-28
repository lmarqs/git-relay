package relay

import "context"

// Admit asks the policy whether in may go on. Admitting a repository that is not
// on the server adds it. An empty refusal admits. A policy that cannot answer
// refuses.
func Admit(ctx context.Context, ask Ask, in RepoInput) (refusal string) {
	whys, err := ask(ctx, "repos", in)
	if err != nil {
		whys = []string{err.Error()}
	}
	if len(whys) == 0 {
		return ""
	}
	repo := in.Repo.String()
	var reasons []reason
	for _, why := range whys {
		reasons = append(reasons, reason{repo, why})
	}
	return refusalText(in.Operation, repo, reasons)
}
