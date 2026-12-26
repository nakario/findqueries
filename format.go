package findqueries

import (
	"errors"
	"fmt"
	"go/constant"
	"go/types"
	"regexp"
	"strings"

	"golang.org/x/tools/go/ssa"
)

// Exclude width, precision and argument indexing. They can cause even a
// short format string to expand to a very large result.
var simpleFormat = regexp.MustCompile(`^([^%]|%[%svqtdxXf])*$`)

var errDynamicFormat = errors.New("unsupported or dynamic fmt argument")

func (r resolver) format(call *ssa.Call) ([]string, error) {
	args := call.Call.Args
	sprintf := len(args) == 2
	formats := []string{""}
	var results candidates
	if sprintf {
		formats, results.err = r.resolve(args[0])
	}
	values, err := literalSlice(args[len(args)-1])
	if err != nil {
		return nil, err
	}

	choices := make([][]any, len(values))
	count := 1
	for i, value := range values {
		choices[i], err = r.formatArg(value)
		if err != nil {
			results.err = err
		}
		count *= len(choices[i])
		if err := r.limit(count); err != nil {
			return nil, err
		}
	}
	if err := r.limit(count * len(formats)); err != nil {
		return nil, err
	}

	params := make([]any, len(values))
	for _, format := range formats {
		if !simpleFormat.MatchString(format) {
			results.err = errDynamicFormat
			continue
		}
		for n := 0; n < count; n++ {
			// Select one combination of the statically known arguments.
			k, size := n, 0
			for i, options := range choices {
				params[i], k = options[k%len(options)], k/len(options)
				if s, ok := params[i].(string); ok {
					size += len(s)
				}
			}
			if size > maxQueryLen {
				return nil, errors.New("format arguments too long")
			}
			var query string
			if sprintf {
				query = fmt.Sprintf(format, params...)
				if strings.Contains(query, "%!") { // fmt's diagnostic for incorrect arguments
					results.err = errDynamicFormat
					continue
				}
			} else {
				query = fmt.Sprint(params...)
			}
			if err := r.reserve(len(query)); err != nil {
				return results.strings, err
			}
			results.add([]string{query}, nil)
		}
	}
	return results.result()
}

// Go SSA packs variadic arguments into a fresh array. Only use a full
// slice whose backing array has one store per index and no other aliases.
func literalSlice(v ssa.Value) ([]ssa.Value, error) {
	if c, ok := v.(*ssa.Const); ok && c.IsNil() {
		return nil, nil
	}
	s, ok := v.(*ssa.Slice)
	if !ok || s.Low != nil || s.High != nil || len(*s.Referrers()) != 1 {
		return nil, errDynamicFormat
	}
	array, ok := s.X.(*ssa.Alloc)
	if !ok {
		return nil, errDynamicFormat
	}
	typ, ok := array.Type().(*types.Pointer).Elem().Underlying().(*types.Array)
	if !ok || int64(len(*array.Referrers())-1) != typ.Len() {
		return nil, errDynamicFormat
	}
	var values []ssa.Value
	for _, instr := range s.Block().Instrs {
		if instr == s {
			break
		}
		store, ok := instr.(*ssa.Store)
		if !ok {
			continue
		}
		addr, ok := store.Addr.(*ssa.IndexAddr)
		if !ok || addr.X != array {
			continue
		}
		index, ok := addr.Index.(*ssa.Const)
		if !ok || index.Int64() != int64(len(values)) || len(*addr.Referrers()) != 1 {
			return nil, errDynamicFormat
		}
		values = append(values, store.Val)
	}
	if int64(len(values)) != typ.Len() {
		return nil, errDynamicFormat
	}
	return values, nil
}

func (r resolver) formatArg(v ssa.Value) ([]any, error) {
	arg, ok := v.(*ssa.MakeInterface)
	if !ok {
		return nil, errDynamicFormat
	}
	basic, ok := arg.X.Type().(*types.Basic)
	if !ok { // Named types may implement String or Format.
		return nil, errDynamicFormat
	}
	if basic.Kind() == types.String {
		ss, err := r.resolve(arg.X)
		values := make([]any, len(ss))
		for i, s := range ss {
			values[i] = s
		}
		return values, err
	}
	if c, ok := arg.X.(*ssa.Const); ok {
		switch {
		case basic.Info()&types.IsUnsigned != 0:
			return []any{c.Uint64()}, nil
		case basic.Info()&types.IsInteger != 0:
			return []any{c.Int64()}, nil
		case basic.Kind() == types.Bool:
			return []any{constant.BoolVal(c.Value)}, nil
		case basic.Kind() == types.Float32:
			return []any{float32(c.Float64())}, nil
		case basic.Kind() == types.Float64:
			return []any{c.Float64()}, nil
		}
	}
	return nil, errDynamicFormat
}

func (r resolver) join(args []ssa.Value) ([]string, error) {
	values, err := literalSlice(args[0])
	if err != nil {
		return nil, err
	}
	seps, err := r.resolve(args[1])
	results := candidates{err: err}
	for _, sep := range seps {
		parts := []string{""}
		var unresolved error
		for i, v := range values {
			if i > 0 {
				parts, unresolved = r.product(parts, []string{sep}, unresolved)
			}
			items, e := r.resolve(v)
			parts, unresolved = r.product(parts, items, errors.Join(unresolved, e))
			if len(parts) == 0 {
				break
			}
		}
		results.add(parts, unresolved)
	}
	return results.result()
}

// Follow a local strings.Builder or bytes.Buffer while its operations
// form a single straight-line sequence. Stop at the requested String
// call, so writes after that point cannot affect the result.
func (r resolver) writtenStrings(read *ssa.Call) ([]string, error) {
	unknown := errors.New("cannot determine buffer contents")
	if len(read.Call.Args) != 1 {
		return nil, unknown
	}
	buf, ok := read.Call.Args[0].(*ssa.Alloc)
	if !ok || buf.Block() != read.Block() {
		return nil, unknown
	}
	uses := make(map[ssa.Instruction]bool)
	for _, use := range *buf.Referrers() {
		uses[use] = true
	}
	values := []string{""}
	var err error
	for _, instr := range read.Block().Instrs {
		if instr == read {
			return values, err
		}
		if !uses[instr] {
			continue
		}
		call, ok := instr.(*ssa.Call)
		if !ok || call.Call.StaticCallee() == nil {
			return nil, unknown
		}
		name, args := declaredCall(call.Call.StaticCallee(), &call.Call)
		switch name {
		case "(*strings.Builder).WriteString", "(*bytes.Buffer).WriteString":
			part, e := r.resolve(args[0])
			values, err = r.product(values, part, errors.Join(err, e))
		case "(*strings.Builder).Reset", "(*bytes.Buffer).Reset":
			values, err = []string{""}, nil
		case "(*strings.Builder).Grow", "(*bytes.Buffer).Grow", "(*strings.Builder).String", "(*bytes.Buffer).String":
			// These leave the content unchanged.
		default:
			return nil, unknown
		}
	}
	return nil, unknown
}
