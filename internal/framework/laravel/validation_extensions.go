package laravel

import (
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/Tusk-PHP/lsp/internal/php/ast"
	"github.com/Tusk-PHP/lsp/internal/php/lexer"
	phpparser "github.com/Tusk-PHP/lsp/internal/php/parser"
	"github.com/Tusk-PHP/lsp/internal/php/token"
)

const (
	validatorFacade           = `Illuminate\Support\Facades\Validator`
	validationFactory         = `Illuminate\Contracts\Validation\Factory`
	validationFactoryConcrete = `Illuminate\Validation\Factory`
)

// ValidationExtensions are the custom validation rules each indexed file
// registers with the validator: Validator::extend(), extendImplicit() and
// extendDependent(), and ->extend() on a receiver that is the validator:
// $validator, the container's 'validator' or validation Factory service
// (app(), resolve(), make(), ['validator']), validator(), or a parameter,
// local or property typed as the validation Factory. Each file's are
// replaced when it is indexed again and dropped when it is removed. A nil
// *ValidationExtensions has none.
type ValidationExtensions struct {
	grammarOf func(uri string) phpparser.GrammarRange
	mu        sync.Mutex
	files     map[string]fileExtensions
	unread    int
	truncated bool
	version   uint64
}

type fileExtensions struct {
	rules []Registration
	// possible are the names passed to ->extend() on a receiver the scan
	// can't place: they may be rules, so they are never reported unknown,
	// but they aren't offered either.
	possible []string
	// unread says the file registers rules the server can't name: extend()
	// with a computed name, Validator::resolver(), or a callback run when
	// the validator is resolved or extended in the container.
	unread bool
}

func (f fileExtensions) empty() bool {
	return len(f.rules) == 0 && len(f.possible) == 0 && !f.unread
}

func (f fileExtensions) equal(g fileExtensions) bool {
	return f.unread == g.unread && slices.Equal(f.rules, g.rules) && slices.Equal(f.possible, g.possible)
}

// extensionSnapshot is every file's extensions at one version.
type extensionSnapshot struct {
	version  uint64
	rules    []Registration
	possible []string
	// incomplete says some rules can't be known: a file registers rules
	// the server can't name, or the workspace walk stopped before reading
	// every file.
	incomplete bool
}

// NewValidationExtensions returns an empty set of extensions, reading each
// file in the grammars grammarOf gives for it.
func NewValidationExtensions(grammarOf func(uri string) phpparser.GrammarRange) *ValidationExtensions {
	return &ValidationExtensions{grammarOf: grammarOf, files: map[string]fileExtensions{}}
}

// IndexFile reads the rules a file registers; an empty source removes the
// file's.
func (e *ValidationExtensions) IndexFile(uri, source string) {
	if e == nil {
		return
	}
	var found fileExtensions
	if source != "" {
		found = validationExtensionsIn(uri, source, e.grammarOf(uri))
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	old, had := e.files[uri]
	if had && old.equal(found) || !had && found.empty() {
		return
	}
	if old.unread {
		e.unread--
	}
	if found.unread {
		e.unread++
	}
	if found.empty() {
		delete(e.files, uri)
	} else {
		e.files[uri] = found
	}
	e.version++
}

// SetTruncated records whether the workspace walk stopped at its file
// limit, leaving files whose registrations were never read.
func (e *ValidationExtensions) SetTruncated(truncated bool) {
	if e == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.truncated != truncated {
		e.truncated = truncated
		e.version++
	}
}

func (e *ValidationExtensions) currentVersion() uint64 {
	if e == nil {
		return 0
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.version
}

func (e *ValidationExtensions) snapshot() extensionSnapshot {
	if e == nil {
		return extensionSnapshot{}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	s := extensionSnapshot{version: e.version, incomplete: e.unread > 0 || e.truncated}
	for _, f := range e.files {
		s.rules = append(s.rules, f.rules...)
		s.possible = append(s.possible, f.possible...)
	}
	slices.SortFunc(s.rules, func(a, b Registration) int {
		if c := strings.Compare(a.URI, b.URI); c != 0 {
			return c
		}
		if a.Line != b.Line {
			return a.Line - b.Line
		}
		return a.Col - b.Col
	})
	slices.Sort(s.possible)
	s.possible = slices.Compact(s.possible)
	return s
}

func validationExtensionsIn(uri, src string, grammars phpparser.GrammarRange) fileExtensions {
	if !namesValidatorExtension(src, grammars.Newest()) {
		return fileExtensions{}
	}
	s := extensionScan{uri: uri, src: src, starts: lineStarts(src), names: fileNames{uses: map[string]string{}}}
	s.walk(grammars.Parse(src), validatorScope{vars: map[string]bool{}})
	return s.found
}

type extensionScan struct {
	uri, src string
	starts   []int
	names    fileNames
	found    fileExtensions
}

// validatorScope is what holds the validator where a call is: variables
// (`$factory`) and properties of $this (`validator`) typed as the
// validation Factory or assigned the validator.
type validatorScope struct {
	vars, props map[string]bool
}

func (s *extensionScan) walk(root ast.Node, scope validatorScope) {
	ast.Walk(root, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.Namespace:
			s.names.enter(s.src, n)
		case *ast.Use:
			s.names.use(s.src, n)
		case *ast.ClassDecl:
			if n.Args != nil {
				s.walk(n.Args, scope)
			}
			s.classMembers(n.Members)
			return false
		case *ast.TraitDecl:
			s.classMembers(n.Members)
			return false
		case *ast.EnumDecl:
			s.classMembers(n.Members)
			return false
		case *ast.FunctionDecl:
			if n.Body != nil {
				s.walk(n.Body, s.withParams(n.Params, validatorScope{}))
			}
			return false
		case *ast.Closure:
			inner := validatorScope{props: scope.props}
			for _, u := range n.Uses {
				if scope.vars[u.Var.Text(s.src)] {
					inner = inner.withVar(u.Var.Text(s.src))
				}
			}
			if n.Body != nil {
				s.walk(n.Body, s.withParams(n.Params, inner))
			}
			return false
		case *ast.ArrowFunction:
			if n.Body != nil {
				s.walk(n.Body, s.withParams(n.Params, validatorScope{vars: maps.Clone(scope.vars), props: scope.props}))
			}
			return false
		case *ast.Assign:
			if v, ok := n.Target.(*ast.Variable); ok && n.Op == token.Equals && s.isValidator(n.Value, scope) {
				scope.vars[v.Text(s.src)] = true
			}
		case *ast.StaticCall:
			s.staticCall(n)
		case *ast.MethodCall:
			s.methodCall(n, scope)
		}
		return true
	})
}

func (s validatorScope) withVar(name string) validatorScope {
	if s.vars == nil {
		s.vars = map[string]bool{}
	}
	s.vars[name] = true
	return s
}

func (s *extensionScan) classMembers(members []ast.Member) {
	props := map[string]bool{}
	for _, m := range members {
		switch m := m.(type) {
		case *ast.Property:
			if s.isFactoryType(m.Type) {
				for _, item := range m.Items {
					props[strings.TrimPrefix(item.Var.Text(s.src), "$")] = true
				}
			}
		case *ast.Method:
			if !strings.EqualFold(m.Name.Text(s.src), "__construct") {
				continue
			}
			for _, p := range m.Params {
				if len(p.Modifiers) > 0 && p.Var != nil && s.isFactoryType(p.Type) {
					props[strings.TrimPrefix(p.Var.Text(s.src), "$")] = true
				}
			}
		}
	}
	scope := validatorScope{props: props}
	for _, m := range members {
		if method, ok := m.(*ast.Method); ok {
			if method.Body != nil {
				s.walk(method.Body, s.withParams(method.Params, scope))
			}
			continue
		}
		s.walk(m, scope)
	}
}

// withParams is scope inside a function whose parameters are params, with
// its own variables.
func (s *extensionScan) withParams(params []*ast.Param, scope validatorScope) validatorScope {
	if scope.vars == nil {
		scope.vars = map[string]bool{}
	}
	for _, p := range params {
		if p.Var != nil && s.isFactoryType(p.Type) {
			scope.vars[p.Var.Text(s.src)] = true
		}
	}
	return scope
}

func (s *extensionScan) isFactoryType(t ast.Type) bool {
	if nullable, ok := t.(*ast.NullableType); ok {
		t = nullable.Inner
	}
	named, ok := t.(*ast.NamedType)
	return ok && isValidationFactory(s.names.resolve(named.Name.Text(s.src)))
}

func isValidationFactory(fqn string) bool {
	return fqn == validationFactory || fqn == validationFactoryConcrete
}

func (s *extensionScan) staticCall(n *ast.StaticCall) {
	class, ok := n.Class.(*ast.ConstFetch)
	if !ok {
		return
	}
	name := memberName(s.src, n.Name)
	if fqn := s.names.resolve(class.Name.Text(s.src)); fqn != validatorFacade && fqn != "Validator" {
		s.found.unread = s.found.unread || s.wrapsValidator(name, n.Args)
		return
	}
	switch {
	case isExtend(name):
		s.add(n.Args)
	case name == "resolver":
		s.found.unread = true
	}
}

func (s *extensionScan) methodCall(n *ast.MethodCall, scope validatorScope) {
	switch name := memberName(s.src, n.Name); name {
	case "extendImplicit", "extendDependent":
		s.add(n.Args)
	case "extend":
		switch {
		case s.isValidator(n.Object, scope):
			s.add(n.Args)
		case s.wrapsValidator(name, n.Args):
			s.found.unread = true
		default:
			s.addPossible(n.Args)
		}
	case "resolver":
		s.found.unread = s.found.unread || s.isValidator(n.Object, scope)
	default:
		s.found.unread = s.found.unread || s.wrapsValidator(name, n.Args)
	}
}

// wrapsValidator reports whether a container call registers a callback
// that receives the validator: resolving(), afterResolving(),
// callAfterResolving() or extend() of the 'validator' service or the
// validation Factory.
func (s *extensionScan) wrapsValidator(method string, args *ast.ArgList) bool {
	switch method {
	case "resolving", "afterResolving", "callAfterResolving", "extend":
	default:
		return false
	}
	return len(args.Args) > 0 && s.isValidatorService(args.Args[0].Value)
}

// isValidatorService reports whether e names the validator in the
// container: 'validator' or the validation Factory's class.
func (s *extensionScan) isValidatorService(e ast.Expr) bool {
	switch e := e.(type) {
	case *ast.Literal:
		key, ok := constantString(s.src, e)
		return ok && key == "validator"
	case *ast.ClassConstFetch:
		class, ok := e.Class.(*ast.ConstFetch)
		return ok && strings.EqualFold(memberName(s.src, e.Name), "class") && isValidationFactory(s.names.resolve(class.Name.Text(s.src)))
	}
	return false
}

func (s *extensionScan) isValidator(e ast.Expr, scope validatorScope) bool {
	switch e := e.(type) {
	case *ast.Variable:
		name := e.Text(s.src)
		return name == "$validator" || scope.vars[name]
	case *ast.PropertyFetch:
		this, ok := e.Object.(*ast.Variable)
		return ok && this.Text(s.src) == "$this" && scope.props[memberName(s.src, e.Name)]
	case *ast.ArrayDimFetch:
		return s.isValidatorService(e.Dim)
	case *ast.Call:
		callee, ok := e.Callee.(*ast.ConstFetch)
		if !ok {
			return false
		}
		switch strings.ToLower(strings.TrimPrefix(callee.Name.Text(s.src), `\`)) {
		case "app", "resolve":
			return len(e.Args.Args) == 1 && s.isValidatorService(e.Args.Args[0].Value)
		case "validator":
			return len(e.Args.Args) == 0
		}
	case *ast.MethodCall:
		return s.makesValidator(e.Name, e.Args)
	case *ast.StaticCall:
		return s.makesValidator(e.Name, e.Args)
	}
	return false
}

// makesValidator reports whether a call named name with args resolves the
// validator from the container: make('validator') or
// makeWith(Factory::class, …).
func (s *extensionScan) makesValidator(name ast.Expr, args *ast.ArgList) bool {
	switch memberName(s.src, name) {
	case "make", "makeWith":
		return len(args.Args) > 0 && s.isValidatorService(args.Args[0].Value)
	}
	return false
}

func (s *extensionScan) add(args *ast.ArgList) {
	if len(args.Args) == 0 {
		return
	}
	name, ok := constantString(s.src, args.Args[0].Value)
	if !ok || name == "" {
		s.found.unread = true
		return
	}
	at := offsetPosition(s.starts, int(args.Args[0].Value.Bounds().Start))
	s.found.rules = append(s.found.rules, Registration{Name: unescapePHP(name), URI: s.uri, Line: at.Line, Col: at.Character})
}

func (s *extensionScan) addPossible(args *ast.ArgList) {
	if len(args.Args) == 0 {
		return
	}
	if name, ok := constantString(s.src, args.Args[0].Value); ok && name != "" {
		s.found.possible = append(s.found.possible, unescapePHP(name))
	}
}

func namesValidatorExtension(src string, version token.Version) bool {
	if !mentionsExtend(src) && !strings.Contains(src, "resolver") && !strings.Contains(src, "esolving") {
		return false
	}
	for _, t := range lexer.Lex(src, version) {
		if t.Kind != token.Identifier {
			continue
		}
		switch name := t.Text(src); {
		case isExtend(name), name == "resolver", name == "resolving", name == "afterResolving", name == "callAfterResolving":
			return true
		}
	}
	return false
}

func mentionsExtend(src string) bool {
	for rest := src; ; {
		i := strings.Index(rest, "extend")
		if i < 0 {
			return false
		}
		rest = rest[i+len("extend"):]
		if rest == "" || rest[0] != 's' {
			return true
		}
	}
}

func isExtend(name string) bool {
	switch name {
	case "extend", "extendImplicit", "extendDependent":
		return true
	}
	return false
}

func memberName(src string, e ast.Expr) string {
	if id, ok := e.(*ast.IdentifierExpr); ok {
		return id.Text(src)
	}
	return ""
}

type fileNames struct {
	namespace string
	uses      map[string]string
}

func (f *fileNames) enter(src string, ns *ast.Namespace) {
	f.namespace = ""
	if ns.Name != nil {
		f.namespace = ns.Name.Text(src)
	}
	clear(f.uses)
}

func (f *fileNames) use(src string, u *ast.Use) {
	prefix := ""
	if u.Prefix != nil {
		prefix = strings.Trim(u.Prefix.Text(src), `\`) + `\`
	}
	for _, item := range u.Items {
		if item.Kind != token.Use || item.Name == nil {
			continue
		}
		fqn := prefix + strings.Trim(item.Name.Text(src), `\`)
		alias := fqn[strings.LastIndexByte(fqn, '\\')+1:]
		if item.Alias != nil {
			alias = item.Alias.Text(src)
		}
		f.uses[strings.ToLower(alias)] = fqn
	}
}

func (f *fileNames) resolve(name string) string {
	if strings.HasPrefix(name, `\`) {
		return name[1:]
	}
	first, rest, qualified := strings.Cut(name, `\`)
	if fqn, ok := f.uses[strings.ToLower(first)]; ok {
		if qualified {
			return fqn + `\` + rest
		}
		return fqn
	}
	if f.namespace != "" {
		return f.namespace + `\` + name
	}
	return name
}
