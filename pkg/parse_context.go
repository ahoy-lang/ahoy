package ahoy

type parseCancellation struct {
	err error
}

// checkParseBudget is deliberately amortized: current() is one of the parser's
// hottest functions, but a context select on every token would be visible in
// normal compiler profiles. Checking every 256 visits bounds cancellation delay
// while keeping the no-context path to an integer increment and branch.
func (p *Parser) checkParseBudget() {
	if p.parseCtx == nil {
		return
	}
	p.budgetTick++
	if p.budgetTick&255 != 0 {
		return
	}
	select {
	case <-p.parseCtx.Done():
		panic(parseCancellation{err: p.parseCtx.Err()})
	default:
	}
}

func (p *Parser) checkParseBudgetNow() {
	if p.parseCtx == nil {
		return
	}
	select {
	case <-p.parseCtx.Done():
		panic(parseCancellation{err: p.parseCtx.Err()})
	default:
	}
}
