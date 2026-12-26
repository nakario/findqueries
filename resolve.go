package findqueries

import (
	"errors"
	"fmt"
	"go/constant"
	"go/token"
	"go/types"

	"golang.org/x/tools/go/ssa"
)

// One search per SQL argument. Calls to helpers push a frame as we follow
// their returns. For a query inside a wrapper, we instead discover callers
// on demand when we encounter a parameter with no frame.
type search struct {
	*queryResolver
	active    map[visit]bool
	bindings  map[*ssa.Function]*ssa.CallCommon
	missing   *ssa.Function
	remaining int
	bytesLeft int
}

type frame struct {
	target *ssa.Function
	call   *ssa.CallCommon
	outer  *frame
}

type visit struct {
	value ssa.Value
	call  *ssa.CallCommon
}

type resolver struct {
	*search
	frame *frame
}

func (qr *queryResolver) resolve(v ssa.Value) ([]string, error) {
	r := resolver{search: &search{
		queryResolver: qr,
		active:        make(map[visit]bool),
		bindings:      make(map[*ssa.Function]*ssa.CallCommon),
		remaining:     10000,
		bytesLeft:     16 << 20,
	}}
	values, err := r.resolveCallers(v)
	if len(values) == 0 && err == nil {
		err = errors.New("no statically known query")
	}
	return values, err
}

func (r resolver) resolveCallers(v ssa.Value) ([]string, error) {
	r.missing = nil
	values, err := r.resolve(v)
	fn := r.missing
	if fn == nil {
		return values, err
	}
	// Evaluate the whole expression once per call, keeping parameters
	// from the same invocation together, including across nested wrappers.
	defer delete(r.bindings, fn)
	var results candidates
	for _, call := range r.callers[fn] {
		r.bindings[fn] = call
		results.add(r.resolveCallers(v))
		if r.remaining <= 0 {
			break
		}
	}
	return results.result()
}

const maxQueryLen = 1 << 20

// Limit work on pathological call chains and Cartesian products.
func (r resolver) limit(n int) error {
	r.remaining -= n
	if r.remaining < 0 {
		return errors.New("query resolution budget exceeded")
	}
	return nil
}

// A short expression can generate many large strings even with a bound
// on the number of alternatives. Count the bytes we construct as well.
func (r resolver) reserve(n int) error {
	r.bytesLeft -= n
	if n > maxQueryLen || r.bytesLeft < 0 {
		return errors.New("query size budget exceeded")
	}
	return nil
}

// Preserve known alternatives even if another branch is dynamic.
type candidates struct {
	strings []string
	seen    map[string]bool
	err     error
}

func (c *candidates) add(values []string, err error) {
	if c.err == nil {
		c.err = err
	}
	if c.seen == nil {
		c.seen = make(map[string]bool)
	}
	for _, s := range values {
		if !c.seen[s] {
			c.strings = append(c.strings, s)
			c.seen[s] = true
		}
	}
}

func (c *candidates) result() ([]string, error) {
	return c.strings, c.err
}

func (r resolver) resolve(v ssa.Value) ([]string, error) {
	return r.walk(v, nil)
}

func (r resolver) walk(v ssa.Value, path []selector) ([]string, error) {
	if err := r.limit(1); err != nil {
		return nil, err
	}
	key := visit{value: v}
	if r.frame != nil {
		key.call = r.frame.call
	}
	if r.active[key] {
		return nil, errors.New("cyclic query value")
	}
	r.active[key] = true
	defer delete(r.active, key)

	switch x := v.(type) {
	case *ssa.Const:
		if len(path) == 0 && x.Value != nil && x.Value.Kind() == constant.String {
			return []string{constant.StringVal(x.Value)}, nil
		}
	case *ssa.Phi:
		var results candidates
		for _, edge := range x.Edges {
			results.add(r.walk(edge, path))
		}
		return results.result()
	case *ssa.BinOp:
		if x.Op == token.ADD && len(path) == 0 {
			return r.concat(x)
		}
	case *ssa.Parameter:
		return r.parameter(x, path)
	case *ssa.FreeVar:
		if binding := r.captures[x]; binding != nil {
			return r.walk(binding, path)
		}
	case *ssa.Call:
		return r.call(x, 0, path)
	case *ssa.Extract:
		switch t := x.Tuple.(type) {
		case *ssa.Call:
			return r.call(t, x.Index, path)
		case *ssa.Lookup, *ssa.TypeAssert, *ssa.UnOp:
			if x.Index == 0 {
				return r.walk(t, path)
			}
		case *ssa.Select:
			// Select returns (index, ok, received...), with one result
			// per receive, in source order, excluding the send cases.
			i := 2
			for _, state := range t.States {
				if state.Dir == types.RecvOnly {
					if x.Index == i {
						return r.walk(state.Chan, path)
					}
					i++
				}
			}
		case *ssa.Next:
			if iter, ok := t.Iter.(*ssa.Range); ok && !t.IsString && x.Index > 0 {
				return r.walk(iter.X, prepend(selector{mapKey: x.Index == 1}, path))
			}
		}
	case *ssa.MakeInterface:
		if len(path) > 0 && path[0].asserted != nil {
			if !types.AssignableTo(x.X.Type(), path[0].asserted) {
				return nil, nil
			}
			path = path[1:]
		}
		return r.walk(x.X, path)
	case *ssa.ChangeInterface:
		return r.walk(x.X, path)
	case *ssa.TypeAssert:
		if types.IsInterface(x.AssertedType) {
			return r.walk(x.X, path)
		}
		return r.walk(x.X, prepend(selector{asserted: x.AssertedType}, path))
	case *ssa.ChangeType:
		return r.walk(x.X, path)
	case *ssa.Convert:
		if inner, ok := x.X.(*ssa.Convert); ok && len(*inner.Referrers()) == 1 && types.Identical(inner.X.Type().Underlying(), types.Typ[types.String]) {
			return r.walk(inner.X, path)
		}
	case *ssa.UnOp:
		if x.Op == token.MUL && len(path) == 0 {
			if stored := localWrite(x, x.X); stored != nil {
				return r.resolve(stored)
			}
		}
		if x.Op == token.MUL || x.Op == token.ARROW {
			return r.walk(x.X, path)
		}
	case *ssa.Field:
		return r.walk(x.X, prepend(selector{field: x.Field + 1}, path))
	case *ssa.FieldAddr:
		return r.walk(x.X, prepend(selector{field: x.Field + 1}, path))
	case *ssa.Index:
		return r.walk(x.X, prepend(selector{index: x.Index}, path))
	case *ssa.IndexAddr:
		return r.walk(x.X, prepend(selector{index: x.Index}, path))
	case *ssa.Lookup:
		if stored := localWrite(x, x.X); stored != nil {
			return r.walk(stored, path)
		}
		return r.walk(x.X, prepend(selector{index: x.Index}, path))
	case *ssa.SliceToArrayPointer:
		return r.walk(x.X, path)
	case *ssa.Slice:
		return r.slice(x, path)
	case *ssa.Alloc, *ssa.Global, *ssa.MakeSlice, *ssa.MakeMap, *ssa.MakeChan:
		return r.stores(v, path)
	}
	return nil, fmt.Errorf("unsupported query value %T", v)
}

func (r resolver) concat(x *ssa.BinOp) ([]string, error) {
	// Phi nodes in the same block select the same predecessor.
	a, aPhi := x.X.(*ssa.Phi)
	b, bPhi := x.Y.(*ssa.Phi)
	if aPhi && bPhi && a.Block() == b.Block() {
		var results candidates
		for i := range a.Edges {
			results.add(r.combine(a.Edges[i], b.Edges[i]))
		}
		return results.result()
	}
	return r.combine(x.X, x.Y)
}

func (r resolver) combine(x, y ssa.Value) ([]string, error) {
	left, err := r.resolve(x)
	right, err2 := r.resolve(y)
	return r.product(left, right, errors.Join(err, err2))
}

func (r resolver) product(left, right []string, unresolved error) ([]string, error) {
	if err := r.limit(len(left) * len(right)); err != nil {
		return nil, err
	}
	var results candidates
	results.err = unresolved
	for _, a := range left {
		for _, b := range right {
			if err := r.reserve(len(a) + len(b)); err != nil {
				return results.strings, err
			}
			results.add([]string{a + b}, nil)
		}
	}
	return results.result()
}
