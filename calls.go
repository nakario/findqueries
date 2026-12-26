package findqueries

import (
	"errors"
	"fmt"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/callgraph"
	"golang.org/x/tools/go/ssa"
)

// Index package-local definitions that aren't available via Value.Referrers.
// In particular, globals have no referrer list and a free variable is
// initialized at the MakeClosure in the enclosing function.
type queryResolver struct {
	pkg      *types.Package
	builders map[string]builderInfo
	globals  map[*ssa.Global][]ssa.Instruction
	captures map[*ssa.FreeVar]ssa.Value
	callers  map[*ssa.Function][]*ssa.CallCommon
	invokes  map[*ssa.CallCommon][]*ssa.Function
}

func newQueryResolver(pkg *ssa.Package, builders []builderInfo, cg *callgraph.Graph) *queryResolver {
	qr := &queryResolver{
		pkg:      pkg.Pkg,
		builders: make(map[string]builderInfo),
		globals:  make(map[*ssa.Global][]ssa.Instruction),
		captures: make(map[*ssa.FreeVar]ssa.Value),
		callers:  make(map[*ssa.Function][]*ssa.CallCommon),
		invokes:  make(map[*ssa.CallCommon][]*ssa.Function),
	}
	for _, b := range builders {
		qr.builders[b.FullName] = b
	}
	var indirect []*ssa.CallCommon
	for fn, node := range cg.Nodes {
		// Synthetic method and generic wrappers have no package, but
		// forward arguments to real functions in the package.
		if fn == nil || (fn.Package() != nil && fn.Package() != pkg) {
			continue
		}
		for _, e := range node.Out {
			if e.Site == nil {
				continue
			}
			site, target := e.Site.Common(), e.Callee.Func
			if site.IsInvoke() {
				qr.invokes[site] = append(qr.invokes[site], target)
			} else if site.StaticCallee() == nil {
				continue
			}
			qr.callers[target] = append(qr.callers[target], site)
		}
		for _, block := range fn.Blocks {
			for _, instr := range block.Instrs {
				switch x := instr.(type) {
				case ssa.CallInstruction:
					site := x.Common()
					if site.StaticCallee() == nil && !site.IsInvoke() {
						if _, builtin := site.Value.(*ssa.Builtin); !builtin {
							indirect = append(indirect, site)
						}
					}
				case *ssa.MakeClosure:
					for i, v := range x.Fn.(*ssa.Function).FreeVars {
						qr.captures[v] = x.Bindings[i]
					}
				case *ssa.UnOp:
					qr.globalRef(x.X, x)
				case *ssa.Store:
					qr.globalRef(x.Addr, x)
				case *ssa.FieldAddr:
					qr.globalRef(x.X, x)
				case *ssa.IndexAddr:
					qr.globalRef(x.X, x)
				}
			}
		}
	}
	for _, site := range indirect {
		for target := range qr.targets(site.Value) {
			qr.callers[target] = append(qr.callers[target], site)
		}
	}
	return qr
}

func (qr *queryResolver) globalRef(v ssa.Value, instr ssa.Instruction) {
	if g, ok := v.(*ssa.Global); ok {
		qr.globals[g] = append(qr.globals[g], instr)
	}
}

func (r resolver) parameter(p *ssa.Parameter, path []selector) ([]string, error) {
	fn := p.Parent()
	call := r.bindings[fn]
	for f := r.frame; f != nil; f = f.outer {
		if f.target == fn {
			call = f.call
			r.frame = f.outer
			break
		}
	}
	if call == nil {
		if len(r.callers[fn]) > 0 {
			r.missing = fn
		}
		return nil, fmt.Errorf("unknown argument %s of %s", p.Name(), fn)
	}
	arg := argument(call, p)
	if arg == nil {
		return nil, errors.New("missing argument")
	}
	if call.IsInvoke() && p == fn.Params[0] {
		path = prepend(selector{asserted: p.Type()}, path)
	}
	return r.walk(arg, path)
}

func argument(site *ssa.CallCommon, p *ssa.Parameter) ssa.Value {
	i := slices.Index(p.Parent().Params, p)
	if site.IsInvoke() {
		// The receiver of an interface call is separate from Args.
		if i == 0 {
			return site.Value
		}
		i--
	}
	if i < 0 || i >= len(site.Args) {
		return nil
	}
	return site.Args[i]
}

func (r resolver) call(x *ssa.Call, index int, path []selector) ([]string, error) {
	if fn := x.Call.StaticCallee(); fn != nil {
		return r.returnValue(fn, x, index, path)
	}
	if b, ok := x.Call.Value.(*ssa.Builtin); ok && b.Name() == "append" {
		return r.appended(x.Call.Args, path)
	}
	var results candidates
	if x.Call.IsInvoke() {
		for _, fn := range r.invokes[&x.Call] {
			results.add(r.returnValue(fn, x, index, path))
		}
		return results.result()
	}
	for fn := range r.targets(x.Call.Value) {
		results.add(r.returnValue(fn, x, index, path))
	}
	return results.result()
}

func (r resolver) returnValue(fn *ssa.Function, x *ssa.Call, index int, path []selector) ([]string, error) {
	name, args := declaredCall(fn, &x.Call)
	b, ok := r.builders[name]
	if !ok {
		b, ok = r.builders[fn.RelString(r.pkg)]
	}
	if ok && b.RetIndex == index {
		if b.ArgIndex < 0 || b.ArgIndex >= len(args) {
			return nil, fmt.Errorf("invalid argument index for builder %s", name)
		}
		return r.walk(args[b.ArgIndex], path)
	}
	switch name {
	case "fmt.Sprintf", "fmt.Sprint":
		return r.format(x)
	case "strings.Join":
		return r.join(args)
	case "strings.TrimSpace":
		values, err := r.resolve(args[0])
		results := candidates{err: err}
		for _, v := range values {
			results.add([]string{strings.TrimSpace(v)}, nil)
		}
		return results.result()
	case "(*strings.Builder).String", "(*bytes.Buffer).String":
		return r.writtenStrings(x)
	}
	r.frame = &frame{target: fn, call: &x.Call, outer: r.frame}
	var results candidates
	for _, block := range fn.Blocks {
		// Branches and jumps only direct control flow. Panic paths don't
		// return a value, so only inspect the actual return instructions.
		if n := len(block.Instrs); n > 0 {
			if ret, ok := block.Instrs[n-1].(*ssa.Return); ok && index < len(ret.Results) {
				results.add(r.walk(ret.Results[index], path))
			}
		}
	}
	return results.result()
}

// CHA links an indirect call to every function with the same signature.
// Follow the function value to avoid treating unrelated callbacks as SQL.
func (qr *queryResolver) targets(value ssa.Value) map[*ssa.Function]bool {
	targets := make(map[*ssa.Function]bool)
	seen := make(map[ssa.Value]bool)
	var visit func(ssa.Value)
	visit = func(v ssa.Value) {
		if v == nil || seen[v] {
			return
		}
		seen[v] = true
		switch x := v.(type) {
		case *ssa.Function:
			targets[x] = true
		case *ssa.MakeClosure:
			visit(x.Fn)
		case *ssa.ChangeType:
			visit(x.X)
		case *ssa.Phi:
			for _, edge := range x.Edges {
				visit(edge)
			}
		case *ssa.FreeVar:
			visit(qr.captures[x])
		case *ssa.Parameter:
			for _, site := range qr.callers[x.Parent()] {
				visit(argument(site, x))
			}
		case *ssa.UnOp:
			if x.Op == token.MUL {
				visit(x.X)
			}
		case *ssa.Global, *ssa.Alloc:
			for _, use := range qr.referrers(v) {
				if store, ok := use.(*ssa.Store); ok && store.Addr == v {
					visit(store.Val)
				}
			}
		}
	}
	visit(value)
	return targets
}
