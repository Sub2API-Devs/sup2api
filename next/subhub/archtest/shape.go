package archtest

import (
	"fmt"
	"go/ast"
	"go/token"
)

// shapeViolations reports structs with too many fields and functions and closures nested too deeply.
func shapeViolations(fset *token.FileSet, af *ast.File) []string {
	var out []string
	report := func(n ast.Node, what string, got, limit int) {
		if got > limit {
			out = append(out, fmt.Sprintf("%d: %s: %d (must be <= %d)", fset.Position(n.Pos()).Line, what, got, limit))
		}
	}
	names := make(map[*ast.StructType]string)
	ast.Inspect(af, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.TypeSpec:
			if st, ok := x.Type.(*ast.StructType); ok {
				names[st] = x.Name.Name
			}
		case *ast.StructType:
			report(x, "fields of struct "+names[x], countFields(x), MaxStructFields)
		case *ast.FuncDecl:
			if x.Body != nil {
				report(x, "block nesting of "+x.Name.Name, blockNesting(x.Body, 0), MaxNesting)
			}
		case *ast.FuncLit:
			report(x, "block nesting of a closure", blockNesting(x.Body, 0), MaxNesting)
		}
		return true
	})
	return out
}

func countFields(st *ast.StructType) int {
	total := 0
	for _, f := range st.Fields.List {
		total += max(len(f.Names), 1)
	}
	return total
}

// blockNesting returns the deepest level of control blocks and closures in node, which itself is at level cur. An
// else-if counts as deep as its if, a case as deep as the body of its switch, a label not at all.
func blockNesting(node ast.Node, cur int) int {
	deepest := cur
	visit := func(level int, nodes ...ast.Node) {
		for _, n := range nodes {
			if n != nil {
				deepest = max(deepest, blockNesting(n, level))
			}
		}
	}
	statements := func(level int, list []ast.Stmt) {
		for _, s := range list {
			visit(level, s)
		}
	}
	switch s := node.(type) {
	case *ast.LabeledStmt:
		visit(cur, s.Stmt)
	case *ast.BlockStmt:
		statements(cur, s.List)
	case *ast.FuncLit:
		deepest = cur + 1
		statements(cur+1, s.Body.List)
	case *ast.IfStmt:
		deepest = cur + 1
		visit(cur, stmtOrNil(s.Init), s.Cond)
		statements(cur+1, s.Body.List)
		if _, elseIf := s.Else.(*ast.IfStmt); elseIf {
			visit(cur, s.Else)
		} else if s.Else != nil {
			visit(cur+1, s.Else)
		}
	case *ast.ForStmt:
		deepest = cur + 1
		visit(cur, stmtOrNil(s.Init), exprOrNil(s.Cond), stmtOrNil(s.Post))
		statements(cur+1, s.Body.List)
	case *ast.RangeStmt:
		deepest = cur + 1
		visit(cur, s.X)
		statements(cur+1, s.Body.List)
	case *ast.SwitchStmt:
		deepest = cur + 1
		visit(cur, stmtOrNil(s.Init), exprOrNil(s.Tag))
		statements(cur+1, s.Body.List)
	case *ast.TypeSwitchStmt:
		deepest = cur + 1
		visit(cur, stmtOrNil(s.Init), s.Assign)
		statements(cur+1, s.Body.List)
	case *ast.SelectStmt:
		deepest = cur + 1
		statements(cur+1, s.Body.List)
	case *ast.CaseClause:
		for _, e := range s.List {
			visit(cur, e)
		}
		statements(cur, s.Body)
	case *ast.CommClause:
		visit(cur, stmtOrNil(s.Comm))
		statements(cur, s.Body)
	default:
		// Only closures open blocks inside plain statements and expressions.
		ast.Inspect(node, func(n ast.Node) bool {
			if fl, ok := n.(*ast.FuncLit); ok {
				visit(cur, fl)
				return false
			}
			return true
		})
	}
	return deepest
}

// A nil statement or expression must become a nil ast.Node, not an interface around nil.
func stmtOrNil(s ast.Stmt) ast.Node {
	if s == nil {
		return nil
	}
	return s
}

func exprOrNil(e ast.Expr) ast.Node {
	if e == nil {
		return nil
	}
	return e
}
