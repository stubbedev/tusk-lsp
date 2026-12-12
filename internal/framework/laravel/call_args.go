package laravel

import (
	"slices"
	"strings"

	"github.com/Tusk-PHP/lsp/internal/parser"
	"github.com/Tusk-PHP/lsp/internal/php/ast"
	"github.com/Tusk-PHP/lsp/internal/php/token"
	"github.com/Tusk-PHP/lsp/internal/resolve"
	"github.com/Tusk-PHP/lsp/internal/symbols"
)

const (
	viewHelper   = "view"
	configHelper = "config"
)

var (
	routeNameFunctions       = []string{"route", "to_route"}
	routeNameMethods         = []string{"route", "routeIs"}
	translationFunctions     = []string{"__", "trans", "trans_choice"}
	translationFacadeMethods = []string{"get", "choice"}
)

const (
	translationFacade = "Lang"
	appHelper         = "app"
	translatorBinding = "translator"
	envHelper         = "env"
	envClass          = `Illuminate\Support\Env`
)

var envClassMethods = []string{"get", "getOrFail"}

// EnvKeyContext is the env key a string argument names: Key is its text on
// the line the string starts, Partial the part before the cursor.
type EnvKeyContext struct {
	Key     string
	Partial string
}

type ConfigCall struct {
	Repository bool
	Key        string
}

func ParseConfigCall(src string, e ast.Expr) (ConfigCall, bool) {
	call, ok := e.(*ast.Call)
	if !ok || ast.FunctionName(src, call) != configHelper {
		return ConfigCall{}, false
	}
	if len(call.Args.Args) == 0 {
		return ConfigCall{Repository: true}, true
	}
	key, _ := ast.StringValue(call.Args.Args[0].Value, src)
	return ConfigCall{Key: key}, true
}

func IsConfigKeyArg(arg ast.CallArg) bool {
	return arg.Function == configHelper && arg.Index == 0 && !arg.InArray
}

func IsRouteNameArg(arg ast.CallArg) bool {
	if arg.Index != 0 || arg.InArray {
		return false
	}
	return slices.Contains(routeNameFunctions, arg.Function) || slices.Contains(routeNameMethods, arg.Method)
}

func ViewNameArg(arg ast.CallArg) (*ViewContext, bool) {
	if arg.Value != ast.ArgString || arg.InArray {
		return nil, false
	}
	if arg.Function == viewHelper && arg.Index == 0 || arg.Method == viewHelper && arg.Index == 1 {
		return &ViewContext{Name: arg.Text, Partial: arg.Partial, Quote: arg.Quote}, true
	}
	return nil, false
}

func TranslationKeyArg(arg ast.CallArg) (*TranslationStringContext, bool) {
	if arg.Index != 0 || arg.InArray || arg.Value != ast.ArgString {
		return nil, false
	}
	if !slices.Contains(translationFunctions, arg.Function) && !isTranslatorCall(arg) {
		return nil, false
	}
	return &TranslationStringContext{Key: arg.Text, Partial: arg.Partial, Quote: arg.Quote}, true
}

func isTranslatorCall(arg ast.CallArg) bool {
	if !slices.Contains(translationFacadeMethods, arg.Method) {
		return false
	}
	if arg.Static {
		return ast.LastSegment(arg.Class) == translationFacade
	}
	function, binding, ok := arg.ReceiverCall()
	return ok && function == appHelper && binding == translatorBinding
}

// EnvKeyArg reads the env key arg names when it is the first argument of
// Laravel's env() helper, Env::get() or Env::getOrFail(). The function and
// class are resolved through file's namespace and imports, with PHP's
// fallback to the global function, so an app's own env() or another Env
// class doesn't count.
func EnvKeyArg(arg ast.CallArg, index *symbols.Index, file *parser.FileNode) (EnvKeyContext, bool) {
	if arg.Index != 0 || arg.InArray || arg.Value != ast.ArgString || strings.ContainsAny(arg.Partial, "\r\n") || !readsEnv(arg, index, file) {
		return EnvKeyContext{}, false
	}
	key, _, _ := strings.Cut(arg.Text, "\n")
	return EnvKeyContext{Key: strings.TrimSuffix(key, "\r"), Partial: arg.Partial}, true
}

func readsEnv(arg ast.CallArg, index *symbols.Index, file *parser.FileNode) bool {
	switch call := arg.Call.(type) {
	case *ast.Call:
		name := asWritten(arg.Function, call.Callee)
		return strings.EqualFold(resolve.CalledFunctionFQN(index, name, file.Namespace, file.Uses), envHelper)
	case *ast.StaticCall:
		if !slices.ContainsFunc(envClassMethods, func(m string) bool { return strings.EqualFold(m, arg.Method) }) {
			return false
		}
		return strings.EqualFold(parser.ResolveImportedName(asWritten(arg.Class, call.Class), file.Namespace, file.Uses, "class"), envClass)
	}
	return false
}

// asWritten puts back the leading `\` that ast.CallArg drops from a fully
// qualified function or class name.
func asWritten(name string, e ast.Expr) string {
	if fetch, ok := e.(*ast.ConstFetch); ok && fetch.Name.Kind == token.NameFullyQualified {
		return `\` + name
	}
	return name
}
