package usenet

import (
	"errors"

	"github.com/srliao/snzbd/internal/core/article"
)

// outcome is what one provider has said about the article being fetched.
// tried slices are indexed like gen.provs.
type outcome uint8

const (
	untried outcome = iota
	said430
	corrupt // served something unusable
)

// errExhausted means every provider has answered; the caller turns it into
// article.ErrMissing or the last corrupt-article error.
var errExhausted = errors.New("usenet: every provider answered")

// next returns the untried, usable providers of the lowest priority group
// that has one. A group is skipped only when its untried providers are in
// backoff, so when nothing remains and one of them was skipped, the article
// is not known to be missing: that is article.ErrNoProvider.
func (p *Pool) next(g *gen, tried []outcome, l lane) ([]*provider, error) {
	provs := g.provs
	blocked := len(provs) == 0
	for i := 0; i < len(provs); {
		group := provs[i].cfg.Group
		var out []*provider
		for ; i < len(provs) && provs[i].cfg.Group == group; i++ {
			switch pr := provs[i]; {
			case tried[i] != untried:
			case p.usable(pr, l):
				out = append(out, pr)
			default:
				blocked = true
			}
		}
		if len(out) > 0 {
			return out, nil
		}
	}
	if blocked {
		return nil, article.ErrNoProvider
	}
	return nil, errExhausted
}

// slotKind is 1 for a backfill request, made after some provider said 430.
func slotKind(tried []outcome) int {
	for _, o := range tried {
		if o == said430 {
			return 1
		}
	}
	return 0
}
