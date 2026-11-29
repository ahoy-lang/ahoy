package typedir

// This file builds a control-flow graph and dominator tree for a structured
// typed-IR function. The optimizer's earlier single-assignment view was enough
// for copy propagation, but expression-level optimizations (CSE, store sinking)
// need to know which definitions and expressions dominate a program point.
//
// The graph is static and built once per function per optimization run. No IR
// node is rewritten here: backends keep consuming the same structured IR.

type ssaBlock struct {
	id    int
	stmts []*Stmt
	preds []int
	succs []int
}

type ssaInfo struct {
	blocks []*ssaBlock
	idom   []int // immediate dominator index; entry dominates itself
}

func (s *ssaInfo) dominates(a, b int) bool {
	if a < 0 || b < 0 || a >= len(s.idom) || b >= len(s.idom) {
		return false
	}
	for b != a {
		next := s.idom[b]
		if next == b {
			return false
		}
		b = next
	}
	return true
}

// analyzeSSA builds a CFG from structured statements. Each branching construct
// gets its own blocks with an explicit merge block, so straight-line segments
// inside a branch remain single basic blocks for CSE.
func analyzeSSA(fn *Function) *ssaInfo {
	b := &ssaBuilder{info: &ssaInfo{}}
	entry := b.newBlock()
	b.current = entry
	b.buildList(fn.Body)
	b.info.idom = computeDominators(b.info.blocks, entry.id)
	return b.info
}

type ssaBuilder struct {
	info    *ssaInfo
	current *ssaBlock
}

func (b *ssaBuilder) newBlock() *ssaBlock {
	blk := &ssaBlock{id: len(b.info.blocks)}
	b.info.blocks = append(b.info.blocks, blk)
	return blk
}

func (b *ssaBuilder) link(from, to *ssaBlock) {
	from.succs = append(from.succs, to.id)
	to.preds = append(to.preds, from.id)
}

func (b *ssaBuilder) buildList(list []Stmt) {
	for i := range list {
		b.buildStmt(&list[i])
	}
}

func (b *ssaBuilder) buildStmt(s *Stmt) {
	switch s.Kind {
	case StmtIf:
		thenBlock, elseBlock, merge := b.newBlock(), b.newBlock(), b.newBlock()
		b.link(b.current, thenBlock)
		b.link(b.current, elseBlock)
		b.current = thenBlock
		b.buildList(s.Body)
		b.link(b.current, merge)
		b.current = elseBlock
		b.buildList(s.Else)
		b.link(b.current, merge)
		b.current = merge
	case StmtWhile, StmtForRange, StmtForIn, StmtForInDict:
		header, body, exit := b.newBlock(), b.newBlock(), b.newBlock()
		b.link(b.current, header)
		b.link(header, body)
		b.link(header, exit)
		b.current = body
		b.buildList(s.Body)
		// A loop back-edge and explicit break/continue all target header/exit.
		b.link(b.current, header)
		b.current = exit
	case StmtSwitch:
		merge := b.newBlock()
		for i := range s.Cases {
			arm := b.newBlock()
			b.link(b.current, arm)
			b.current = arm
			b.buildList(s.Cases[i].Body)
			b.link(b.current, merge)
			b.current = merge
		}
	case StmtBlock:
		// An explicit block is a lexical scope in the emitted C, so give it
		// separate CFG blocks. This prevents same-block analyses from reusing
		// or destroying a declaration that is not visible after the block.
		inner, merge := b.newBlock(), b.newBlock()
		b.link(b.current, inner)
		b.current = inner
		b.buildList(s.Body)
		b.link(b.current, merge)
		b.current = merge
	default:
		b.current.stmts = append(b.current.stmts, s)
	}
}

func computeDominators(blocks []*ssaBlock, entry int) []int {
	n := len(blocks)
	idom := make([]int, n)
	for i := range idom {
		idom[i] = -1
	}
	idom[entry] = entry
	changed := true
	for changed {
		changed = false
		for i := 0; i < n; i++ {
			if i == entry || len(blocks[i].preds) == 0 {
				continue
			}
			newIDom := -1
			for _, p := range blocks[i].preds {
				if idom[p] == -1 {
					continue
				}
				if newIDom == -1 {
					newIDom = p
				} else {
					newIDom = intersectDominators(idom, newIDom, p)
				}
			}
			if newIDom != -1 && idom[i] != newIDom {
				idom[i] = newIDom
				changed = true
			}
		}
	}
	return idom
}

func intersectDominators(idom []int, a, b int) int {
	for a != b {
		for a > b {
			a = idom[a]
		}
		for b > a {
			b = idom[b]
		}
	}
	return a
}
