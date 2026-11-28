package sourcectx

import (
	"strings"
	"testing"

	"github.com/Tusk-PHP/lsp/internal/parser"
	phpparser "github.com/Tusk-PHP/lsp/internal/php/parser"
	"github.com/Tusk-PHP/lsp/internal/php/token"
	"github.com/Tusk-PHP/lsp/internal/protocol"
	"github.com/Tusk-PHP/lsp/internal/resolve"
	"github.com/Tusk-PHP/lsp/internal/symbols"
)

func TestFunctionCallMarksOnlyANameCalledAsAFunction(t *testing.T) {
	cases := []struct {
		src  string
		want bool
	}{
		{"area|(1);", true},
		{"$x = ar|ea (1);", true},
		{"\\App\\ar|ea(1);", true},
		{"App\\ar|ea(1);", true},
		{"echo area|;", false},
		{"new Ar|ea(1);", false},
		{"new \\App\\Ar|ea(1);", false},
		{"function ar|ea() {}", false},
		{"function &ar|ea() {}", false},
		{"public function &ar|ea() {}", false},
		{"$x = $a & ar|ea(1);", true},
		{"$this->ar|ea();", false},
		{"Room::ar|ea();", false},
		{"#[Ar|ea(1)]\nfunction f() {}", false},
		{"#[Other, Ar|ea([1, 2])]\nfunction f() {}", false},
		{"$a = [ar|ea(1)];", true},
		{"f(ar|ea: 1);", false},
		{"/** ar|ea() */", false},
		{"$x = [f(1)[0], ar|ea(2)];", true},
		{"if (true) { ar|ea(1); }", true},
		{"#[Other([1], f(2)), Ar|ea(1)]\nfunction f() {}", false},
		{"$ar|ea(1);", false},
		{"echo ar|ea", false},
		{"switch ($x) { ca|se (float) $y: }", false},
	}
	for _, tc := range cases {
		t.Run(tc.src, func(t *testing.T) {
			src := "<?php\n" + tc.src + "\n"
			offset := strings.Index(src, "|")
			src = src[:offset] + src[offset+1:]
			line := strings.Count(src[:offset], "\n")
			char := offset - strings.LastIndex(src[:offset], "\n") - 1
			ctx := analyzeText("file:///a.php", src, protocol.Position{Line: line, Character: char}, phpparser.OnlyGrammar(token.Latest))
			if ctx == nil {
				t.Fatal("expected cursor context")
			}
			if ctx.FunctionCall != tc.want {
				t.Fatalf("FunctionCall = %v, want %v (word %q)", ctx.FunctionCall, tc.want, ctx.SymbolText)
			}
		})
	}
}

func TestFunctionCallWithoutTokens(t *testing.T) {
	if isCalled(nil, 4) {
		t.Error("no tokens, no call")
	}
}

func TestCallAtFindsTheCalleeAndArgumentFromTokens(t *testing.T) {
	cases := []struct {
		src      string
		ok       bool
		callee   string
		argument int
		named    string
	}{
		{"area(|", true, "area", 0, ""},
		{"area($a, 'x, y', |", true, "area", 2, ""},
		{"area(f(1, 2), |", true, "area", 1, ""},
		{"area([1, 2, |", true, "area", 0, ""},
		{"area(\n    $a,\n    |", true, "area", 1, ""},
		{"$r->area($a, /* , */ |", true, "area", 1, ""},
		{"area(1); |", false, "", 0, ""},
		{"function () { |", false, "", 0, ""},
		{"area(function () { $x = [1]; }, |", true, "area", 1, ""},
		{"$fn(|", false, "", 0, ""},
		{"|", false, "", 0, ""},
		{"area(height: |", true, "area", 0, "height"},
		{"area(1, height: f(2), width: |", true, "area", 2, "width"},
		{"area(height: [a: 1, |", true, "area", 0, "height"},
		{"area(f(x: 1), |", true, "area", 1, ""},
		{"area(height|", true, "area", 0, ""},
		{"area(Room::|", true, "area", 0, ""},
		{"area($a ? b : |", true, "area", 0, ""},
		{"area(b ? c : |", true, "area", 0, ""},
		{"new static(1, |", true, "static", 1, ""},
		{"static(|", false, "", 0, ""},
		{"area(1, (str|ing) $x", true, "area", 1, ""},
		{"echo \"{$r->area(1, |)}\";", true, "area", 1, ""},
		{"bar(\"{$r->area(|)}\");", true, "area", 0, ""},
		{"bar(\"{$r->area()} |\");", true, "bar", 0, ""},
		{"Room::new(1, |", true, "new", 1, ""},
		{"area(class: |", true, "area", 0, "class"},
	}
	for _, tc := range cases {
		t.Run(tc.src, func(t *testing.T) {
			src := "<?php\n" + tc.src + "\n"
			offset := strings.Index(src, "|")
			src = src[:offset] + src[offset+1:]
			pos := protocol.Position{Line: strings.Count(src[:offset], "\n"), Character: offset - strings.LastIndex(src[:offset], "\n") - 1}
			call, ok := CallAt("file:///a.php", src, pos, phpparser.OnlyGrammar(token.Latest))
			if ok != tc.ok {
				t.Fatalf("ok = %v, want %v", ok, tc.ok)
			}
			if !ok {
				return
			}
			if call.Callee.SymbolText != tc.callee || call.Argument != tc.argument || call.Named != tc.named {
				t.Errorf("callee %q, argument %d, named %q; want %q, %d, %q", call.Callee.SymbolText, call.Argument, call.Named, tc.callee, tc.argument, tc.named)
			}
		})
	}
}

func TestCalledMarksAnyNameFollowedByItsArguments(t *testing.T) {
	for src, want := range map[string]bool{
		"$this->ar|ea();":             true,
		"$this->ar|ea;":               false,
		"Room::ar|ea(1);":             true,
		"ar|ea(1);":                   true,
		"new Ar|ea(1);":               false,
		"function ar|ea() {}":         false,
		"function &ar|ea() {}":        false,
		"public function &ar|ea() {}": false,
		"$a & ar|ea(1);":              true,
		"Room::n|ew();":               true,
		"$this->cl|ass();":            true,
		"$type->en|um();":             true,
		"Room::li|st();":              true,
	} {
		full := "<?php\n" + src + "\n"
		offset := strings.Index(full, "|")
		full = full[:offset] + full[offset+1:]
		pos := protocol.Position{Line: strings.Count(full[:offset], "\n"), Character: offset - strings.LastIndex(full[:offset], "\n") - 1}
		if got := analyzeText("file:///a.php", full, pos, phpparser.OnlyGrammar(token.Latest)).Called; got != want {
			t.Errorf("%s: Called = %v, want %v", src, got, want)
		}
	}
}

func TestMemberAccessReadsTheFormOfTheAccess(t *testing.T) {
	for src, want := range map[string]resolve.MemberAccess{
		"Room::SI|ZE;":    resolve.ConstantAccess,
		"Room::$SI|ZE;":   resolve.PropertyAccess,
		"Room::si|ze();":  resolve.CallAccess,
		"$room->si|ze;":   resolve.PropertyAccess,
		"$room->si|ze();": resolve.CallAccess,
		"$room?->si|ze;":  resolve.PropertyAccess,
	} {
		full := "<?php\n" + src + "\n"
		offset := strings.Index(full, "|")
		full = full[:offset] + full[offset+1:]
		pos := protocol.Position{Line: strings.Count(full[:offset], "\n"), Character: offset - strings.LastIndex(full[:offset], "\n") - 1}
		if got := analyzeText("file:///a.php", full, pos, phpparser.OnlyGrammar(token.Latest)).MemberAccess(); got != want {
			t.Errorf("%s: MemberAccess = %v, want %v", src, got, want)
		}
	}
}

func TestCalledVariableAtFindsOnlyAVariableBeingCalled(t *testing.T) {
	cases := []struct {
		src      string
		name     string
		argument int
	}{
		{"$fn(|", "$fn", 0},
		{"$fn(1, |", "$fn", 1},
		{"$fn([1, 2], f(3), |", "$fn", 2},
		{"$x = $greet('Hi', |)", "$greet", 1},
		{"$obj->$method(|", "", 0},
		{"Foo::$method(|", "", 0},
		{"new $class(|", "", 0},
		{"area(|", "", 0},
		{"(|", "", 0},
		{"$fn(1); |", "", 0},
	}
	for _, tc := range cases {
		cursor := strings.Index(tc.src, "|")
		src := "<?php\n" + tc.src[:cursor] + tc.src[cursor+1:]
		doc := NewDocument("file:///t.php", src, phpparser.OnlyGrammar(token.Latest))
		name, at, argument, ok := doc.CalledVariableAt(protocol.Position{Line: 1, Character: cursor})
		if tc.name == "" {
			if ok {
				t.Errorf("%q: want no called variable, got %s", tc.src, name)
			}
			continue
		}
		if !ok || name != tc.name || argument != tc.argument {
			t.Errorf("%q: got %q argument %d (ok %v), want %q argument %d", tc.src, name, argument, ok, tc.name, tc.argument)
			continue
		}
		if got := doc.Lines()[at.Line][at.Character:]; !strings.HasPrefix(got, tc.name) {
			t.Errorf("%q: position points at %q, want the variable", tc.src, got)
		}
	}
}

func TestCalledReadsTheCodeInsideAString(t *testing.T) {
	for _, tc := range []struct {
		src  string
		want bool
	}{
		{"echo \"{$r->ar|ea()}\";", true},
		{"echo \"{$r->ar|ea}()\";", false},
		{"echo \"$r->ar|ea()\";", false},
		{"echo <<<EOT\n  x\n  {$r->ar|ea(1)}\n  EOT;", true},
		{"echo \"ar|ea()\";", false},
	} {
		src := "<?php\n" + tc.src + "\n"
		offset := strings.Index(src, "|")
		src = src[:offset] + src[offset+1:]
		pos := protocol.Position{Line: strings.Count(src[:offset], "\n"), Character: offset - strings.LastIndex(src[:offset], "\n") - 1}
		if ctx := Analyze(symbols.NewIndex(), "file:///a.php", src, pos); ctx == nil || ctx.Called != tc.want {
			t.Errorf("%q: Called = %v, want %v", tc.src, ctx != nil && ctx.Called, tc.want)
		}
	}
}

func TestCallAtFindsANamedCallee(t *testing.T) {
	src := "<?php\narea(1, f(2), "
	call, ok := CallAt("file:///t.php", src, protocol.Position{Line: 1, Character: len("area(1, f(2), ")}, phpparser.OnlyGrammar(token.Latest))
	if !ok || call.Callee == nil || call.Argument != 2 {
		t.Fatalf("got %+v ok %v, want area's third argument", call, ok)
	}
	if _, ok := CallAt("file:///t.php", "<?php\n$fn(1, ", protocol.Position{Line: 1, Character: len("$fn(1, ")}, phpparser.OnlyGrammar(token.Latest)); ok {
		t.Error("a variable being called has no named callee")
	}
	if _, ok := CallAt("file:///t.php", "(", protocol.Position{Line: 0, Character: 1}, phpparser.OnlyGrammar(token.Latest)); ok {
		t.Error("a parenthesis with nothing before it is no call")
	}
}

func TestCallAtFindsAnAnonymousClassBeingConstructed(t *testing.T) {
	for _, src := range []string{"<?php\n$x = new class(1, ", "<?php\n$x = new readonly class(1, "} {
		pos := protocol.Position{Line: 1, Character: len(src) - len("<?php\n")}
		src += ") {};\n"
		call, ok := CallAt("file:///t.php", src, pos, phpparser.OnlyGrammar(token.Latest))
		if !ok || call.Callee != nil || !parser.IsAnonymousClass(call.AnonymousClass) || call.Argument != 1 {
			t.Errorf("%q: got %+v ok %v, want the anonymous class's second argument", src, call, ok)
		}
	}
}

func TestDeclaredMarksTheNameAFunctionOrMethodDeclares(t *testing.T) {
	cases := []struct {
		src  string
		want bool
	}{
		{"function ar|ea() {}", true},
		{"function &ar|ea() {}", true},
		{"class R { public function co|unt(): int { return 0; } }", true},
		{"class R { abstract protected static function re|set(); }", true},
		{"ar|ea(1);", false},
		{"$this->ar|ea();", false},
		{"new Ar|ea();", false},
		{"$f = function () use ($ar|ea) {};", false},
		{"/** function ar|ea() */", false},
		{"echo \"function {$f->ar|ea()}\";", false},
		{"echo <<<TXT\nfunction {$f->ar|ea()}\nTXT;", false},
		{"class R { public function en|um() {} }", true},
		{"class R { public function li|st() {} }", true},
		{"use function App\\ar|ea;", false},
	}
	for _, tc := range cases {
		t.Run(tc.src, func(t *testing.T) {
			src := "<?php\n" + tc.src + "\n"
			offset := strings.Index(src, "|")
			src = src[:offset] + src[offset+1:]
			line := strings.Count(src[:offset], "\n")
			char := offset - strings.LastIndex(src[:offset], "\n") - 1
			ctx := analyzeText("file:///a.php", src, protocol.Position{Line: line, Character: char}, phpparser.OnlyGrammar(token.Latest))
			if ctx == nil {
				t.Fatal("expected cursor context")
			}
			if ctx.Declared != tc.want {
				t.Errorf("Declared = %v, want %v", ctx.Declared, tc.want)
			}
		})
	}
}

func TestCalledReadsAStringOverSeveralLines(t *testing.T) {
	for _, tc := range []struct {
		src  string
		want bool
	}{
		{"echo \"ab\ncd {$r->ar|ea()}\";", true},
		{"echo \"ab {$r->ar|ea()}\ncd\";", true},
		{"echo \"ab\ncd ar|ea()\";", false},
		{"echo 'ab\ncd ar|ea()';", false},
	} {
		src := "<?php\n" + tc.src + "\n"
		offset := strings.Index(src, "|")
		src = src[:offset] + src[offset+1:]
		pos := protocol.Position{Line: strings.Count(src[:offset], "\n"), Character: offset - strings.LastIndex(src[:offset], "\n") - 1}
		if ctx := Analyze(symbols.NewIndex(), "file:///a.php", src, pos); ctx == nil || ctx.Called != tc.want {
			t.Errorf("%q: Called = %v, want %v", tc.src, ctx != nil && ctx.Called, tc.want)
		}
	}
}

func TestStringArgumentAtReadsTheStringAndItsCallFromTokens(t *testing.T) {
	cases := []struct {
		src      string
		ok       bool
		callee   string
		class    string
		argument int
		text     string
		partial  string
	}{
		{"env('APP_|')", true, "env", "", 0, "APP_", "APP_"},
		{"env('APP_|", true, "env", "", 0, "APP_", "APP_"},
		{"env(\"AP|P_NAME\", 'x')", true, "env", "", 0, "APP_NAME", "AP"},
		{"env('|')", true, "env", "", 0, "", ""},
		{"\\env('A|')", true, "\\env", "", 0, "A", "A"},
		{"Env::get('A|')", true, "get", "Env", 0, "A", "A"},
		{"return \\Illuminate\\Support\\Env::get('A|');", true, "get", "\\Illuminate\\Support\\Env", 0, "A", "A"},
		{"$x->get('A|')", true, "get", "", 0, "A", "A"},
		{"env('A', 'de|f')", true, "env", "", 1, "def", "de"},
		{"env(['A|'])", false, "", "", 0, "", ""},
		{"env('A' . 'B|')", false, "", "", 0, "", ""},
		{"env|('A')", false, "", "", 0, "", ""},
		{"env('A')|", false, "", "", 0, "", ""},
		{"$a = 'A|';", false, "", "", 0, "", ""},
		{"$a = ('A|');", false, "", "", 0, "", ""},
		{"$o::make('A|')", true, "make", "", 0, "A", "A"},
	}
	for _, tc := range cases {
		t.Run(tc.src, func(t *testing.T) {
			src := "<?php\n" + tc.src + "\n"
			offset := strings.Index(src, "|")
			src = src[:offset] + src[offset+1:]
			pos := protocol.Position{Line: strings.Count(src[:offset], "\n"), Character: offset - strings.LastIndex(src[:offset], "\n") - 1}
			arg, ok := NewDocument("file:///a.php", src, phpparser.OnlyGrammar(token.Latest)).StringArgumentAt(pos)
			if ok != tc.ok {
				t.Fatalf("ok = %v, want %v", ok, tc.ok)
			}
			if !ok {
				return
			}
			if arg.Callee.SymbolText != tc.callee || arg.Class != tc.class || arg.Argument != tc.argument || arg.Text != tc.text || arg.Partial != tc.partial {
				t.Errorf("got callee %q class %q argument %d text %q partial %q; want %q %q %d %q %q",
					arg.Callee.SymbolText, arg.Class, arg.Argument, arg.Text, arg.Partial, tc.callee, tc.class, tc.argument, tc.text, tc.partial)
			}
			if arg.Content.Start.Line != pos.Line || arg.Content.End.Character-arg.Content.Start.Character != len(tc.text) {
				t.Errorf("content range %+v does not cover %q", arg.Content, tc.text)
			}
		})
	}
}

func TestStringArgumentAtPastTheLastToken(t *testing.T) {
	if _, ok := NewDocument("file:///a.php", "<?php\nenv('A');", phpparser.OnlyGrammar(token.Latest)).StringArgumentAt(protocol.Position{Line: 5}); ok {
		t.Error("a position past the end of the file is in a string argument")
	}
}

func TestStringArgumentCalledNamesTheFunctionOrTheStaticMethod(t *testing.T) {
	idx := symbols.NewIndex()
	idx.IndexFile("file:///helpers.php", "<?php\nnamespace App;\nfunction setting($k) {}\n")
	src := "<?php\nnamespace App;\nuse Illuminate\\Support\\Facades\\Config;\nenv('A');\nsetting('B');\nConfig::get('C');\n$repo->get('D');\n"
	doc := NewDocument("file:///a.php", src, phpparser.OnlyGrammar(token.Latest))
	for _, c := range []struct {
		needle, function, class, method string
	}{
		{"'A", "env", "", ""},
		{"'B", "App\\setting", "", ""},
		{"'C", "", "Illuminate\\Support\\Facades\\Config", "get"},
		{"'D", "", "", ""},
	} {
		offset := strings.Index(src, c.needle) + 1
		pos := protocol.Position{Line: strings.Count(src[:offset], "\n"), Character: offset - strings.LastIndex(src[:offset], "\n") - 1}
		arg, ok := doc.StringArgumentAt(pos)
		if !ok {
			t.Fatalf("%s: not a string argument", c.needle)
		}
		if function, class, method := arg.Called(idx); function != c.function || class != c.class || method != c.method {
			t.Errorf("%s: Called = %q %q %q, want %q %q %q", c.needle, function, class, method, c.function, c.class, c.method)
		}
	}
}
