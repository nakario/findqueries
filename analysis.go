package findqueries

import (
	"go/token"

	"github.com/pkg/errors"
	"golang.org/x/tools/go/analysis/passes/buildssa"
)

type Result struct {
	Name       string      `json:"name"`
	Queries    []queryInfo `json:"queries"`
	Calls      []call      `json:"calls"`
	unresolved []queryInfo
}

type queryInfo struct {
	Query   string `json:"query"`
	Caller  string `json:"caller"`
	Expr    string `json:"expr"`
	Pos     string `json:"pos"`
	sitePos token.Pos
	err     error
}

type call struct {
	Caller string `json:"caller"`
	Callee string `json:"callee"`
}

func analyzePackage(src *buildssa.SSA, er ExprResolver, queriers []querierInfo, builders []builderInfo) (*Result, error) {
	if src == nil || src.Pkg == nil {
		return nil, errors.New("nil package found")
	}
	queries, unresolved, calls, err := findQueries(src, queriers, builders, er)
	if err != nil {
		return nil, errors.WithMessage(err, "failed to analyze a package")
	}
	return &Result{
		Name:       src.Pkg.Pkg.Name(),
		Queries:    queries,
		unresolved: unresolved,
		Calls:      calls,
	}, nil
}
