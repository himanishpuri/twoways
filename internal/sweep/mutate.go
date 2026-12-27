package sweep

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/himanishpuri/twoways/internal/lang"
	"github.com/himanishpuri/twoways/internal/scenario"
	"github.com/himanishpuri/twoways/internal/world"
)

// candidate is one possible edit of the workflow source.
type candidate struct {
	kind, title string
	apply       func(*ast.File)
	suffix      string // appended after formatting, for helpers a change needs
}

// reversedHelper is added when a loop is reversed and the file has no
// helper of that name yet.
const reversedHelper = `
func reversed(xs list) list {
	out := list{}
	for i := len(xs) - 1; i >= 0; i-- {
		out = append(out, xs[i])
	}
	return out
}
`

// Mutate generates edits from a scenario's original workflow, one small
// change per edit, and drops the candidates that do not compile, crash or
// break the rules.
func Mutate(s *scenario.Scenario) ([]scenario.Edit, Dropped, error) {
	cands, err := mutations(s.Source)
	if err != nil {
		return nil, Dropped{}, err
	}
	base, err := renderMutation(s.Source, candidate{})
	if err != nil {
		return nil, Dropped{}, err
	}
	seen := map[string]bool{string(base): true}
	var d Dropped
	var edits []scenario.Edit
	kept := map[string]int{}
	for _, c := range cands {
		src, err := renderMutation(s.Source, c)
		if err != nil {
			return nil, d, err
		}
		if seen[string(src)] {
			d.Duplicate++
			continue
		}
		seen[string(src)] = true
		name := fmt.Sprintf("%s-%d", c.kind, kept[c.kind]+1)
		p, err := lang.Compile(filepath.Join(s.Dir, "edits", name+".flow"), src, "workflow")
		if err != nil {
			d.Compile++
			continue
		}
		log, res, err := s.Fresh(p)
		if err != nil {
			d.Crash++
			continue
		}
		msg, err := s.Judge(world.Effects(log), res)
		if err != nil || msg != "" {
			d.Rules++
			continue
		}
		kept[c.kind]++
		edits = append(edits, scenario.Edit{Name: name, Title: c.title, Kind: c.kind, Source: src, Program: p})
	}
	return edits, d, nil
}

func mutations(src []byte) ([]candidate, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "workflow.flow", src, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	wf := workflowDecl(f)
	if wf == nil {
		return nil, fmt.Errorf("the workflow has no func workflow")
	}
	var out []candidate
	out = append(out, moveCandidates(fset, wf)...)
	out = append(out, deleteCandidates(fset, wf)...)
	out = append(out, insertCandidates(fset, wf)...)
	out = append(out, intCandidates(fset, wf)...)
	out = append(out, loopCandidates(fset, f, wf)...)
	out = append(out, renameCandidates(fset, wf)...)
	return out, nil
}

// renderMutation parses the source again, applies the change and formats the
// result. Parsing per candidate keeps every change independent of the nodes
// that generated the titles.
func renderMutation(src []byte, c candidate) ([]byte, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "workflow.flow", src, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	if workflowDecl(f) == nil {
		return nil, fmt.Errorf("the workflow has no func workflow")
	}
	if c.apply != nil {
		c.apply(f)
	}
	var b bytes.Buffer
	if err := format.Node(&b, fset, f); err != nil {
		return nil, err
	}
	b.WriteString(c.suffix)
	return b.Bytes(), nil
}

func workflowDecl(f *ast.File) *ast.FuncDecl {
	for _, d := range f.Decls {
		if d, ok := d.(*ast.FuncDecl); ok && d.Name.Name == "workflow" {
			return d
		}
	}
	return nil
}

// astBlocks returns every block inside the function in source order.
func astBlocks(wf *ast.FuncDecl) []*ast.BlockStmt {
	var out []*ast.BlockStmt
	ast.Inspect(wf, func(n ast.Node) bool {
		if b, ok := n.(*ast.BlockStmt); ok {
			out = append(out, b)
		}
		return true
	})
	return out
}

func srcLine(fset *token.FileSet, n ast.Node) int {
	return fset.Position(n.Pos()).Line
}

// oneLineText renders a node on a single line for an edit title.
func oneLineText(fset *token.FileSet, n ast.Node) string {
	var b bytes.Buffer
	format.Node(&b, fset, n)
	return strings.Join(strings.Fields(b.String()), " ")
}

// movePlace describes where a statement moved from index i to index j ends
// up: before the statement that now follows it, or at the end of the block.
func movePlace(fset *token.FileSet, list []ast.Stmt, i, j int) string {
	if j == len(list)-1 {
		return "to the end of the block"
	}
	k := j
	if j > i {
		k++
	}
	return "before line " + strconv.Itoa(srcLine(fset, list[k]))
}

func moveCandidates(fset *token.FileSet, wf *ast.FuncDecl) []candidate {
	var out []candidate
	for bi, b := range astBlocks(wf) {
		n := len(b.List)
		for i, st := range b.List {
			for j := range n {
				if j == i {
					continue
				}
				title := fmt.Sprintf("Move line %d (%s) %s", srcLine(fset, st), oneLineText(fset, st), movePlace(fset, b.List, i, j))
				out = append(out, candidate{kind: "move", title: title, apply: func(f *ast.File) {
					blk := astBlocks(workflowDecl(f))[bi]
					st := blk.List[i]
					rest := make([]ast.Stmt, 0, len(blk.List)-1)
					rest = append(rest, blk.List[:i]...)
					rest = append(rest, blk.List[i+1:]...)
					next := make([]ast.Stmt, 0, len(blk.List))
					next = append(next, rest[:j]...)
					next = append(next, st)
					next = append(next, rest[j:]...)
					blk.List = next
				}})
			}
		}
	}
	return out
}

func deleteCandidates(fset *token.FileSet, wf *ast.FuncDecl) []candidate {
	var out []candidate
	for bi, b := range astBlocks(wf) {
		for i, st := range b.List {
			title := fmt.Sprintf("Delete line %d (%s)", srcLine(fset, st), oneLineText(fset, st))
			out = append(out, candidate{kind: "delete", title: title, apply: func(f *ast.File) {
				blk := astBlocks(workflowDecl(f))[bi]
				next := make([]ast.Stmt, 0, len(blk.List)-1)
				next = append(next, blk.List[:i]...)
				next = append(next, blk.List[i+1:]...)
				blk.List = next
			}})
		}
	}
	return out
}

func auditStep() ast.Stmt {
	return &ast.ExprStmt{X: &ast.CallExpr{
		Fun:  ast.NewIdent("step"),
		Args: []ast.Expr{&ast.BasicLit{Kind: token.STRING, Value: `"audit.note"`}},
	}}
}

func insertCandidates(fset *token.FileSet, wf *ast.FuncDecl) []candidate {
	var out []candidate
	for bi, b := range astBlocks(wf) {
		for j := range len(b.List) + 1 {
			where := "at the end of the block"
			if j < len(b.List) {
				where = "before line " + strconv.Itoa(srcLine(fset, b.List[j]))
			}
			title := `Insert step("audit.note") ` + where
			out = append(out, candidate{kind: "insert-step", title: title, apply: func(f *ast.File) {
				blk := astBlocks(workflowDecl(f))[bi]
				next := make([]ast.Stmt, 0, len(blk.List)+1)
				next = append(next, blk.List[:j]...)
				next = append(next, auditStep())
				next = append(next, blk.List[j:]...)
				blk.List = next
			}})
		}
	}
	return out
}

// intLit returns n when it is an integer literal, with its value.
func intLit(n ast.Node) (*ast.BasicLit, int64, bool) {
	lit, ok := n.(*ast.BasicLit)
	if !ok || lit.Kind != token.INT {
		return nil, 0, false
	}
	v, err := strconv.ParseInt(lit.Value, 0, 64)
	if err != nil {
		return nil, 0, false
	}
	return lit, v, true
}

func intCandidates(fset *token.FileSet, wf *ast.FuncDecl) []candidate {
	var out []candidate
	idx := 0
	ast.Inspect(wf, func(n ast.Node) bool {
		lit, v, ok := intLit(n)
		if !ok {
			return true
		}
		i := idx
		idx++
		next := strconv.FormatInt(v+1, 10)
		title := fmt.Sprintf("Change %s to %s on line %d", lit.Value, next, srcLine(fset, n))
		out = append(out, candidate{kind: "tweak-int", title: title, apply: func(f *ast.File) {
			k := 0
			ast.Inspect(workflowDecl(f), func(n ast.Node) bool {
				if lit, _, ok := intLit(n); ok {
					if k == i {
						lit.Value = next
					}
					k++
				}
				return true
			})
		}})
		return true
	})
	return out
}

func loopCandidates(fset *token.FileSet, f *ast.File, wf *ast.FuncDecl) []candidate {
	suffix := ""
	if !hasFunc(f, "reversed") {
		suffix = reversedHelper
	}
	var out []candidate
	idx := 0
	ast.Inspect(wf, func(n ast.Node) bool {
		rs, ok := n.(*ast.RangeStmt)
		if !ok {
			return true
		}
		i := idx
		idx++
		title := fmt.Sprintf("Loop over %s in reverse on line %d", oneLineText(fset, rs.X), srcLine(fset, rs))
		out = append(out, candidate{kind: "reverse-loop", title: title, suffix: suffix, apply: func(f *ast.File) {
			k := 0
			ast.Inspect(workflowDecl(f), func(n ast.Node) bool {
				if r, ok := n.(*ast.RangeStmt); ok {
					if k == i {
						r.X = &ast.CallExpr{Fun: ast.NewIdent("reversed"), Args: []ast.Expr{r.X}}
					}
					k++
				}
				return true
			})
		}})
		return true
	})
	return out
}

// hasFunc reports whether f declares func name.
func hasFunc(f *ast.File, name string) bool {
	for _, d := range f.Decls {
		if d, ok := d.(*ast.FuncDecl); ok && d.Name.Name == name {
			return true
		}
	}
	return false
}

func renameCandidates(fset *token.FileSet, wf *ast.FuncDecl) []candidate {
	var out []candidate
	for _, name := range localNames(wf) {
		old, new := name, name+"2"
		title := fmt.Sprintf("Rename %s to %s", old, new)
		out = append(out, candidate{kind: "rename-var", title: title, apply: func(f *ast.File) {
			wf := workflowDecl(f)
			renameIdents(wf.Type, old, new)
			renameIdents(wf.Body, old, new)
		}})
	}
	return out
}

// localNames lists the parameters and := variables of the workflow in source
// order.
func localNames(wf *ast.FuncDecl) []string {
	var names []string
	seen := map[string]bool{}
	add := func(n string) {
		if n != "" && n != "_" && !seen[n] {
			seen[n] = true
			names = append(names, n)
		}
	}
	for _, f := range wf.Type.Params.List {
		for _, n := range f.Names {
			add(n.Name)
		}
	}
	ast.Inspect(wf.Body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.AssignStmt:
			if x.Tok == token.DEFINE {
				for _, l := range x.Lhs {
					if id, ok := l.(*ast.Ident); ok {
						add(id.Name)
					}
				}
			}
		case *ast.RangeStmt:
			if x.Tok == token.DEFINE {
				if id, ok := x.Key.(*ast.Ident); ok {
					add(id.Name)
				}
				if id, ok := x.Value.(*ast.Ident); ok {
					add(id.Name)
				}
			}
		}
		return true
	})
	return names
}

// renameIdents renames the variable, leaving field and record key names
// alone.
func renameIdents(n ast.Node, old, new string) {
	ast.Inspect(n, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.SelectorExpr:
			renameIdents(x.X, old, new)
			return false
		case *ast.KeyValueExpr:
			renameIdents(x.Value, old, new)
			return false
		case *ast.Ident:
			if x.Name == old {
				x.Name = new
			}
		}
		return true
	})
}
