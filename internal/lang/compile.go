package lang

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
)

type opcode uint8

const (
	opConst opcode = iota // push consts[A]
	opLoad                // push slots[A]
	opStore               // slots[A] = pop
	opPop
	opAdd
	opSub
	opMul
	opDiv
	opMod
	opEq
	opNe
	opLt
	opLe
	opGt
	opGe
	opNot
	opNeg
	opJump      // pc = A
	opJumpFalse // pop a bool; jump to A if false
	opJumpKeep  // for && and ||: if the bool on top equals B==1, jump to A and keep it, else pop it
	opBool      // the value on top must be a bool
	opField     // pop a record, push its field consts[A]
	opIndex     // pop index and list, push the element
	opRecord    // pop A key/value pairs, push a record
	opList      // pop A values, push a list
	opLen
	opAppend // pop A values and a list, push a new list
	opStr
	opRangeList // the value on top must be a list
	opCall      // call funcs[A] with B arguments
	opReturn
	opYield // pause at Sites[A]
)

type instr struct {
	op   opcode
	a, b int
}

type function struct {
	name                 string
	start, params, slots int
}

// Var is a variable in scope at a site, with the slot that holds it.
type Var struct {
	Name string
	Slot int
}

// Site is a place in the entry function where the program calls the outside
// world and can be paused.
type Site struct {
	Kind  Kind
	Label string
	Nth   int // position among sites with the same kind and label, from 0
	Same  int // number of sites with the same kind and label
	PC    int // where execution continues once the result is known
	NArgs int
	Scope []Var // variables in scope at the site, outermost first
}

// Program is a compiled workflow or check function.
type Program struct {
	Sites  []Site
	file   string
	code   []instr
	lines  []int
	consts []Value
	funcs  []function
	entry  int
	hash   string
}

// Hash identifies the compiled code. Renaming variables, moving code to
// other lines or editing comments does not change it.
func (p *Program) Hash() string { return p.hash }

var (
	typeNames    = map[string]bool{"int": true, "string": true, "bool": true, "list": true, "record": true, "any": true}
	builtinNames = map[string]bool{"len": true, "append": true, "str": true, "step": true, "wait": true, "true": true, "false": true, "nil": true}
)

type bailout struct{ err error }

type scope struct {
	parent *scope
	vars   []Var
}

type loop struct{ breaks, continues []int }

type compiler struct {
	fset   *token.FileSet
	p      *Program
	funcs  map[string]int
	entry  string
	inMain bool
	scope  *scope
	slots  int
	loops  []*loop
}

// Compile parses src and compiles the function named entry together with
// the helper functions it may call.
func Compile(filename string, src []byte, entry string) (p *Program, err error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, filename, src, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	c := &compiler{fset: fset, p: &Program{file: filename, entry: -1}, funcs: map[string]int{}, entry: entry}
	defer func() {
		if r := recover(); r != nil {
			b, ok := r.(bailout)
			if !ok {
				panic(r)
			}
			p, err = nil, b.err
		}
	}()
	var decls []*ast.FuncDecl
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.GenDecl:
			switch d.Tok {
			case token.IMPORT:
				c.fail(d, "imports are not supported")
			case token.TYPE:
				c.fail(d, "type declarations are not supported")
			default:
				c.fail(d, "package-level %s declarations are not supported", d.Tok)
			}
		case *ast.FuncDecl:
			c.declare(d)
			decls = append(decls, d)
		}
	}
	if c.p.entry < 0 {
		return nil, fmt.Errorf("%s: no func %s", filename, entry)
	}
	for i, d := range decls {
		c.function(i, d)
	}
	c.finish()
	return c.p, nil
}

func (c *compiler) fail(n ast.Node, format string, args ...any) {
	pos := c.fset.Position(n.Pos())
	panic(bailout{fmt.Errorf("%s:%d:%d: %s", pos.Filename, pos.Line, pos.Column, fmt.Sprintf(format, args...))})
}

func (c *compiler) checkType(e ast.Expr) {
	if id, ok := e.(*ast.Ident); !ok || !typeNames[id.Name] {
		c.fail(e, "types must be one of int, string, bool, list, record or any")
	}
}

func (c *compiler) declare(d *ast.FuncDecl) {
	name := d.Name.Name
	switch {
	case d.Recv != nil:
		c.fail(d, "methods are not supported")
	case d.Type.TypeParams != nil:
		c.fail(d, "generic functions are not supported")
	case d.Body == nil:
		c.fail(d, "func %s has no body", name)
	case typeNames[name] || builtinNames[name] || name == "_":
		c.fail(d.Name, "%s is a built-in name", name)
	}
	if _, dup := c.funcs[name]; dup {
		c.fail(d.Name, "func %s is declared twice", name)
	}
	params := 0
	for _, f := range d.Type.Params.List {
		c.checkType(f.Type)
		if len(f.Names) == 0 {
			c.fail(f, "parameters need names")
		}
		params += len(f.Names)
	}
	if r := d.Type.Results; r != nil {
		if r.NumFields() > 1 {
			c.fail(r, "functions return at most one value")
		}
		for _, f := range r.List {
			if len(f.Names) > 0 {
				c.fail(f, "named results are not supported")
			}
			c.checkType(f.Type)
		}
	}
	c.funcs[name] = len(c.p.funcs)
	if name == c.entry {
		c.p.entry = len(c.p.funcs)
	}
	c.p.funcs = append(c.p.funcs, function{name: name, params: params})
}

func (c *compiler) function(i int, d *ast.FuncDecl) {
	c.inMain = i == c.p.entry
	c.scope = &scope{}
	c.slots = 0
	c.loops = nil
	c.p.funcs[i].start = len(c.p.code)
	for _, f := range d.Type.Params.List {
		for _, n := range f.Names {
			c.declareVar(n, n.Name)
		}
	}
	c.stmts(d.Body.List)
	c.emit(d.Body.Rbrace, opConst, c.constant(nil), 0)
	c.emit(d.Body.Rbrace, opReturn, 0, 0)
	c.p.funcs[i].slots = c.slots
}

func (c *compiler) finish() {
	type key struct {
		k Kind
		l string
	}
	count := map[key]int{}
	for i, s := range c.p.Sites {
		k := key{s.Kind, s.Label}
		c.p.Sites[i].Nth = count[k]
		count[k]++
	}
	for i, s := range c.p.Sites {
		c.p.Sites[i].Same = count[key{s.Kind, s.Label}]
	}
	h := sha256.New()
	fmt.Fprintf(h, "entry %d\n", c.p.entry)
	for _, f := range c.p.funcs {
		fmt.Fprintf(h, "func %d %d %d\n", f.start, f.params, f.slots)
	}
	for _, k := range c.p.consts {
		fmt.Fprintf(h, "const %s\n", Encode(k))
	}
	for _, in := range c.p.code {
		fmt.Fprintf(h, "%d %d %d\n", in.op, in.a, in.b)
	}
	for _, s := range c.p.Sites {
		fmt.Fprintf(h, "site %s %q %d %d %d %d", s.Kind, s.Label, s.Nth, s.Same, s.PC, s.NArgs)
		for _, v := range s.Scope {
			fmt.Fprintf(h, " %d", v.Slot)
		}
		fmt.Fprintln(h)
	}
	c.p.hash = hex.EncodeToString(h.Sum(nil))
}

func (c *compiler) emit(pos token.Pos, op opcode, a, b int) int {
	c.p.code = append(c.p.code, instr{op, a, b})
	c.p.lines = append(c.p.lines, c.fset.Position(pos).Line)
	return len(c.p.code) - 1
}

func (c *compiler) patch(at []int, target int) {
	for _, i := range at {
		c.p.code[i].a = target
	}
}

func (c *compiler) constant(v Value) int {
	k := string(Encode(v))
	for i, x := range c.p.consts {
		if string(Encode(x)) == k {
			return i
		}
	}
	c.p.consts = append(c.p.consts, v)
	return len(c.p.consts) - 1
}

func (c *compiler) push() { c.scope = &scope{parent: c.scope} }
func (c *compiler) pop()  { c.scope = c.scope.parent }

func (c *compiler) lookup(name string) (int, bool) {
	for s := c.scope; s != nil; s = s.parent {
		for _, v := range s.vars {
			if v.Name == name {
				return v.Slot, true
			}
		}
	}
	return 0, false
}

func (c *compiler) declareVar(n ast.Node, name string) int {
	switch {
	case name == "_":
		c.fail(n, "cannot declare _")
	case typeNames[name] || builtinNames[name]:
		c.fail(n, "%s is a built-in name and cannot be declared", name)
	}
	if _, ok := c.funcs[name]; ok {
		c.fail(n, "%s is already declared as a function", name)
	}
	if _, ok := c.lookup(name); ok {
		c.fail(n, "%s is already declared; shadowing is not allowed", name)
	}
	return c.declareHidden(name)
}

func (c *compiler) declareHidden(name string) int {
	slot := c.slots
	c.slots++
	c.scope.vars = append(c.scope.vars, Var{name, slot})
	return slot
}

func (c *compiler) visible() []Var {
	var chain []*scope
	for s := c.scope; s != nil; s = s.parent {
		chain = append(chain, s)
	}
	var out []Var
	for i := len(chain) - 1; i >= 0; i-- {
		out = append(out, chain[i].vars...)
	}
	return out
}

func (c *compiler) variable(id *ast.Ident) int {
	if slot, ok := c.lookup(id.Name); ok {
		return slot
	}
	if _, ok := c.funcs[id.Name]; ok {
		c.fail(id, "%s is a function, not a variable", id.Name)
	}
	c.fail(id, "undefined: %s", id.Name)
	return 0
}

func (c *compiler) stmts(list []ast.Stmt) {
	for _, s := range list {
		c.stmt(s)
	}
}

func (c *compiler) stmt(s ast.Stmt) {
	switch s := s.(type) {
	case *ast.AssignStmt, *ast.IncDecStmt:
		c.simple(s)
	case *ast.ExprStmt:
		call, ok := s.X.(*ast.CallExpr)
		if !ok {
			c.fail(s, "this value is not used")
		}
		if !c.yield(call) {
			c.expr(call)
		}
		c.emit(s.Pos(), opPop, 0, 0)
	case *ast.BlockStmt:
		c.push()
		c.stmts(s.List)
		c.pop()
	case *ast.IfStmt:
		c.ifStmt(s)
	case *ast.ForStmt:
		c.forStmt(s)
	case *ast.RangeStmt:
		c.rangeStmt(s)
	case *ast.BranchStmt:
		if s.Label != nil {
			c.fail(s, "labels are not supported")
		}
		if len(c.loops) == 0 {
			c.fail(s, "%s is not inside a loop", s.Tok)
		}
		l := c.loops[len(c.loops)-1]
		j := c.emit(s.Pos(), opJump, 0, 0)
		switch s.Tok {
		case token.BREAK:
			l.breaks = append(l.breaks, j)
		case token.CONTINUE:
			l.continues = append(l.continues, j)
		default:
			c.fail(s, "%s is not supported", s.Tok)
		}
	case *ast.ReturnStmt:
		switch len(s.Results) {
		case 0:
			c.emit(s.Pos(), opConst, c.constant(nil), 0)
		case 1:
			c.expr(s.Results[0])
		default:
			c.fail(s, "return at most one value")
		}
		c.emit(s.Pos(), opReturn, 0, 0)
	case *ast.DeclStmt:
		c.fail(s, "use := instead of declarations")
	case *ast.GoStmt:
		c.fail(s, "goroutines are not supported")
	case *ast.DeferStmt:
		c.fail(s, "defer is not supported")
	case *ast.SwitchStmt, *ast.TypeSwitchStmt:
		c.fail(s, "switch is not supported; use if and else")
	case *ast.SelectStmt, *ast.SendStmt:
		c.fail(s, "channels are not supported")
	case *ast.LabeledStmt:
		c.fail(s, "labels are not supported")
	case *ast.EmptyStmt:
	default:
		c.fail(s, "this statement is not supported")
	}
}

// simple compiles an assignment or increment.
func (c *compiler) simple(s ast.Stmt) {
	switch s := s.(type) {
	case *ast.IncDecStmt:
		id, ok := s.X.(*ast.Ident)
		if !ok {
			c.fail(s.X, "only plain variables can be changed; values never change in place")
		}
		slot := c.variable(id)
		c.emit(s.Pos(), opLoad, slot, 0)
		c.emit(s.Pos(), opConst, c.constant(int64(1)), 0)
		if s.Tok == token.INC {
			c.emit(s.Pos(), opAdd, 0, 0)
		} else {
			c.emit(s.Pos(), opSub, 0, 0)
		}
		c.emit(s.Pos(), opStore, slot, 0)
	case *ast.AssignStmt:
		if len(s.Lhs) != 1 || len(s.Rhs) != 1 {
			c.fail(s, "assign one value at a time")
		}
		id, ok := s.Lhs[0].(*ast.Ident)
		if !ok {
			c.fail(s.Lhs[0], "only plain variables can be assigned; values never change in place")
		}
		rhs := s.Rhs[0]
		switch s.Tok {
		case token.DEFINE:
			c.value(rhs)
			c.emit(s.Pos(), opStore, c.declareVar(id, id.Name), 0)
		case token.ASSIGN:
			slot := c.variable(id)
			c.value(rhs)
			c.emit(s.Pos(), opStore, slot, 0)
		case token.ADD_ASSIGN, token.SUB_ASSIGN:
			slot := c.variable(id)
			c.emit(s.Pos(), opLoad, slot, 0)
			c.expr(rhs)
			if s.Tok == token.ADD_ASSIGN {
				c.emit(s.Pos(), opAdd, 0, 0)
			} else {
				c.emit(s.Pos(), opSub, 0, 0)
			}
			c.emit(s.Pos(), opStore, slot, 0)
		default:
			c.fail(s, "operator %s is not supported", s.Tok)
		}
	default:
		c.fail(s, "only assignments are allowed here")
	}
}

func (c *compiler) value(e ast.Expr) {
	if call, ok := e.(*ast.CallExpr); !ok || !c.yield(call) {
		c.expr(e)
	}
}

// yield compiles a step or wait call and reports whether call was one.
func (c *compiler) yield(call *ast.CallExpr) bool {
	id, ok := call.Fun.(*ast.Ident)
	if !ok || (id.Name != "step" && id.Name != "wait") {
		return false
	}
	kind := Kind(id.Name)
	if !c.inMain {
		c.fail(call, "%s can only be used in func %s", kind, c.entry)
	}
	if call.Ellipsis.IsValid() {
		c.fail(call, "... is not supported")
	}
	if len(call.Args) == 0 {
		c.fail(call, "%s needs a label, like %s(\"payments.charge\")", kind, kind)
	}
	lit, ok := call.Args[0].(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		c.fail(call.Args[0], "the first argument of %s must be a string literal", kind)
	}
	label, _ := strconv.Unquote(lit.Value)
	if label == "" {
		c.fail(lit, "the label of %s cannot be empty", kind)
	}
	for _, a := range call.Args[1:] {
		c.expr(a)
	}
	site := Site{Kind: kind, Label: label, NArgs: len(call.Args) - 1, Scope: c.visible()}
	c.emit(call.Pos(), opYield, len(c.p.Sites), 0)
	site.PC = len(c.p.code)
	c.p.Sites = append(c.p.Sites, site)
	return true
}

func (c *compiler) ifStmt(s *ast.IfStmt) {
	if s.Init != nil {
		c.fail(s.Init, "if with an init statement is not supported")
	}
	c.expr(s.Cond)
	skip := c.emit(s.Cond.Pos(), opJumpFalse, 0, 0)
	c.push()
	c.stmts(s.Body.List)
	c.pop()
	if s.Else == nil {
		c.patch([]int{skip}, len(c.p.code))
		return
	}
	end := c.emit(s.Else.Pos(), opJump, 0, 0)
	c.patch([]int{skip}, len(c.p.code))
	c.stmt(s.Else)
	c.patch([]int{end}, len(c.p.code))
}

func (c *compiler) forStmt(s *ast.ForStmt) {
	c.push()
	if s.Init != nil {
		c.simple(s.Init)
	}
	top := len(c.p.code)
	var exits []int
	if s.Cond != nil {
		c.expr(s.Cond)
		exits = append(exits, c.emit(s.Cond.Pos(), opJumpFalse, 0, 0))
	}
	l := c.body(s.Body)
	cont := len(c.p.code)
	if s.Post != nil {
		c.simple(s.Post)
	}
	c.emit(s.Pos(), opJump, top, 0)
	c.patch(append(exits, l.breaks...), len(c.p.code))
	c.patch(l.continues, cont)
	c.pop()
}

func (c *compiler) body(b *ast.BlockStmt) *loop {
	l := &loop{}
	c.loops = append(c.loops, l)
	c.push()
	c.stmts(b.List)
	c.pop()
	c.loops = c.loops[:len(c.loops)-1]
	return l
}

func (c *compiler) rangeStmt(s *ast.RangeStmt) {
	if s.Tok == token.ASSIGN {
		c.fail(s, "use := in range loops")
	}
	depth := len(c.loops)
	pos := s.Pos()
	c.push()
	c.expr(s.X)
	c.emit(s.X.Pos(), opRangeList, 0, 0)
	list := c.declareHidden(fmt.Sprintf(".list%d", depth))
	c.emit(pos, opStore, list, 0)
	index := c.declareHidden(fmt.Sprintf(".index%d", depth))
	c.emit(pos, opConst, c.constant(int64(0)), 0)
	c.emit(pos, opStore, index, 0)
	top := len(c.p.code)
	c.emit(pos, opLoad, index, 0)
	c.emit(pos, opLoad, list, 0)
	c.emit(pos, opLen, 0, 0)
	c.emit(pos, opLt, 0, 0)
	exit := c.emit(pos, opJumpFalse, 0, 0)
	if id := c.rangeVar(s.Key); id != nil {
		c.emit(pos, opLoad, index, 0)
		c.emit(pos, opStore, c.declareVar(id, id.Name), 0)
	}
	if id := c.rangeVar(s.Value); id != nil {
		c.emit(pos, opLoad, list, 0)
		c.emit(pos, opLoad, index, 0)
		c.emit(pos, opIndex, 0, 0)
		c.emit(pos, opStore, c.declareVar(id, id.Name), 0)
	}
	l := c.body(s.Body)
	cont := len(c.p.code)
	c.emit(pos, opLoad, index, 0)
	c.emit(pos, opConst, c.constant(int64(1)), 0)
	c.emit(pos, opAdd, 0, 0)
	c.emit(pos, opStore, index, 0)
	c.emit(pos, opJump, top, 0)
	c.patch(append(l.breaks, exit), len(c.p.code))
	c.patch(l.continues, cont)
	c.pop()
}

func (c *compiler) rangeVar(e ast.Expr) *ast.Ident {
	if e == nil {
		return nil
	}
	id, ok := e.(*ast.Ident)
	if !ok {
		c.fail(e, "range variables must be plain names")
	}
	if id.Name == "_" {
		return nil
	}
	return id
}

var binaryOps = map[token.Token]opcode{
	token.ADD: opAdd, token.SUB: opSub, token.MUL: opMul, token.QUO: opDiv, token.REM: opMod,
	token.EQL: opEq, token.NEQ: opNe, token.LSS: opLt, token.LEQ: opLe, token.GTR: opGt, token.GEQ: opGe,
}

func (c *compiler) expr(e ast.Expr) {
	switch e := e.(type) {
	case *ast.BasicLit:
		switch e.Kind {
		case token.INT:
			n, err := strconv.ParseInt(e.Value, 0, 64)
			if err != nil {
				c.fail(e, "integer %s is too large", e.Value)
			}
			c.emit(e.Pos(), opConst, c.constant(n), 0)
		case token.STRING:
			s, err := strconv.Unquote(e.Value)
			if err != nil {
				c.fail(e, "bad string literal")
			}
			c.emit(e.Pos(), opConst, c.constant(s), 0)
		case token.FLOAT, token.IMAG:
			c.fail(e, "only whole numbers are supported")
		default:
			c.fail(e, "%s literals are not supported", e.Kind)
		}
	case *ast.Ident:
		switch e.Name {
		case "true":
			c.emit(e.Pos(), opConst, c.constant(true), 0)
		case "false":
			c.emit(e.Pos(), opConst, c.constant(false), 0)
		case "nil":
			c.emit(e.Pos(), opConst, c.constant(nil), 0)
		default:
			c.emit(e.Pos(), opLoad, c.variable(e), 0)
		}
	case *ast.ParenExpr:
		c.expr(e.X)
	case *ast.BinaryExpr:
		switch e.Op {
		case token.LAND, token.LOR:
			c.expr(e.X)
			b := 0
			if e.Op == token.LOR {
				b = 1
			}
			j := c.emit(e.OpPos, opJumpKeep, 0, b)
			c.expr(e.Y)
			c.emit(e.OpPos, opBool, 0, 0)
			c.patch([]int{j}, len(c.p.code))
			return
		}
		op, ok := binaryOps[e.Op]
		if !ok {
			c.fail(e, "operator %s is not supported", e.Op)
		}
		c.expr(e.X)
		c.expr(e.Y)
		c.emit(e.OpPos, op, 0, 0)
	case *ast.UnaryExpr:
		c.expr(e.X)
		switch e.Op {
		case token.NOT:
			c.emit(e.Pos(), opNot, 0, 0)
		case token.SUB:
			c.emit(e.Pos(), opNeg, 0, 0)
		case token.AND:
			c.fail(e, "pointers are not supported")
		default:
			c.fail(e, "operator %s is not supported", e.Op)
		}
	case *ast.SelectorExpr:
		c.expr(e.X)
		c.emit(e.Sel.Pos(), opField, c.constant(e.Sel.Name), 0)
	case *ast.IndexExpr:
		c.expr(e.X)
		c.expr(e.Index)
		c.emit(e.Lbrack, opIndex, 0, 0)
	case *ast.CompositeLit:
		c.composite(e)
	case *ast.CallExpr:
		c.call(e)
	case *ast.FuncLit:
		c.fail(e, "closures are not supported")
	case *ast.SliceExpr:
		c.fail(e, "slice expressions are not supported")
	case *ast.StarExpr:
		c.fail(e, "pointers are not supported")
	case *ast.TypeAssertExpr:
		c.fail(e, "type assertions are not supported")
	case *ast.MapType:
		c.fail(e, "maps are not supported; use record")
	default:
		c.fail(e, "this expression is not supported")
	}
}

func (c *compiler) composite(e *ast.CompositeLit) {
	t, ok := e.Type.(*ast.Ident)
	if !ok || (t.Name != "record" && t.Name != "list") {
		if _, isMap := e.Type.(*ast.MapType); isMap {
			c.fail(e, "maps are not supported; use record")
		}
		c.fail(e, "only record{...} and list{...} literals are supported")
	}
	if t.Name == "list" {
		for _, el := range e.Elts {
			if _, ok := el.(*ast.KeyValueExpr); ok {
				c.fail(el, "list elements have no keys")
			}
			c.expr(el)
		}
		c.emit(e.Pos(), opList, len(e.Elts), 0)
		return
	}
	seen := map[string]bool{}
	for _, el := range e.Elts {
		kv, ok := el.(*ast.KeyValueExpr)
		if !ok {
			c.fail(el, `record fields need a key, like record{"name": value}`)
		}
		lit, ok := kv.Key.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			c.fail(kv.Key, "record keys must be string literals")
		}
		k, _ := strconv.Unquote(lit.Value)
		if seen[k] {
			c.fail(kv.Key, "duplicate key %q", k)
		}
		seen[k] = true
		c.emit(lit.Pos(), opConst, c.constant(k), 0)
		c.expr(kv.Value)
	}
	c.emit(e.Pos(), opRecord, len(e.Elts), 0)
}

func (c *compiler) call(e *ast.CallExpr) {
	if e.Ellipsis.IsValid() {
		c.fail(e, "... is not supported")
	}
	id, ok := e.Fun.(*ast.Ident)
	if !ok {
		if _, isSel := e.Fun.(*ast.SelectorExpr); isSel {
			c.fail(e, "packages and methods are not available")
		}
		c.fail(e, "only named functions can be called")
	}
	name := id.Name
	nargs := func(n int) {
		if len(e.Args) != n {
			c.fail(e, "%s takes %d argument(s), got %d", name, n, len(e.Args))
		}
	}
	switch {
	case name == "step" || name == "wait":
		c.fail(e, "%s can only be a whole statement or the whole right side of an assignment", name)
	case name == "len" || name == "str":
		nargs(1)
		c.expr(e.Args[0])
		if name == "len" {
			c.emit(e.Pos(), opLen, 0, 0)
		} else {
			c.emit(e.Pos(), opStr, 0, 0)
		}
		return
	case name == "append":
		if len(e.Args) < 2 {
			c.fail(e, "append takes a list and at least one value")
		}
		for _, a := range e.Args {
			c.expr(a)
		}
		c.emit(e.Pos(), opAppend, len(e.Args)-1, 0)
		return
	case typeNames[name]:
		c.fail(e, "type conversions are not supported")
	}
	fi, ok := c.funcs[name]
	if !ok {
		c.variable(id) // reports "undefined" or a variable that is not a function
		c.fail(e, "%s is a variable, not a function", name)
	}
	nargs(c.p.funcs[fi].params)
	for _, a := range e.Args {
		c.expr(a)
	}
	c.emit(e.Pos(), opCall, fi, len(e.Args))
}
