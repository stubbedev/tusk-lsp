package sourcectx

import (
	"reflect"
	"strings"
	"testing"

	"github.com/Tusk-PHP/lsp/internal/parser"
	"github.com/Tusk-PHP/lsp/internal/php/ast"
	phpparser "github.com/Tusk-PHP/lsp/internal/php/parser"
	"github.com/Tusk-PHP/lsp/internal/php/token"
	"github.com/Tusk-PHP/lsp/internal/protocol"
)

func TestAnalyzeBuildsSharedCursorContext(t *testing.T) {
	source := `<?php
namespace App\Services;

use App\Models\User;

class Handler
{
    public function run(User $user): void
    {
        $user
            ->profile()
            ->name();
    }
}`

	ctx := analyzeText("file:///handler.php", source, protocol.Position{Line: 11, Character: 14}, phpparser.OnlyGrammar(token.Latest))
	if ctx == nil {
		t.Fatal("expected cursor context")
	}
	if ctx.File.Namespace != "App\\Services" {
		t.Fatalf("Namespace = %q, want %q", ctx.File.Namespace, "App\\Services")
	}
	if ctx.SymbolText != "name" {
		t.Fatalf("SymbolText = %q, want %q", ctx.SymbolText, "name")
	}
	if ctx.SymbolKind != ContextSymbolIdentifier {
		t.Fatalf("SymbolKind = %q, want %q", ctx.SymbolKind, ContextSymbolIdentifier)
	}
	if ctx.AccessKind != AccessInstance {
		t.Fatalf("AccessKind = %q, want %q", ctx.AccessKind, AccessInstance)
	}
	if _, ok := ctx.Member.Access.(*ast.MethodCall); !ok || !ctx.Member.Call || ctx.Member.Filter != "" {
		t.Fatalf("Member = %#v, want the name() call with no filter", ctx.Member)
	}
	if ctx.EnclosingFQN != "App\\Services\\Handler" {
		t.Fatalf("EnclosingFQN = %q", ctx.EnclosingFQN)
	}
	if len(ctx.File.Uses) != 1 || ctx.File.Uses[0].Alias != "User" {
		t.Fatalf("Uses = %#v, want aliased User import", ctx.File.Uses)
	}
	if ctx.Scope == nil || ctx.Scope.MethodName != "run" {
		t.Fatalf("Scope = %#v, want run method scope", ctx.Scope)
	}
	if ctx.Scope.Kind != ScopeMethod || ctx.Scope.Name != "run" {
		t.Fatalf("Scope = %#v, want method kind/name", ctx.Scope)
	}
}

func TestWordAtHandlesVariableCursorOnDollar(t *testing.T) {
	source := "<?php\n$variable = 1;\n"
	word, rng := WordAt(source, protocol.Position{Line: 1, Character: 0})
	if word != "$variable" {
		t.Fatalf("WordAt() = %q, want %q", word, "$variable")
	}
	if rng.Start.Character != 0 || rng.End.Character != 9 {
		t.Fatalf("range = %#v", rng)
	}
}

func TestAnalyzeReadsTheMemberAccessFromTheTree(t *testing.T) {
	tests := []struct {
		name   string
		source string
		kind   AccessKind
		filter string
		call   bool
	}{
		{name: "instance", source: "$user->pro|", kind: AccessInstance, filter: "pro"},
		{name: "nullsafe", source: "$user?->pro|", kind: AccessNullsafe, filter: "pro"},
		{name: "nullsafe call", source: "$user?->pro|();", kind: AccessNullsafe, filter: "pro", call: true},
		{name: "static", source: "User::cre|", kind: AccessStatic, filter: "cre"},
		{name: "static property", source: "User::$ins|", kind: AccessStatic, filter: "$ins"},
		{name: "static call", source: "User::cre|ate();", kind: AccessStatic, filter: "cre", call: true},
		{name: "missing name", source: "$user->|", kind: AccessInstance},
		{name: "missing static name before a closing brace", source: "function f() {\n    User::|\n}", kind: AccessStatic},
		{name: "cursor in the middle of a call's name", source: "$user->pro|file();", kind: AccessInstance, filter: "pro", call: true},
		{name: "cursor before a name on the next line", source: "$user->|\n    profile();", kind: AccessInstance},
		{name: "chain across lines and a comment", source: "$user\n    // ->x\n    ->profile()\n    ->na|", kind: AccessInstance, filter: "na"},
		{name: "inside the call's arguments", source: "$user->profile($a|);", kind: AccessNone},
		{name: "on the receiver", source: "$us|er->profile();", kind: AccessNone},
		{name: "in a comment", source: "// $user->pro|", kind: AccessNone},
		{name: "in a string", source: "'$user->pro|';", kind: AccessNone},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			source, pos := cursorIn("<?php\n" + tt.source)
			ctx := analyzeText("file:///a.php", source, pos, phpparser.OnlyGrammar(token.Latest))
			if ctx.AccessKind != tt.kind || ctx.Member.Filter != tt.filter || ctx.Member.Call != tt.call {
				t.Fatalf("AccessKind %q, Member %#v; want %q, filter %q, call %v", ctx.AccessKind, ctx.Member, tt.kind, tt.filter, tt.call)
			}
		})
	}
}

func cursorIn(marked string) (string, protocol.Position) {
	at := strings.Index(marked, "|")
	before := marked[:at]
	line := strings.Count(before, "\n")
	return before + marked[at+1:], protocol.Position{Line: line, Character: at - strings.LastIndex(before, "\n") - 1}
}

func TestAnalyzeBuildsFunctionScopeOutsideClass(t *testing.T) {
	source := `<?php
namespace App\Helpers;

use App\Models\User;

function formatUser(User $user): string
{
    return $user->name();
}
`

	ctx := analyzeText("file:///helpers.php", source, protocol.Position{Line: 7, Character: 18}, phpparser.OnlyGrammar(token.Latest))
	if ctx == nil {
		t.Fatal("expected cursor context")
	}
	if ctx.File.Namespace != "App\\Helpers" {
		t.Fatalf("Namespace = %q, want %q", ctx.File.Namespace, "App\\Helpers")
	}
	if ctx.Scope == nil {
		t.Fatal("expected function scope")
	}
	if ctx.Scope.Kind != ScopeFunction || ctx.Scope.Name != "formatUser" {
		t.Fatalf("Scope = %#v, want formatUser function scope", ctx.Scope)
	}
	if ctx.Scope.ClassFQN != "" || ctx.Scope.MethodName != "" {
		t.Fatalf("Scope = %#v, expected no enclosing class or method", ctx.Scope)
	}
}

func TestAnalyzeBuildsClosureScopeInsideMethod(t *testing.T) {
	source := `<?php
namespace App\Services;

class Handler
{
    public function run(): void
    {
        $fn = function (string $name): string {
            return strtoupper($name);
        };
    }
}
`

	ctx := analyzeText("file:///handler.php", source, protocol.Position{Line: 8, Character: 31}, phpparser.OnlyGrammar(token.Latest))
	if ctx == nil {
		t.Fatal("expected cursor context")
	}
	if ctx.EnclosingFQN != "App\\Services\\Handler" {
		t.Fatalf("EnclosingFQN = %q", ctx.EnclosingFQN)
	}
	if ctx.Scope == nil {
		t.Fatal("expected closure scope")
	}
	if ctx.Scope.Kind != ScopeClosure {
		t.Fatalf("Scope.Kind = %q, want %q", ctx.Scope.Kind, ScopeClosure)
	}
	if ctx.Scope.ClassFQN != "App\\Services\\Handler" {
		t.Fatalf("Scope.ClassFQN = %q", ctx.Scope.ClassFQN)
	}
}

func TestAnalyzeBuildsArrowFunctionScopeInsideMethod(t *testing.T) {
	source := `<?php
namespace App\Services;

class Handler
{
    public function run(): void
    {
        $prefix = "user";
        $fn = fn (string $name): string => $prefix . $name;
    }
}
`

	ctx := analyzeText("file:///handler.php", source, protocol.Position{Line: 8, Character: 49}, phpparser.OnlyGrammar(token.Latest))
	if ctx == nil {
		t.Fatal("expected cursor context")
	}
	if ctx.EnclosingFQN != "App\\Services\\Handler" {
		t.Fatalf("EnclosingFQN = %q", ctx.EnclosingFQN)
	}
	if ctx.Scope == nil {
		t.Fatal("expected arrow-function scope")
	}
	if ctx.Scope.Kind != ScopeClosure {
		t.Fatalf("Scope.Kind = %q, want %q", ctx.Scope.Kind, ScopeClosure)
	}
	if ctx.Scope.ClassFQN != "App\\Services\\Handler" {
		t.Fatalf("Scope.ClassFQN = %q", ctx.Scope.ClassFQN)
	}
}

func TestAnalyzeUsesPositionAwareNamespaceAndImports(t *testing.T) {
	source := `<?php
namespace App\One;

use App\Shared\Thing;

function first(Thing $thing): void {}

namespace App\Two {
    use App\Other\Tool;

    class Handler
    {
        public function run(Tool $tool): void
        {
            $tool->handle();
        }
    }
}
`

	firstCtx := analyzeText("file:///multi.php", source, protocol.Position{Line: 5, Character: 21}, phpparser.OnlyGrammar(token.Latest))
	if firstCtx == nil {
		t.Fatal("expected first cursor context")
	}
	if firstCtx.File.Namespace != "App\\One" {
		t.Fatalf("first namespace = %q, want %q", firstCtx.File.Namespace, "App\\One")
	}
	if len(firstCtx.File.Uses) != 1 || firstCtx.File.Uses[0].Alias != "Thing" {
		t.Fatalf("first uses = %#v, want Thing import", firstCtx.File.Uses)
	}

	secondCtx := analyzeText("file:///multi.php", source, protocol.Position{Line: 13, Character: 20}, phpparser.OnlyGrammar(token.Latest))
	if secondCtx == nil {
		t.Fatal("expected second cursor context")
	}
	if secondCtx.File.Namespace != "App\\Two" {
		t.Fatalf("second namespace = %q, want %q", secondCtx.File.Namespace, "App\\Two")
	}
	if len(secondCtx.File.Uses) != 1 || secondCtx.File.Uses[0].Alias != "Tool" {
		t.Fatalf("second uses = %#v, want Tool import", secondCtx.File.Uses)
	}
	if secondCtx.EnclosingFQN != "App\\Two\\Handler" {
		t.Fatalf("EnclosingFQN = %q, want %q", secondCtx.EnclosingFQN, "App\\Two\\Handler")
	}
}

func TestAnalyzeDoesNotExposeLaterImportsBeforeDeclaration(t *testing.T) {
	source := `<?php
namespace App\One;

class BeforeImports
{
    public function run(): void {}
}

use App\Later\Thing;
`

	ctx := analyzeText("file:///imports.php", source, protocol.Position{Line: 4, Character: 20}, phpparser.OnlyGrammar(token.Latest))
	if ctx == nil {
		t.Fatal("expected cursor context")
	}
	if len(ctx.File.Uses) != 0 {
		t.Fatalf("Uses = %#v, want no active imports before declaration", ctx.File.Uses)
	}
}

func positionAfter(t *testing.T, source, needle string) protocol.Position {
	t.Helper()
	for i, line := range strings.Split(source, "\n") {
		if col := strings.Index(line, needle); col >= 0 {
			return protocol.Position{Line: i, Character: col + len(needle)}
		}
	}
	t.Fatalf("%q is not in the source", needle)
	return protocol.Position{}
}

func TestAnalyzeBuildsClosureScopeWithUseClause(t *testing.T) {
	source := `<?php
$f = function ($a) use ($b) {
    return $a . $b;
};
$after = 1;
`
	if ctx := analyzeText("file:///c.php", source, positionAfter(t, source, "return $"), phpparser.OnlyGrammar(token.Latest)); ctx.Scope == nil || ctx.Scope.Kind != ScopeClosure || ctx.Scope.StartLine != 1 || ctx.Scope.EndLine != 3 {
		t.Errorf("inside the closure body: Scope = %#v, want a closure on lines 1-3", ctx.Scope)
	}
	if ctx := analyzeText("file:///c.php", source, positionAfter(t, source, "$aft"), phpparser.OnlyGrammar(token.Latest)); ctx.Scope != nil {
		t.Errorf("after the closure: Scope = %#v, want none", ctx.Scope)
	}
}

func TestAnalyzeArrowFunctionScopeEndsWhereItsExpressionDoes(t *testing.T) {
	for _, tc := range []struct {
		name, source, inside, outside string
	}{
		{"closed by the call's parenthesis", "<?php\nmap(fn($x) => $x + 1); $later;\n", "+ ", "$lat"},
		{"closed by an array's bracket", "<?php\n$fs = [fn($x) => $x * 2]; $later;\n", "* ", "$lat"},
		{"closed by a block's brace", "<?php\nif (true) { $f = fn($x) => $x - 3 } $later;\n", "- ", "$lat"},
		{"running to the end of the file", "<?php\n$f = fn($x) => $x / 4", "/ ", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if ctx := analyzeText("file:///a.php", tc.source, positionAfter(t, tc.source, tc.inside), phpparser.OnlyGrammar(token.Latest)); ctx.Scope == nil || ctx.Scope.Kind != ScopeClosure {
				t.Errorf("inside the arrow function: Scope = %#v, want a closure", ctx.Scope)
			}
			if tc.outside == "" {
				return
			}
			if ctx := analyzeText("file:///a.php", tc.source, positionAfter(t, tc.source, tc.outside), phpparser.OnlyGrammar(token.Latest)); ctx.Scope != nil && ctx.Scope.Kind == ScopeClosure {
				t.Errorf("after the arrow function: Scope = %#v, want no closure", ctx.Scope)
			}
		})
	}
}

func TestAnalyzeReadsFunctionConstAndAliasedImports(t *testing.T) {
	source := `<?php
namespace App;
use function App\Support\helper;
use const App\Support\LIMIT;
use App\Models\User as Account;
$x = 1;
`
	ctx := analyzeText("file:///u.php", source, positionAfter(t, source, "$x"), phpparser.OnlyGrammar(token.Latest))
	want := []parser.UseNode{
		{FullName: "App\\Support\\helper", Alias: "helper", Kind: "function", StartLine: 2, StartCol: 13},
		{FullName: "App\\Support\\LIMIT", Alias: "LIMIT", Kind: "const", StartLine: 3, StartCol: 10},
		{FullName: "App\\Models\\User", Alias: "Account", Kind: "class", StartLine: 4, StartCol: 4},
	}
	if !reflect.DeepEqual(ctx.File.Uses, want) {
		t.Errorf("Uses = %#v, want %#v", ctx.File.Uses, want)
	}
}

func TestAnalyzeLeavesOutAnImportLaterOnTheCursorsLine(t *testing.T) {
	source := "<?php\nnamespace App;\nuse Lib\\First;\nnew Thing(); use Lib\\Thing;\n"
	ctx := analyzeText("file:///u.php", source, positionAfter(t, source, "new Th"), phpparser.OnlyGrammar(token.Latest))
	if len(ctx.File.Uses) != 1 || ctx.File.Uses[0].FullName != `Lib\First` {
		t.Errorf("Uses at the first Thing = %+v, want only Lib\\First", ctx.File.Uses)
	}
	ctx = analyzeText("file:///u.php", source, positionAfter(t, source, "use Lib\\Th"), phpparser.OnlyGrammar(token.Latest))
	if len(ctx.File.Uses) != 2 || ctx.File.Uses[1].FullName != `Lib\Thing` {
		t.Errorf("Uses on the import itself = %+v, want both imports", ctx.File.Uses)
	}
}

func BenchmarkNewDocument(b *testing.B) {
	var src strings.Builder
	src.WriteString("<?php\nnamespace App;\nclass Big {\n")
	for range 300 {
		src.WriteString("    public function m(array $a): int { return count($a) + $this->n(); }\n")
	}
	src.WriteString("}\n")
	source := src.String()
	b.ReportAllocs()
	for b.Loop() {
		if NewDocument("file:///a.php", source, phpparser.OnlyGrammar(token.Latest)).File() == nil {
			b.Fatal("the file parses")
		}
	}
}

func TestAnalyzeAdjacentClassesEndAtTheirClosingBrace(t *testing.T) {
	source := "<?php\nnamespace App;\nclass A {\n    public function a() {}\n}\nclass B {\n    public function b() { return $this; }\n}\nclass C {}  class D { public function d() {} }\n"
	for _, c := range []struct {
		name      string
		pos       protocol.Position
		enclosing string
		method    string
	}{
		{"the first line of the next class", protocol.Position{Line: 5, Character: 2}, "App\\B", ""},
		{"a method of the next class", protocol.Position{Line: 6, Character: 32}, "App\\B", "b"},
		{"the closing brace of the first class", protocol.Position{Line: 4, Character: 0}, "App\\A", ""},
		{"a class after another on the same line", protocol.Position{Line: 8, Character: 43}, "App\\D", "d"},
		{"between two classes on one line", protocol.Position{Line: 8, Character: 11}, "", ""},
	} {
		ctx := analyzeText("file:///classes.php", source, c.pos, phpparser.OnlyGrammar(token.Latest))
		if ctx.EnclosingFQN != c.enclosing {
			t.Errorf("%s: EnclosingFQN = %q, want %q", c.name, ctx.EnclosingFQN, c.enclosing)
		}
		method := ""
		if ctx.Scope != nil {
			method = ctx.Scope.MethodName
		}
		if method != c.method {
			t.Errorf("%s: method scope %q, want %q", c.name, method, c.method)
		}
	}
}

func TestDocumentOutsideItsLines(t *testing.T) {
	source := "<?php\nnamespace App;\nclass Shop {}\n"
	doc := NewDocument("file:///a.php", source, phpparser.OnlyGrammar(token.Latest))
	if file := doc.File(); file == nil || len(file.Classes) != 1 || file.Classes[0].Name != "Shop" {
		t.Fatalf("the document's declarations are the parsed file's: %+v", file)
	}
	if doc.URI() != "file:///a.php" {
		t.Errorf("the document's URI is the one it was made with, got %q", doc.URI())
	}
	if name := analyzeText("file:///a.php", source, protocol.Position{Line: 2, Character: 7}, phpparser.OnlyGrammar(token.Latest)).Name(); name == nil || name.SymbolText != "Shop" {
		t.Errorf("the name under the cursor is Shop, got %+v", name)
	}
	for _, pos := range []protocol.Position{{Line: -1}, {Line: 10}} {
		if ctx := doc.At(pos); ctx != nil {
			t.Errorf("At(%v) = %+v, want nil", pos, ctx)
		}
		if name := analyzeText("file:///a.php", source, pos, phpparser.OnlyGrammar(token.Latest)).Name(); name != nil {
			t.Errorf("analyzeText(%v).Name() = %+v, want nil", pos, name)
		}
	}
}

func TestTheLineAfterAClassIsOutsideIt(t *testing.T) {
	src := "<?php\nnamespace App;\nclass Bag {}\nfunction filter(): void {}\ninterface Sized {\n    public function size(): int;\n}\nfunction weigh(): void {}\n"
	for _, line := range []int{3, 7} {
		ctx := analyzeText("file:///a.php", src, protocol.Position{Line: line, Character: 10}, phpparser.OnlyGrammar(token.Latest))
		if ctx == nil || ctx.EnclosingFQN != "" {
			t.Errorf("line %d follows the class-like and is outside it: %+v", line, ctx)
		}
	}
	if ctx := analyzeText("file:///a.php", src, protocol.Position{Line: 5, Character: 22}, phpparser.OnlyGrammar(token.Latest)); ctx == nil || ctx.EnclosingFQN != `App\Sized` {
		t.Errorf("a line inside the interface is inside it: %+v", ctx)
	}
}

func TestAnalyzeNamespaceOperatorIsNotADeclaration(t *testing.T) {
	source := "<?php\nnamespace App;\nuse App\\Models\\User;\nnamespace\\foo();\nfunction bar() {}\n"
	ctx := analyzeText("file:///ns.php", source, protocol.Position{Line: 4, Character: 10}, phpparser.OnlyGrammar(token.Latest))
	if ctx.File.Namespace != "App" {
		t.Errorf("Namespace after namespace\\foo() = %q, want App", ctx.File.Namespace)
	}
	if len(ctx.File.Uses) != 1 || ctx.File.Uses[0].FullName != "App\\Models\\User" {
		t.Errorf("Uses after namespace\\foo() = %#v, want the User import", ctx.File.Uses)
	}
	if ctx.Scope == nil || ctx.Scope.Kind != ScopeFunction || ctx.Scope.Name != "bar" {
		t.Errorf("Scope = %#v, want function bar", ctx.Scope)
	}
}

func TestAnalyzeCursorAfterAFileLevelArrowFunctionIsInNoScope(t *testing.T) {
	for _, source := range []string{
		"<?php\nmap(fn($x) => $x + 1); $later;\n",
		"<?php\n$double = fn($x) => $x * 2;\n$later;\n",
	} {
		lines := strings.Split(source, "\n")
		inside := protocol.Position{Line: 1, Character: strings.Index(lines[1], "$x ") + 1}
		if ctx := analyzeText("file:///a.php", source, inside, phpparser.OnlyGrammar(token.Latest)); ctx.Scope == nil || ctx.Scope.Kind != ScopeClosure {
			t.Errorf("%q: inside the arrow function, Scope = %#v, want a closure", source, ctx.Scope)
		}
		line := len(lines) - 2
		after := protocol.Position{Line: line, Character: strings.Index(lines[line], "$later") + 2}
		if ctx := analyzeText("file:///a.php", source, after, phpparser.OnlyGrammar(token.Latest)); ctx.Scope != nil {
			t.Errorf("%q: after the arrow function, Scope = %#v, want none", source, ctx.Scope)
		}
	}
}

func TestAnalyzeCursorInsideInterfaceTraitAndEnumMethods(t *testing.T) {
	source := `<?php
namespace App;
interface Shape {
    public function area(int $scale = SCALE);
}
trait Named {
    public function name() { return NAME; }
}
enum Suit {
    case Hearts;
    public function color() { return COLOR; }
}
`
	for _, tc := range []struct{ needle, class, method string }{
		{"SCALE", `App\Shape`, "area"},
		{"NAME", `App\Named`, "name"},
		{"COLOR", `App\Suit`, "color"},
	} {
		ctx := analyzeText("file:///shapes.php", source, positionAfter(t, source, tc.needle), phpparser.OnlyGrammar(token.Latest))
		if ctx.EnclosingFQN != tc.class || ctx.Scope == nil || ctx.Scope.Kind != ScopeMethod || ctx.Scope.ClassFQN != tc.class || ctx.Scope.MethodName != tc.method {
			t.Errorf("at %s: class %q, scope %+v; want %s::%s", tc.needle, ctx.EnclosingFQN, ctx.Scope, tc.class, tc.method)
		}
	}
}

func TestAnalyzeWhileTypingADeclarationsName(t *testing.T) {
	unnamedMethod := "<?php\nnamespace App;\nclass Shop {\n    public function () {\n        return TOTAL;\n    }\n}\n"
	ctx := analyzeText("file:///a.php", unnamedMethod, positionAfter(t, unnamedMethod, "TOTAL"), phpparser.OnlyGrammar(token.Latest))
	if ctx.Scope == nil || ctx.Scope.Kind != ScopeMethod || ctx.Scope.ClassFQN != `App\Shop` || ctx.Scope.MethodName != "" || ctx.Scope.StartLine != 3 {
		t.Errorf("in a method without a name yet: scope %+v, want an unnamed method of App\\Shop starting on line 3", ctx.Scope)
	}

	unnamedInterface := "<?php\nnamespace App;\nfunction make() {\n    interface {\n        const X = LIMIT;\n    }\n}\n"
	ctx = analyzeText("file:///b.php", unnamedInterface, positionAfter(t, unnamedInterface, "LIMIT"), phpparser.OnlyGrammar(token.Latest))
	if ctx.Scope != nil {
		t.Errorf("in an interface without a name yet: scope %+v, want none", ctx.Scope)
	}
}

func TestAnalyzeInString(t *testing.T) {
	src := "<?php\n$a = ['k' => 'req', \"x\"];\n"
	for _, tc := range []struct {
		col  int
		want bool
	}{
		{5, false}, {7, true}, {10, false}, {13, false}, {14, true}, {17, true}, {18, false}, {21, true}, {23, false},
	} {
		ctx := analyzeText("file:///a.php", src, protocol.Position{Line: 1, Character: tc.col}, phpparser.OnlyGrammar(token.Latest))
		if ctx.InString != tc.want {
			t.Errorf("column %d (%q): InString %v, want %v", tc.col, src[6+tc.col:], ctx.InString, tc.want)
		}
	}
}

func TestAnalyzeInStringInterpolated(t *testing.T) {
	for _, tc := range []struct {
		src  string
		want bool
	}{
		{"<?php\n$s = \"a| $name b\";\n", true},
		{"<?php\n$s = \"a $na|me b\";\n", false},
		{"<?php\n$s = \"a $name b|\";\n", true},
		{"<?php\n$s = \"a $name b\";| $t = 1;\n", false},
		{"<?php\n$s = `ls| $dir`;\n", true},
		{"<?php\n$s = <<<EOT\nhel|lo $name\nEOT;\n", true},
		{"<?php\n$s = <<<EOT\nhello $name\nEOT;\n$t| = 1;\n", false},
		{"<?php\n$s = <<<EOT\nhello $name|\nEOT;\n", true},
		{"<?php\n$s = <<<EOT\n|EOT;\n", true},
	} {
		at := strings.IndexByte(tc.src, '|')
		src := tc.src[:at] + tc.src[at+1:]
		pos := protocol.Position{Line: strings.Count(src[:at], "\n"), Character: at - strings.LastIndexByte(src[:at], '\n') - 1}
		ctx := analyzeText("file:///a.php", src, pos, phpparser.OnlyGrammar(token.Latest))
		if ctx == nil || ctx.InString != tc.want {
			t.Errorf("%q: InString %v, want %v", tc.src, ctx != nil && ctx.InString, tc.want)
		}
	}
}

func TestAnalyzeInStringBeforeTheFirstToken(t *testing.T) {
	src := "<p>intro</p>\n<?php echo 'x';\n"
	if ctx := analyzeText("file:///a.php", src, protocol.Position{Line: 0, Character: 4}, phpparser.OnlyGrammar(token.Latest)); ctx != nil && ctx.InString {
		t.Error("inline HTML before the first PHP token is in a string")
	}
	if ctx := analyzeText("file:///a.php", src, protocol.Position{Line: 1, Character: 12}, phpparser.OnlyGrammar(token.Latest)); ctx == nil || !ctx.InString {
		t.Error("the PHP string after it is not in a string")
	}
}

func TestScopeMethodNamesTheClassAndMethodTheCursorIsIn(t *testing.T) {
	src := "<?php\nnamespace App;\nclass Form {\n    public function rules() {\n        return ['a' => 'x'];\n    }\n}\nfunction helper() { return 1; }\n"
	if class, method := analyzeText("file:///a.php", src, protocol.Position{Line: 4, Character: 18}, phpparser.OnlyGrammar(token.Latest)).ScopeMethod(); class != `App\Form` || method != "rules" {
		t.Errorf("in a method: %q %q", class, method)
	}
	if class, method := analyzeText("file:///a.php", src, protocol.Position{Line: 7, Character: 22}, phpparser.OnlyGrammar(token.Latest)).ScopeMethod(); class != "" || method != "" {
		t.Errorf("in a function: %q %q", class, method)
	}
	var none *CursorContext
	if class, method := none.ScopeMethod(); class != "" || method != "" {
		t.Errorf("no context: %q %q", class, method)
	}
}
