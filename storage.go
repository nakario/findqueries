package findqueries

import (
	"errors"
	"go/constant"
	"go/token"
	"go/types"
	"slices"

	"golang.org/x/tools/go/ssa"
)

// Track the requested part of a composite value back to its construction.
// For rows[i].SQL the path is [index i, field SQL]. An unknown index (as
// in a range loop) matches every element, but never another struct field.
type selector struct {
	field    int // one-based, zero for collection elements
	index    ssa.Value
	mapKey   bool
	asserted types.Type
}

func prepend(s selector, path []selector) []selector {
	return append([]selector{s}, path...)
}

func (s selector) matches(index ssa.Value) bool {
	equal, known := compareIndex(s.index, index)
	return s.field == 0 && (!known || equal)
}

func (qr *queryResolver) referrers(v ssa.Value) []ssa.Instruction {
	if g, ok := v.(*ssa.Global); ok {
		return qr.globals[g]
	}
	if refs := v.Referrers(); refs != nil {
		return *refs
	}
	return nil
}

func (r resolver) stores(v ssa.Value, path []selector) ([]string, error) {
	var results candidates
	r.collect(v, path, &results)
	return results.result()
}

func (r resolver) collect(v ssa.Value, path []selector, results *candidates) {
	for _, use := range r.referrers(v) {
		switch x := use.(type) {
		case *ssa.Store:
			if x.Addr == v {
				results.add(r.walk(x.Val, path))
			}
		case *ssa.Send:
			if x.Chan == v {
				results.add(r.walk(x.X, path))
			}
		case *ssa.Select:
			for _, state := range x.States {
				if state.Chan == v && state.Dir == types.SendOnly {
					results.add(r.walk(state.Send, path))
				}
			}
		case *ssa.UnOp:
			// A map or slice stored in a global can be updated through
			// a separate load, for example in a user-defined init.
			if x.Op == token.MUL {
				r.collect(x, path, results)
			}
		case *ssa.MakeClosure:
			for i, binding := range x.Bindings {
				if binding == v {
					r.collect(x.Fn.(*ssa.Function).FreeVars[i], path, results)
				}
			}
		}
		if len(path) == 0 {
			continue
		}
		head, tail := path[0], path[1:]
		switch x := use.(type) {
		case *ssa.FieldAddr:
			if head.field == x.Field+1 {
				r.collect(x, tail, results)
			}
		case *ssa.IndexAddr:
			if x.X == v && head.matches(x.Index) {
				r.collect(x, tail, results)
			}
		case *ssa.MapUpdate:
			if x.Map == v && head.matches(x.Key) {
				if head.mapKey {
					results.add(r.walk(x.Key, tail))
				} else {
					results.add(r.walk(x.Value, tail))
				}
			}
		}
	}
}

func (r resolver) slice(x *ssa.Slice, path []selector) ([]string, error) {
	// A string slice is a substring, not a list of candidate queries.
	if types.Identical(x.Type().Underlying(), types.Typ[types.String]) {
		values, err := r.resolve(x.X)
		var results candidates
		results.err = err
		for _, value := range values {
			lo, hi := int64(0), int64(len(value))
			if x.Low != nil {
				if c, ok := x.Low.(*ssa.Const); ok {
					lo = c.Int64()
				} else {
					return nil, errors.New("dynamic substring offset")
				}
			}
			if x.High != nil {
				if c, ok := x.High.(*ssa.Const); ok {
					hi = c.Int64()
				} else {
					return nil, errors.New("dynamic substring offset")
				}
			}
			if lo >= 0 && lo <= hi && hi <= int64(len(value)) {
				results.add([]string{value[lo:hi]}, nil)
			}
		}
		return results.result()
	}
	var results candidates
	r.collect(x, path, &results)
	if x.Low != nil && len(path) > 0 {
		head := path[0]
		idx, iok := head.index.(*ssa.Const)
		low, lok := x.Low.(*ssa.Const)
		if iok && lok {
			head.index = ssa.NewConst(constant.MakeInt64(idx.Int64()+low.Int64()), types.Typ[types.Int])
		} else {
			head.index = nil
		}
		path = prepend(head, path[1:])
	}
	results.add(r.walk(x.X, path))
	return results.result()
}

// append is represented as two slices, the original and the new elements
// (including a synthetic variadic slice for append(xs, a, b)).
func (r resolver) appended(args []ssa.Value, path []selector) ([]string, error) {
	if len(path) == 0 || len(args) != 2 {
		return nil, errors.New("unsupported append")
	}
	base, extra := args[0], args[1]
	if c, ok := base.(*ssa.Const); ok && c.IsNil() {
		return r.walk(extra, path)
	}
	if idx, ok := path[0].index.(*ssa.Const); ok {
		if n, known := sliceLen(base); known {
			if idx.Int64() < n {
				return r.walk(base, path)
			}
			head := selector{index: ssa.NewConst(constant.MakeInt64(idx.Int64()-n), types.Typ[types.Int])}
			return r.walk(extra, prepend(head, path[1:]))
		}
	}
	var results candidates
	results.add(r.walk(base, path))
	results.add(r.walk(extra, prepend(selector{}, path[1:])))
	return results.result()
}

func sliceLen(v ssa.Value) (int64, bool) {
	switch x := v.(type) {
	case *ssa.MakeSlice:
		if c, ok := x.Len.(*ssa.Const); ok {
			return c.Int64(), true
		}
	case *ssa.Slice:
		if x.Low != nil {
			break
		}
		if h, ok := x.High.(*ssa.Const); ok {
			return h.Int64(), true
		}
		if p, ok := x.X.Type().Underlying().(*types.Pointer); ok && x.High == nil {
			if a, ok := p.Elem().Underlying().(*types.Array); ok {
				return a.Len(), true
			}
		}
	}
	return 0, false
}

// Prefer a definite assignment earlier in the same basic block to the
// union of all writes. Fall back to that union across calls or when an
// intervening write may alias the element being read.
func localWrite(read ssa.Instruction, addr ssa.Value) ssa.Value {
	instrs := read.Block().Instrs
	for i := slices.Index(instrs, read) - 1; i >= 0; i-- {
		switch x := instrs[i].(type) {
		case ssa.CallInstruction:
			return nil
		case *ssa.MapUpdate:
			if lookup, ok := read.(*ssa.Lookup); ok && x.Map == addr {
				if equal, known := compareIndex(lookup.Index, x.Key); !known {
					return nil
				} else if equal {
					return x.Value
				}
			}
		case *ssa.Store:
			if x.Addr == addr {
				return x.Val
			}
			switch a := addr.(type) {
			case *ssa.IndexAddr:
				if b, ok := x.Addr.(*ssa.IndexAddr); ok && a.X == b.X {
					if equal, known := compareIndex(a.Index, b.Index); !known {
						return nil
					} else if equal {
						return x.Val
					}
				}
			case *ssa.FieldAddr:
				if b, ok := x.Addr.(*ssa.FieldAddr); ok && a.X == b.X && a.Field == b.Field {
					return x.Val
				}
			}
		}
	}
	return nil
}

func compareIndex(a, b ssa.Value) (equal, known bool) {
	if a == b {
		return true, true
	}
	x, xok := a.(*ssa.Const)
	y, yok := b.(*ssa.Const)
	if !xok || !yok || x.Value == nil || y.Value == nil {
		return false, false
	}
	return x.Value.Kind() == y.Value.Kind() && constant.Compare(x.Value, token.EQL, y.Value), true
}
