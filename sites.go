package findqueries

import (
	"go/token"
	"go/types"
	"sort"

	"github.com/pkg/errors"
	"golang.org/x/tools/go/analysis/passes/buildssa"
	"golang.org/x/tools/go/callgraph"
	"golang.org/x/tools/go/callgraph/cha"
	"golang.org/x/tools/go/ssa"
)

// declaredCall maps SSA wrappers for promoted methods, method expressions
// and bound method values back to the declaration used in the configuration.
// Query and builder argument indices never include a method receiver.
func declaredCall(fn *ssa.Function, common *ssa.CallCommon) (string, []ssa.Value) {
	obj := common.Method
	if fn != nil {
		obj, _ = fn.Object().(*types.Func)
	}
	args := common.Args
	if obj == nil {
		return "", args
	}
	sig := obj.Type().(*types.Signature)
	if sig.Recv() != nil && len(args) == sig.Params().Len()+1 {
		args = args[1:]
	}
	return obj.FullName(), args
}

// CHA may omit methods of unexported receiver types if nothing calls them.
// Include their static calls too, even when analyzing a library in isolation.
func packageCallGraph(src *buildssa.SSA) *callgraph.Graph {
	cg := cha.CallGraph(src.Pkg.Prog)
	for _, fn := range src.SrcFuncs {
		node := cg.CreateNode(fn)
		if len(node.Out) != 0 {
			continue
		}
		for _, block := range fn.Blocks {
			for _, instr := range block.Instrs {
				if site, ok := instr.(ssa.CallInstruction); ok {
					if target := site.Common().StaticCallee(); target != nil {
						callgraph.AddEdge(node, site, cg.CreateNode(target))
					}
				}
			}
		}
	}
	return cg
}

// A package using a local DB interface may never reference a concrete DB
// method, leaving CHA with no matching edge. Look up the configured methods
// in the imported type information and check the full interface contract.
type queryMethod struct {
	receiver types.Type
	pos      int
}

type methodIndex map[string][]queryMethod

func importedQueryMethods(pkg *types.Package, queriers map[string]int) methodIndex {
	index := make(methodIndex)
	for _, imp := range pkg.Imports() {
		for _, name := range imp.Scope().Names() {
			obj, ok := imp.Scope().Lookup(name).(*types.TypeName)
			if !ok {
				continue
			}
			named, ok := obj.Type().(*types.Named)
			if !ok {
				continue
			}
			for i := 0; i < named.NumMethods(); i++ {
				method := named.Method(i)
				if pos, ok := queriers[method.FullName()]; ok {
					recv := method.Type().(*types.Signature).Recv().Type()
					index[method.Name()] = append(index[method.Name()], queryMethod{recv, pos})
				}
			}
		}
	}
	return index
}

func (index methodIndex) match(call *ssa.CallCommon, wrapper *ssa.Function) (int, bool) {
	method, receiver := call.Method, call.Value.Type()
	if wrapper != nil {
		method, _ = wrapper.Object().(*types.Func)
		if method == nil || method.Type().(*types.Signature).Recv() == nil {
			return 0, false
		}
		// A method value captures its receiver, while a method
		// expression receives it as its first parameter.
		switch {
		case len(wrapper.FreeVars) == 1:
			receiver = wrapper.FreeVars[0].Type()
			if c, ok := call.Value.(*ssa.MakeClosure); ok {
				receiver = c.Bindings[0].Type()
			}
		case len(wrapper.Params) != 0:
			receiver = wrapper.Params[0].Type()
		}
	}
	iface, ok := receiver.Underlying().(*types.Interface)
	if !ok {
		return 0, false
	}
	for _, candidate := range index[method.Name()] {
		if types.Implements(candidate.receiver, iface) {
			return candidate.pos, true
		}
	}
	return 0, false
}

func findQueries(src *buildssa.SSA, queriers []querierInfo, builders []builderInfo, er ExprResolver) (queries []queryInfo, unresolved []queryInfo, calls []call, err error) {
	pkg := src.Pkg
	queriersMap := make(map[string]int)
	for _, qi := range queriers {
		queriersMap[qi.FullName] = qi.QueryPos
	}
	methods := importedQueryMethods(pkg.Pkg, queriersMap)
	cg := packageCallGraph(src)
	qr := newQueryResolver(pkg, builders, cg)
	queries = make([]queryInfo, 0)
	unresolved = make([]queryInfo, 0)
	calls = make([]call, 0)

	record := func(site ssa.CallInstruction, args []ssa.Value, pos int) error {
		if pos < 0 || pos >= len(args) {
			return errors.Errorf("invalid query argument index %d at %s", pos, pkg.Prog.Fset.Position(site.Pos()))
		}
		qi := queryInfo{
			Caller:  site.Parent().RelString(pkg.Pkg),
			Pos:     pkg.Prog.Fset.Position(site.Pos()).String(),
			sitePos: site.Pos(),
		}
		if expr := er.ResolveFrom(site.Pos()); expr != nil {
			qi.Expr = types.ExprString(expr)
		} else {
			return errors.Errorf("found an unexpected call at %s", qi.Pos)
		}
		values, err := qr.resolve(args[pos])
		if err != nil {
			qi.err = err
			unresolved = append(unresolved, qi)
		}
		for _, query := range values {
			qi.Query = query
			queries = append(queries, qi)
		}
		return nil
	}

	for fn, node := range cg.Nodes {
		if fn == nil || fn.Package() != pkg {
			continue
		}
		caller := fn.RelString(pkg.Pkg)
		matched := make(map[ssa.CallInstruction]map[string]bool)
		for _, e := range node.Out {
			target, site := e.Callee.Func, e.Site
			callee := target.RelString(pkg.Pkg)
			calls = append(calls, call{caller, callee})
			if site == nil || site.Pos() == token.NoPos {
				continue
			}
			name, args := declaredCall(target, site.Common())
			pos, ok := queriersMap[callee]
			if !ok {
				pos, ok = queriersMap[name]
			}
			if !ok && target.Synthetic != "" {
				pos, ok = methods.match(site.Common(), target)
			}
			if !ok {
				continue
			}
			if common := site.Common(); !common.IsInvoke() && common.StaticCallee() == nil {
				if matched[site] != nil || !qr.targets(common.Value)[target] {
					continue
				}
			}
			// Multiple wrappers may point to the same declared method.
			if matched[site][name] {
				continue
			}
			if matched[site] == nil {
				matched[site] = make(map[string]bool)
			}
			matched[site][name] = true
			if err := record(site, args, pos); err != nil {
				return nil, nil, nil, err
			}
		}
		// An interface declared as a querier can have no known concrete
		// implementations, and thus no outgoing edge in the call graph.
		for _, block := range fn.Blocks {
			for _, instr := range block.Instrs {
				site, ok := instr.(ssa.CallInstruction)
				if !ok || !site.Common().IsInvoke() || matched[site] != nil {
					continue
				}
				common := site.Common()
				pos, ok := queriersMap[common.Method.FullName()]
				if !ok {
					pos, ok = methods.match(common, nil)
				}
				if ok {
					if err := record(site, common.Args, pos); err != nil {
						return nil, nil, nil, err
					}
				}
			}
		}
	}
	sort.Slice(queries, func(i, j int) bool {
		a, b := queries[i].sitePos, queries[j].sitePos
		// The files in the token set may have been parsed in parallel.
		if af, bf := pkg.Prog.Fset.File(a), pkg.Prog.Fset.File(b); af != bf {
			return af.Name() < bf.Name()
		}
		if a != b {
			return a < b
		}
		return queries[i].Query < queries[j].Query
	})
	sort.Slice(calls, func(i, j int) bool {
		if calls[i].Caller != calls[j].Caller {
			return calls[i].Caller < calls[j].Caller
		}
		return calls[i].Callee < calls[j].Callee
	})
	return queries, unresolved, calls, nil
}
