package relay

import (
	"context"
	"errors"
)

// Result is what became of a publication.
type Result int

const (
	Accepted    Result = iota + 1 // the upstream holds every New; 0 is left out so that a zero Outcome does not accept
	Moved                         // a ref is no longer at its Old
	Unreachable                   // the upstream did not confirm the push, and may or may not have applied it
	Refused                       // the upstream rejected the push
)

// Outcome is the upstream's answer to a push.
type Outcome struct {
	Result Result
	// Detail is why the push was Refused. The pusher is shown it, so it holds no
	// credential. A ref that moved is Moved, never Refused: bd sync is kept from
	// retrying on whatever Detail says.
	Detail string
}

// Publish writes every publication to the upstream in one atomic push, each
// leased on its Old, which is "" for a ref that must not exist yet. An upstream
// that already holds New has Accepted it. An error means the upstream did not
// confirm the push, and relay does not show it: whoever implements Publish tells
// the pusher why. One that matches ErrNotSent is the exception.
type Publish func(ctx context.Context, p []Publication) (Outcome, error)

// ErrNotSent marks an error of a Publish that sent nothing. The refusal carries
// the error's text.
var ErrNotSent = errors.New("nothing was sent")

func (p push) publications(us []Update) []Publication {
	if p.snapshot.Upstream == "" {
		return nil
	}
	var publications []Publication
	for _, u := range us {
		n, _ := namespaceOf(u.Ref)
		publications = append(publications, Publication{Ref: n.prefix + p.target(n, u), Old: u.Old, New: u.New})
	}
	return publications
}

// publishTogether publishes us under the repository's lock, unless a refresh
// since the push was judged has left no room for it.
func (p push) publishTogether(ctx context.Context, us []Update) string {
	publications := p.publications(us)
	if len(publications) == 0 {
		return ""
	}
	installed, err := p.deps.Lock(ctx)
	if err != nil {
		return p.refuse(err.Error())
	}
	if !roomFor(installed, us) {
		return p.outcomeRefusal(Outcome{Result: Moved})
	}
	outcome, err := p.deps.Publish(ctx, publications)
	switch {
	case errors.Is(err, ErrNotSent):
		return p.refuse(err.Error())
	case err != nil:
		// It may have gone out: the zero Outcome leaves it unconfirmed.
		outcome = Outcome{}
	case outcome.Result == Unreachable:
		p.deps.MarkOutage()
	}
	return p.outcomeRefusal(outcome)
}

// refuse refuses the whole push.
func (p push) refuse(why string) string {
	return refusalText("push", p.repo, []reason{{p.repo, why}})
}

func (p push) outcomeRefusal(o Outcome) string {
	switch o.Result {
	case Accepted:
		return ""
	case Moved:
		return movedRefusal(p.repo)
	case Refused:
		return p.refuse("the upstream refused it: " + o.Detail)
	}
	return p.refuse("the upstream did not confirm the push; push again later")
}
