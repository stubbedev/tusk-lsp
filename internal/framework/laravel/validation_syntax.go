package laravel

import (
	"cmp"
	"slices"
	"strings"

	"github.com/Tusk-PHP/lsp/internal/php/ast"
	"github.com/Tusk-PHP/lsp/internal/php/token"
)

const (
	formRequest       = `Illuminate\Foundation\Http\FormRequest`
	httpRequest       = `Illuminate\Http\Request`
	validatesRequests = `Illuminate\Foundation\Validation\ValidatesRequests`
	livewireComponent = `Livewire\Component`
	livewireForm      = `Livewire\Form`
)

// ValidationSyntax is what finding the validation rules of a file needs to
// know about the names and expressions in it.
type ValidationSyntax struct {
	// ClassName returns the class a name written in the file stands for.
	ClassName func(name string) string
	// ExprClass returns the class of what the receiver e evaluates to, or
	// "" when it can't tell.
	ExprClass func(e ast.Expr) string
	// IsSubtype reports whether child is parent or extends, implements or
	// uses it.
	IsSubtype func(child, parent string) bool
}

// RuleString is a string literal Laravel reads as validation rules: a value
// of the rules array, or an item of one of its values in array form.
type RuleString struct {
	// Start and End delimit its content, between the quotes.
	Start, End uint32
	// Piped says whether `|` separates rules in it. Laravel splits a value
	// of the rules array on every `|`, a regex's too; an item of a value in
	// array form is one rule.
	Piped bool
}

// RuleSegment is one rule in a rule string: its name runs from Start to
// NameEnd, its parameters, after a `:`, to End.
type RuleSegment struct {
	Start, NameEnd, End uint32
}

// Name is the segment's rule name as written.
func (s RuleSegment) Name(src string) string {
	return src[s.Start:s.NameEnd]
}

// Segments splits the string into its rules.
func (r RuleString) Segments(src string) []RuleSegment {
	content := src[r.Start:r.End]
	n := 1
	if r.Piped {
		n += strings.Count(content, "|")
	}
	segments := make([]RuleSegment, 0, n)
	start := r.Start
	for {
		end := r.End
		if r.Piped {
			if i := strings.IndexByte(src[start:r.End], '|'); i >= 0 {
				end = start + uint32(i)
			}
		}
		nameEnd := end
		if i := strings.IndexByte(src[start:end], ':'); i >= 0 {
			nameEnd = start + uint32(i)
		}
		segments = append(segments, RuleSegment{Start: start, NameEnd: nameEnd, End: end})
		if end == r.End {
			return segments
		}
		start = end + 1
	}
}

// ValidationRuleStrings visits every rule string of a file: in the rules of
// $request->validate(), $this->validate($request, …), validateWithBag(),
// Validator::make(), Validator::validate(), validator() and the array a
// form request's rules() returns; and in a Livewire component or form, the
// rules of $this->validate() and validateOnly(), the array rules() returns,
// the $rules property and #[Validate] and #[Rule] attributes. A rule built
// at run time, by concatenation, interpolation or from a variable, is not
// visited.
func ValidationRuleStrings(src string, file *ast.File, syn ValidationSyntax, visit func(RuleString)) {
	w := ruleWalk{src: src, syn: syn, visit: visit, keep: func(ast.Span) bool { return true }}
	w.walk(file)
}

// ValidationRuleAt returns the rule string and the rule in it that hold the
// byte offset: in its name, its parameters or at either end.
func ValidationRuleAt(src string, file *ast.File, syn ValidationSyntax, offset uint32) (RuleString, RuleSegment, bool) {
	var found RuleString
	ok := false
	w := ruleWalk{
		src: src, syn: syn,
		keep: func(s ast.Span) bool { return s.Start <= offset && offset <= s.End },
		visit: func(r RuleString) {
			if r.Start <= offset && offset <= r.End {
				found, ok = r, true
			}
		},
	}
	w.walk(file)
	if !ok {
		return RuleString{}, RuleSegment{}, false
	}
	segs := found.Segments(src)
	i, _ := slices.BinarySearchFunc(segs, offset, func(s RuleSegment, at uint32) int { return cmp.Compare(s.End, at) })
	return found, segs[i], true
}

type ruleWalk struct {
	src   string
	syn   ValidationSyntax
	keep  func(ast.Span) bool
	visit func(RuleString)
}

func (w *ruleWalk) walk(root ast.Node) {
	ast.Walk(root, func(n ast.Node) bool {
		if !w.keep(n.Bounds()) {
			return false
		}
		switch n := n.(type) {
		case *ast.ClassDecl:
			w.rulesClass(n)
		case *ast.MethodCall:
			w.rulesArg(n.Args, w.methodRulesArg(n))
		case *ast.StaticCall:
			w.rulesArg(n.Args, w.staticRulesArg(n))
		case *ast.Call:
			w.rulesArg(n.Args, w.functionRulesArg(n))
		}
		return true
	})
}

func (w *ruleWalk) rulesClass(class *ast.ClassDecl) {
	for _, m := range class.Members {
		if prop, ok := m.(*ast.Property); ok && w.keep(prop.Span) {
			w.validateAttributes(prop.Attrs)
		}
	}
	if class.Extends == nil {
		return
	}
	parent := w.syn.ClassName(class.Extends.Text(w.src))
	livewire := w.syn.IsSubtype(parent, livewireComponent) || w.syn.IsSubtype(parent, livewireForm)
	if !livewire && !w.syn.IsSubtype(parent, formRequest) {
		return
	}
	for _, m := range class.Members {
		if !w.keep(m.Bounds()) {
			continue
		}
		switch m := m.(type) {
		case *ast.Method:
			if m.Body != nil && strings.EqualFold(m.Name.Text(w.src), "rules") {
				w.returned(m.Body, func(value ast.Expr) {
					if rules, ok := value.(*ast.Array); ok {
						w.rules(rules)
					}
				})
			}
		case *ast.Property:
			if !livewire {
				continue
			}
			for _, item := range m.Items {
				if rules, ok := item.Default.(*ast.Array); ok && item.Var.Text(w.src) == "$rules" {
					w.rules(rules)
				}
			}
		}
	}
}

func (w *ruleWalk) validateAttributes(groups []*ast.AttributeGroup) {
	for _, group := range groups {
		for _, attr := range group.Attrs {
			switch w.syn.ClassName(attr.Name.Text(w.src)) {
			case `Livewire\Attributes\Validate`, `Livewire\Attributes\Rule`:
			default:
				continue
			}
			if attr.Args == nil || !w.keep(attr.Span) {
				continue
			}
			for i, arg := range attr.Args.Args {
				if arg.Unpack || (arg.Name == nil && i != 0) || (arg.Name != nil && arg.Name.Text(w.src) != "rule") {
					continue
				}
				if rules, ok := arg.Value.(*ast.Array); ok && keyed(rules) {
					w.rules(rules)
				} else {
					w.fieldRules(arg.Value)
				}
			}
		}
	}
}

func (w *ruleWalk) returned(body ast.Node, visit func(ast.Expr)) {
	ast.Walk(body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.Closure, *ast.ArrowFunction, *ast.ClassDecl, *ast.FunctionDecl, *ast.New:
			return false
		case *ast.Return:
			if n.Value != nil {
				visit(n.Value)
			}
			return false
		}
		return w.keep(n.Bounds())
	})
}

func (w *ruleWalk) methodRulesArg(call *ast.MethodCall) int {
	name, ok := call.Name.(*ast.IdentifierExpr)
	if !ok || len(call.Args.Args) == 0 {
		return -1
	}
	return methodRulesPosition(strings.ToLower(name.Text(w.src)), func() string { return w.syn.ExprClass(call.Object) }, w.syn.IsSubtype)
}

// methodRulesPosition is the position of the rules argument of a call to
// method, in lower case, on a receiver whose class receiver returns, or -1
// when the call takes no rules. receiver is only asked once method is one
// that may take them.
func methodRulesPosition(method string, receiver func() string, isSubtype func(child, parent string) bool) int {
	switch method {
	case "validate", "validatewithbag", "validateonly":
	default:
		return -1
	}
	class := receiver()
	if class == "" {
		return -1
	}
	if isSubtype(class, livewireComponent) || isSubtype(class, livewireForm) {
		switch method {
		case "validate":
			return 0
		case "validateonly":
			return 1
		}
		return -1
	}
	shift := 0
	switch method {
	case "validateonly":
		return -1
	case "validatewithbag":
		shift = 1
	}
	switch {
	case isSubtype(class, httpRequest):
		return shift
	case isSubtype(class, validatesRequests):
		return shift + 1
	}
	return -1
}

func (w *ruleWalk) staticRulesArg(call *ast.StaticCall) int {
	class, ok := call.Class.(*ast.ConstFetch)
	name, named := call.Name.(*ast.IdentifierExpr)
	if !ok || !named {
		return -1
	}
	switch strings.ToLower(name.Text(w.src)) {
	case "make", "validate":
	default:
		return -1
	}
	fqn := w.syn.ClassName(class.Name.Text(w.src))
	if fqn != validatorFacade && fqn != "Validator" {
		return -1
	}
	return 1
}

func (w *ruleWalk) functionRulesArg(call *ast.Call) int {
	callee, ok := call.Callee.(*ast.ConstFetch)
	if !ok || !strings.EqualFold(strings.TrimPrefix(callee.Name.Text(w.src), `\`), "validator") {
		return -1
	}
	return 1
}

func (w *ruleWalk) rulesArg(args *ast.ArgList, position int) {
	if position < 0 {
		return
	}
	for i, arg := range args.Args {
		if arg.Unpack {
			return
		}
		if arg.Name != nil {
			if arg.Name.Text(w.src) != "rules" {
				continue
			}
		} else if i != position {
			continue
		}
		if rules, ok := arg.Value.(*ast.Array); ok {
			w.rules(rules)
		}
		return
	}
}

func (w *ruleWalk) rules(rules *ast.Array) {
	for _, item := range rules.Items {
		if item == nil || item.Key == nil || item.Unpack || !w.keep(item.Span) {
			continue
		}
		w.fieldRules(item.Value)
	}
}

func (w *ruleWalk) fieldRules(value ast.Expr) {
	switch value := value.(type) {
	case *ast.Literal:
		w.ruleString(value, true)
	case *ast.Array:
		for _, rule := range value.Items {
			if rule == nil || rule.Key != nil || rule.Unpack {
				continue
			}
			if lit, ok := rule.Value.(*ast.Literal); ok {
				w.ruleString(lit, false)
			}
		}
	}
}

func keyed(a *ast.Array) bool {
	for _, item := range a.Items {
		if item != nil && item.Key != nil {
			return true
		}
	}
	return false
}

func (w *ruleWalk) ruleString(lit *ast.Literal, piped bool) {
	if lit.Kind != token.ConstantString || w.src[lit.Start] == 'b' || w.src[lit.Start] == 'B' {
		return
	}
	w.visit(RuleString{Start: lit.Start + 1, End: lit.End - 1, Piped: piped})
}
