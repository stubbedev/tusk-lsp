package laravel

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Tusk-PHP/lsp/internal/parser"
	"github.com/Tusk-PHP/lsp/internal/php/ast"
	"github.com/Tusk-PHP/lsp/internal/php/lexer"
	phpparser "github.com/Tusk-PHP/lsp/internal/php/parser"
	"github.com/Tusk-PHP/lsp/internal/php/token"
	"github.com/Tusk-PHP/lsp/internal/resolve"
	"github.com/Tusk-PHP/lsp/internal/symbols"
	"github.com/Tusk-PHP/lsp/internal/textpos"
)

const validatesAttributesSource = `<?php
namespace Illuminate\Validation\Concerns;

trait ValidatesAttributes
{
    /**
     * Validate that a required attribute exists.
     */
    public function validateRequired($attribute, $value) { return true; }

    /**
     * Validate that an attribute exists when another attribute has a given value.
     *
     * @param  mixed  $parameters
     */
    public function validateRequiredIf($attribute, $value, $parameters)
    {
        $this->requireParameterCount(2, $parameters, 'required_if');
        return true;
    }

    public function validateMax($attribute, $value, $parameters)
    {
        $this->requireParameterCount(1, $parameters, 'max');
        return true;
    }

    public function validateIn($attribute, $value, $parameters) { return true; }

    public function validateMacAddress($attribute, $value) { return true; }

    /** "Break" on first validation fail. */
    public function validateBail() { return true; }

    public function requireParameterCount($count, $parameters, $rule) {}
}
`

const validationProvider = `<?php

namespace App\Providers;

use Illuminate\Support\Facades\Validator;
use Illuminate\Support\ServiceProvider;

class AppServiceProvider extends ServiceProvider
{
    public function boot(): void
    {
        Validator::extend('phone_number', fn () => true);
        Validator::extendImplicit('Postcode', fn () => true);
        $this->app['validator']->extend('iban', fn () => true);
        app('validator')->extendDependent('greater_than_field', fn () => true);
        $this->app->extend(Foo::class, fn ($foo) => $foo);
        Cache::extend('mongo', fn () => null);
        Validator::extend($name, fn () => true);
    }
}
`

func TestValidationRuleKey(t *testing.T) {
	for _, same := range [][2]string{
		{"required_if", "requiredIf"},
		{"required_if", " Required-If "},
		{"mac_address", "MacAddress"},
	} {
		if ValidationRuleKey(same[0]) != ValidationRuleKey(same[1]) {
			t.Errorf("%q and %q are the same rule", same[0], same[1])
		}
	}
	if ValidationRuleKey("required") == ValidationRuleKey("required_if") {
		t.Error("required is not required_if")
	}
}

func TestSnake(t *testing.T) {
	for in, want := range map[string]string{
		"MacAddress": "mac_address", "Ipv4": "ipv4", "RequiredIf": "required_if", "Max": "max",
		"FullName": "full_name", "ID": "i_d", "BlogPost": "blog_post", "Category": "category", "ÄrgerLog": "ärger_log",
	} {
		if got := Snake(in); got != want {
			t.Errorf("Snake(%q) = %q, want %q", in, got, want)
		}
	}
}

func extensionNames(e *ValidationExtensions) string {
	regs := e.snapshot().rules
	names := make([]string, 0, len(regs))
	for _, r := range regs {
		names = append(names, r.Name)
	}
	return strings.Join(slices.Sorted(slices.Values(names)), " ")
}

func TestValidationExtensions(t *testing.T) {
	e := NewValidationExtensions(latestGrammar)
	e.IndexFile("file:///app/Providers/AppServiceProvider.php", validationProvider)
	if got := extensionNames(e); got != "Postcode greater_than_field iban phone_number" {
		t.Errorf("validation rules: %q", got)
	}
	regs := e.snapshot().rules
	for _, reg := range regs {
		if reg.Name == "phone_number" && (reg.Line != 11 || reg.URI != "file:///app/Providers/AppServiceProvider.php") {
			t.Errorf("phone_number registered at %+v", reg)
		}
	}

	e.IndexFile("file:///bootstrap/app.php", "<?php\nuse Illuminate\\Support\\Facades\\Validator as V;\nV::extend('slug', fn () => true);\n\\Illuminate\\Support\\Facades\\Validator::extendImplicit('vat_id', fn () => true);\n")
	if got := extensionNames(e); got != "Postcode greater_than_field iban phone_number slug vat_id" {
		t.Errorf("rules registered anywhere count: %q", got)
	}

	before := e.currentVersion()
	e.IndexFile("file:///bootstrap/app.php", "<?php\nuse Illuminate\\Support\\Facades\\Validator as V;\nV::extend('slug', fn () => true);\n\\Illuminate\\Support\\Facades\\Validator::extendImplicit('vat_id', fn () => true);\n")
	if e.currentVersion() != before {
		t.Error("indexing a file again unchanged keeps the catalog")
	}
	e.IndexFile("file:///bootstrap/app.php", "<?php\nValidator::extend('isbn', fn () => true);\n")
	if got := extensionNames(e); got != "Postcode greater_than_field iban isbn phone_number" || e.currentVersion() == before {
		t.Errorf("a file's rules are replaced when it changes: %q", got)
	}
	e.IndexFile("file:///bootstrap/app.php", "")
	if got := extensionNames(e); got != "Postcode greater_than_field iban phone_number" {
		t.Errorf("a removed file's rules go: %q", got)
	}

	e.IndexFile("file:///app/Other.php", `<?php
namespace App;
class Other
{
    public function boot($manager)
    {
        Validator::extend('in_namespace', fn () => true);
        $manager->extend('driver', fn () => null);
        // Validator::extend('commented', fn () => true);
        $x = "Validator::extend('in_a_string')";
    }
}
`)
	if got := extensionNames(e); got != "Postcode greater_than_field iban phone_number" {
		t.Errorf("App\\Validator, managers, comments and strings register nothing: %q", got)
	}
	e.IndexFile("file:///app/More.php", `<?php
use Illuminate\Support\Facades\{Validator};
use Illuminate\Support;
use function Illuminate\Support\Facades\extend;
app('validator')->extend('from_app', fn () => true); Validator::extend('grouped', fn () => true);
Support\Facades\Validator::extendDependent('qualified', fn () => true);
Validator::extend();
Validator::{$method}('dynamic', fn () => true);
Str::upper('extend');
app('other')->extend('not_validator', fn () => true);
config('validator')->extend('not_app', fn () => true);
`)
	if got := extensionNames(e); got != "Postcode from_app greater_than_field grouped iban phone_number qualified" {
		t.Errorf("app('validator'), a grouped use and a name qualified through a use register: %q", got)
	}
	regs = e.snapshot().rules
	var more []string
	for _, reg := range regs {
		if reg.URI == "file:///app/More.php" {
			more = append(more, reg.Name)
		}
	}
	if want := "from_app grouped qualified"; strings.Join(more, " ") != want {
		t.Errorf("a file's rules are in order of line and column: %q, want %q", strings.Join(more, " "), want)
	}
	e.IndexFile("file:///app/Text.php", "<?php\n$word = 'extend';\n")
	if got := extensionNames(e); !strings.Contains(got, "qualified") || strings.Count(got, " ") != 6 {
		t.Errorf("a file that only says extend in a string registers nothing: %q", got)
	}

	var none *ValidationExtensions
	none.IndexFile("file:///x.php", validationProvider)
	if snap := none.snapshot(); snap.version != 0 || snap.rules != nil || snap.possible != nil || snap.incomplete || none.currentVersion() != 0 {
		t.Error("a nil set has nothing")
	}
}

func validationFixture(t *testing.T) *ValidationRules {
	t.Helper()
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"composer.json":                        `{"autoload": {"psr-4": {"App\\": "app/"}}}`,
		"app/Providers/AppServiceProvider.php": validationProvider,
		"vendor/laravel/framework/src/Illuminate/Validation/Concerns/ValidatesAttributes.php": validatesAttributesSource,
	})
	idx := symbols.NewIndex()
	trait := filepath.Join(root, "vendor/laravel/framework/src/Illuminate/Validation/Concerns/ValidatesAttributes.php")
	idx.IndexFileWithSource(symbols.PathToURI(trait), validatesAttributesSource, symbols.SourceVendor)
	idx.MarkReady()
	read := func(uri string) string {
		text, err := symbols.ReadURIText(uri)
		if err != nil {
			t.Fatalf("read %s: %v", uri, err)
		}
		return text
	}
	ext := NewValidationExtensions(idx.GrammarOf)
	ext.IndexFile(symbols.PathToURI(filepath.Join(root, "app/Providers/AppServiceProvider.php")), validationProvider)
	return NewValidationRules(idx, ext, read)
}

func TestValidationRulesCatalog(t *testing.T) {
	v := validationFixture(t)
	var names []string
	for _, r := range v.All() {
		names = append(names, r.Name)
	}
	want := "Postcode bail greater_than_field iban in mac_address max phone_number required required_if"
	if got := strings.Join(names, " "); got != want {
		t.Errorf("rules:\n got %q\nwant %q", got, want)
	}
	ri, ok := v.Lookup("requiredIf")
	if !ok || ri.Name != "required_if" || ri.Required != 2 || !ri.TakesParameters ||
		ri.Signature() != "required_if:anotherfield,value,…" ||
		ri.Description() != "Validate that an attribute exists when another attribute has a given value." {
		t.Errorf("required_if: %+v", ri)
	}
	if r, _ := v.Lookup("required"); r.TakesParameters || r.Signature() != "required" || r.Required != 0 {
		t.Errorf("required: %+v", r)
	}
	if r, _ := v.Lookup("in"); r.Required != 0 || r.Signature() != "in:value,…" {
		t.Errorf("in: %+v", r)
	}
	if r, _ := v.Lookup("phone_number"); r.Registered == nil || r.Description() != "Custom rule, registered in AppServiceProvider.php:12" {
		t.Errorf("phone_number: %+v", r)
	}
	if _, ok := v.Lookup("requierd"); ok {
		t.Error("requierd is no rule")
	}
	if first, second := v.All(), v.All(); &first[0] != &second[0] {
		t.Error("the catalog is read once until its sources change")
	}
}

func TestValidationRulesCatalogFollowsTheTrait(t *testing.T) {
	v := validationFixture(t)
	if _, ok := v.Lookup("max"); !ok {
		t.Fatal("max")
	}
	trait := v.index.Lookup(validatesAttributes)
	v.index.IndexFileWithSource(trait.URI, strings.Replace(validatesAttributesSource, "validateMax(", "validateMaximum(", 1), symbols.SourceVendor)
	if _, ok := v.Lookup("max"); ok {
		t.Error("max is gone once the trait is indexed again")
	}
	if _, ok := v.Lookup("maximum"); !ok {
		t.Error("maximum comes with it")
	}
}

type ruleFixture struct {
	classes map[string]string
	exprs   map[string]string
	parents map[string][]string
}

func (f ruleFixture) syntax(src string) ValidationSyntax {
	return ValidationSyntax{
		ClassName: func(name string) string {
			if fqn, ok := f.classes[name]; ok {
				return fqn
			}
			return strings.TrimPrefix(name, `\`)
		},
		ExprClass: func(e ast.Expr) string { b := e.Bounds(); return f.exprs[src[b.Start:b.End]] },
		IsSubtype: func(child, parent string) bool {
			if child == parent {
				return true
			}
			for _, p := range f.parents[child] {
				if p == parent {
					return true
				}
			}
			return false
		},
	}
}

var rulesFixture = ruleFixture{
	classes: map[string]string{
		"Validator":   validatorFacade,
		"FormRequest": formRequest,
		"Request":     httpRequest,
		"Unrelated":   `App\Unrelated`,
	},
	exprs: map[string]string{
		"$request":  httpRequest,
		"request()": httpRequest,
		"$this":     `App\Http\Controllers\Controller`,
		"$other":    `App\Service`,
	},
	parents: map[string][]string{
		`App\Http\Controllers\Controller`: {validatesRequests},
	},
}

func ruleStrings(t *testing.T, src string) []string {
	t.Helper()
	var out []string
	ValidationRuleStrings(src, phpparser.Parse(src, token.Latest), rulesFixture.syntax(src), func(r RuleString) {
		var segs []string
		for _, s := range r.Segments(src) {
			segs = append(segs, s.Name(src)+"["+src[s.NameEnd:s.End]+"]")
		}
		form := "array"
		if r.Piped {
			form = "piped"
		}
		out = append(out, form+":"+strings.Join(segs, ","))
	})
	return out
}

func TestValidationRuleStringsInEachCallForm(t *testing.T) {
	for name, tc := range map[string]struct{ src, want string }{
		"request validate": {`$request->validate(['a' => 'required|max:255', 'b' => ['in:x,y', 'nullable']], ['a.required' => 'Needed']);`,
			"piped:required[],max[:255] | array:in[:x,y] | array:nullable[]"},
		"request helper":     {`request()->validate(['a' => 'email']);`, "piped:email[]"},
		"validateWithBag":    {`$request->validateWithBag('bag', ['a' => 'string']);`, "piped:string[]"},
		"controller":         {`$this->validate($request, ['a' => 'integer'], ['a.integer' => 'Whole numbers']);`, "piped:integer[]"},
		"controller bag":     {`$this->validateWithBag('bag', $request, ['a' => 'date']);`, "piped:date[]"},
		"named rules":        {`$this->validate(request: $request, rules: ['a' => 'url']);`, "piped:url[]"},
		"validator facade":   {`Validator::make($data, ['a' => 'required_if:b,1']);`, "piped:required_if[:b,1]"},
		"validator validate": {`\Illuminate\Support\Facades\Validator::validate($data, ['a' => 'size:2']);`, "piped:size[:2]"},
		"validator helper":   {`validator($data, ['a' => 'uuid']);`, "piped:uuid[]"},
		"regex in array":     {`$request->validate(['a' => ['regex:/^(a|b)$/', 'required']]);`, "array:regex[:/^(a|b)$/] | array:required[]"},
		"regex piped":        {`$request->validate(['a' => 'regex:/^(a|b)$/']);`, "piped:regex[:/^(a],b)$/[]"},
		"other receiver":     {`$other->validate(['a' => 'nope']);`, ""},
		"unknown receiver":   {`$unknown->validate(['a' => 'nope']);`, ""},
		"other facade":       {`Unrelated::make($data, ['a' => 'nope']);`, ""},
		"dynamic":            {`$request->validate(['a' => 'required|' . $max, 'b' => "max:$n", 'c' => $rules, ...$more]);`, ""},
		"rules variable":     {`$request->validate($rules, ['a' => 'Message']);`, ""},
		"list is no rules":   {`$request->validate(['required']);`, ""},
		"dynamic method":     {`$request->{$method}(['a' => 'nope']);`, ""},
		"no arguments":       {`$request->validate();`, ""},
		"dynamic class":      {`$validator::make($data, ['a' => 'nope']);`, ""},
		"dynamic static":     {`Validator::{$method}($data, ['a' => 'nope']);`, ""},
		"other static":       {`Validator::extend('a', ['a' => 'nope']);`, ""},
		"unpacked arguments": {`$request->validate(...$arguments);`, ""},
		"keyed and unpacked": {`$request->validate(['a' => ['k' => 'nope', ...$more, 'required']]);`, "array:required[]"},
		"binary string":      {`$request->validate(['a' => b'nope', 'b' => B'nope']);`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			got := strings.Join(ruleStrings(t, "<?php\n"+tc.src), " | ")
			if got != tc.want {
				t.Errorf("got  %q\nwant %q", got, tc.want)
			}
		})
	}
}

func TestValidationRuleStringsInFormRequestRules(t *testing.T) {
	src := `<?php
class StorePost extends FormRequest
{
    public function rules(): array
    {
        $messages = fn () => ['x' => 'not a rule'];
        if ($this->isMethod('post')) {
            return ['title' => 'required|string'];
        }
        return ['title' => ['sometimes']];
    }

    public function messages(): array
    {
        return ['title.required' => 'A title'];
    }
}

class NotARequest extends Unrelated
{
    public function rules(): array
    {
        return ['title' => 'nope'];
    }
}
`
	got := strings.Join(ruleStrings(t, src), " | ")
	if want := "piped:required[],string[] | array:sometimes[]"; got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

func TestValidationRuleAt(t *testing.T) {
	src := "<?php\n$request->validate(['a' => 'required|max:255', 'b' => ['nullable']]);"
	file := phpparser.Parse(src, token.Latest)
	syn := rulesFixture.syntax(src)
	for _, tc := range []struct {
		at   string
		want string
		ok   bool
	}{
		{"'required", "required", true},
		{"'requ", "required", true},
		{"required|", "max", true},
		{"max:2", "max", true},
		{"['nullable", "nullable", true},
		{"'a'", "", false},
		{"validate", "", false},
	} {
		offset := strings.Index(src, tc.at) + len(tc.at)
		_, seg, ok := ValidationRuleAt(src, file, syn, uint32(offset))
		if ok != tc.ok || (ok && seg.Name(src) != tc.want) {
			t.Errorf("after %q: %q %v, want %q %v", tc.at, seg.Name(src), ok, tc.want, tc.ok)
		}
	}
}

func TestMayValidate(t *testing.T) {
	for src, want := range map[string]bool{
		"<?php $request->validate([]);":          true,
		"<?php function rules() {}":              true,
		"<?php protected $rules = ['a' => 'x'];": true,
		"<?php Validator::make($a, $b);":         true,
		"<?php $x = 'validate'; // validate":     false,
		"<?php $user->save(['name' => 'x|y']);":  false,
	} {
		if got := MayValidate(lexer.LexSource(src, token.Latest), src); got != want {
			t.Errorf("MayValidate(%q) = %v", src, got)
		}
	}
}

const oddValidatesAttributesSource = `<?php
namespace Illuminate\Validation\Concerns;

trait ValidatesAttributes
{
    public function validateRequired($attribute, $value) { return true; }

    public function validateStartsWithFoo($attribute, $value, $parameters)
    {
        $this->{$check}(1, $parameters, 'starts_with_foo');
        $this->requireParameterCount($count, $parameters, 'starts_with_foo');
        $this->requireParameterCount(1, $parameters, $rule);
        return true;
    }

    public function requireParameterCount($count, $parameters, $rule) {}
}
`

func validationRulesFrom(t *testing.T, traitSource string, read func(string) string, extensions map[string]string) *ValidationRules {
	t.Helper()
	idx := symbols.NewIndex()
	idx.IndexFileWithSource("file:///vendor/laravel/framework/src/Illuminate/Validation/Concerns/ValidatesAttributes.php", traitSource, symbols.SourceVendor)
	idx.MarkReady()
	ext := NewValidationExtensions(idx.GrammarOf)
	for uri, src := range extensions {
		ext.IndexFile(uri, src)
	}
	return NewValidationRules(idx, ext, read)
}

func TestValidationRulesCatalogReadsWhatItCan(t *testing.T) {
	v := validationRulesFrom(t, oddValidatesAttributesSource, func(string) string { return oddValidatesAttributesSource }, map[string]string{
		"file:///app/Providers/AppServiceProvider.php": "<?php\nValidator::extend('Required', fn () => true);\nValidator::extend('slug', fn () => true);\n",
	})
	var names []string
	for _, r := range v.All() {
		names = append(names, r.Name)
	}
	if got := strings.Join(names, " "); got != "required slug starts_with_foo" {
		t.Errorf("rules = %q: a custom rule named like a built-in one is the built-in", got)
	}
	if r, _ := v.Lookup("starts_with_foo"); !r.TakesParameters || r.Required != 0 || r.Signature() != "starts_with_foo:…" {
		t.Errorf("a rule whose parameter count isn't a literal call: %+v, signature %q", r, r.Signature())
	}

	unread := validationRulesFrom(t, oddValidatesAttributesSource, func(string) string { return "" }, nil)
	if r, ok := unread.Lookup("starts_with_foo"); !ok || r.Required != 0 {
		t.Errorf("a trait whose source can't be read still gives its rules, without counts: %+v %v", r, ok)
	}
}

const validationControllerSource = `<?php
use Illuminate\Http\Request;
use Illuminate\Support\Facades\Validator;

class StoreController
{
    public function store(Request $request)
    {
        $request->validate(['a' => 'required|max:5']);
        Validator::make([], ['b' => 'email']);
    }
}
`

func validationSyntaxOfController(t *testing.T) ValidationSyntax {
	t.Helper()
	idx := symbols.NewIndex()
	idx.IndexFile("file:///vendor/Request.php", "<?php\nnamespace Illuminate\\Http;\nclass Request {}\n")
	idx.IndexFile("file:///app/StoreController.php", validationControllerSource)
	return ValidationSyntaxOf(idx, resolve.NewResolver(idx), parser.ParseFile(validationControllerSource, token.Latest))
}

func TestValidationSyntaxOfReadsTheFilesNamesAndTypes(t *testing.T) {
	src := validationControllerSource
	var got []string
	ValidationRuleStrings(src, phpparser.Parse(src, token.Latest), validationSyntaxOfController(t), func(r RuleString) {
		got = append(got, src[r.Start:r.End])
	})
	if want := []string{"required|max:5", "email"}; !slices.Equal(got, want) {
		t.Errorf("rule strings = %q, want %q: $request typed from its parameter, Validator from its use", got, want)
	}
}

func TestValidationRuleSlotAt(t *testing.T) {
	src := validationControllerSource
	syn := validationSyntaxOfController(t)
	tree := phpparser.Parse(src, token.Latest)
	pos := func(needle string, offset int) textpos.Position {
		i := strings.Index(src, needle) + offset
		return textpos.Position{Line: strings.Count(src[:i], "\n"), Character: i - strings.LastIndex(src[:i], "\n") - 1}
	}
	slot, ok := ValidationRuleSlotAt(src, tree, pos("required|", 3), syn)
	if !ok || slot.Name != "required" || slot.Typed != "req" || !slot.InName || slot.HasParameters || slot.TypedRange.End != pos("required|", 3) || slot.NameRange.Start != pos("required|", 0) {
		t.Errorf("in the name: %+v %v", slot, ok)
	}
	slot, ok = ValidationRuleSlotAt(src, tree, pos("max:5", 5), syn)
	if !ok || slot.Name != "max" || slot.InName || !slot.HasParameters || slot.Typed != "" {
		t.Errorf("in the parameters: %+v %v", slot, ok)
	}
	for name, at := range map[string]textpos.Position{
		"outside a rule string": pos("Validator::make", 3),
		"a line past the end":   {Line: 99},
		"a column past the end": {Line: strings.Count(src, "\n"), Character: 10},
		"a negative line":       {Line: -1},
	} {
		if slot, ok := ValidationRuleSlotAt(src, tree, at, syn); ok {
			t.Errorf("%s: %+v", name, slot)
		}
	}
}

func TestValidationExtensionsReadEachFileInItsGrammar(t *testing.T) {
	src := "<?php\n#[Foo] Illuminate\\Support\\Facades\\Validator::extend('attributed', fn () => true);\nIlluminate\\Support\\Facades\\Validator::extend('plain', fn () => true);\n"
	e := NewValidationExtensions(func(uri string) phpparser.GrammarRange {
		if uri == "file:///php74.php" {
			return phpparser.OnlyGrammar(token.PHP74)
		}
		return phpparser.OnlyGrammar(token.Latest)
	})
	e.IndexFile("file:///php74.php", src)
	if got := extensionNames(e); got != "plain" {
		t.Errorf("in PHP 7.4 `#[` starts a comment: %q", got)
	}
}

func TestKeyedTellsARulesArrayFromAFieldsRules(t *testing.T) {
	for src, want := range map[string]bool{
		"<?php ['name' => 'required'];":          true,
		"<?php ['required', 'name' => 'max:5'];": true,
		"<?php ['required', 'max:5'];":           false,
		"<?php [];":                              false,
	} {
		var array *ast.Array
		ast.Walk(phpparser.Parse(src, token.Latest), func(n ast.Node) bool {
			if a, ok := n.(*ast.Array); ok && array == nil {
				array = a
			}
			return array == nil
		})
		if array == nil || keyed(array) != want {
			t.Errorf("%s: keyed %v, want %v", src, array != nil && keyed(array), want)
		}
	}
}

func TestValidationExtensionsUnread(t *testing.T) {
	e := NewValidationExtensions(latestGrammar)
	unread := func() bool { return e.snapshot().incomplete }
	for name, src := range map[string]string{
		"computed name":       "<?php\nIlluminate\\Support\\Facades\\Validator::extend($name, fn () => true);\n",
		"custom validator":    "<?php\nIlluminate\\Support\\Facades\\Validator::resolver(fn () => null);\n",
		"resolving callback":  "<?php\n$app->resolving('validator', fn ($v) => $v->extend('x', fn () => true));\n",
		"after resolving":     "<?php\nuse Illuminate\\Contracts\\Validation\\Factory;\n$this->app->afterResolving(Factory::class, fn ($v) => null);\n",
		"validator->resolver": "<?php\napp('validator')->resolver(fn () => null);\n",
		"container extend":    "<?php\n$this->app->extend('validator', fn ($v) => $v);\n",
		"extend of Factory":   "<?php\nuse Illuminate\\Contracts\\Validation\\Factory;\napp()->extend(Factory::class, fn ($v) => $v);\n",
		"App::extend":         "<?php\nApp::extend('validator', fn ($v) => $v);\n",
	} {
		e.IndexFile("file:///x.php", src)
		if !unread() {
			t.Errorf("%s: the file's rules can't be read", name)
		}
		e.IndexFile("file:///x.php", "")
		if unread() {
			t.Errorf("%s: removing the file forgets it", name)
		}
	}
	e.IndexFile("file:///y.php", "<?php\n$app->resolving(Foo::class, fn () => null);\nCache::resolver(fn () => null);\n$app->resolving();\n$app->resolving(Factory::NAME, fn () => null);\n$app->resolving($name::class, fn () => null);\n$factory::extend('x', fn () => true);\n")
	if unread() {
		t.Error("other services' callbacks register no rules")
	}
	if rules := e.snapshot().rules; len(rules) != 0 {
		t.Errorf("an extend() on a class held in a variable isn't the Validator's: %+v", rules)
	}
}

const ruleParserSource = `<?php
namespace Illuminate\Validation;
class ValidationRuleParser
{
    public static function parse($rule) { return match ($rule) { 'X' => 'Required' }; }

    protected static function normalizeRule($rule)
    {
        return match ($rule) {
            'Int' => 'Integer',
            $short, 'Req' => 'Required',
            'Gone' => 'Missing',
            default => $rule,
        };
    }

    abstract protected static function declared($rule);
}
`

func TestValidationRulesCompleteOnlyWhenEveryRuleIsKnownAndExpandShortNames(t *testing.T) {
	trait := `<?php
namespace Illuminate\Validation\Concerns;
trait ValidatesAttributes
{
    public function validateRequired($attribute, $value) {}
    public function validateInteger($attribute, $value) {}
}
`
	sources := map[string]string{
		"file:///vendor/ValidatesAttributes.php":  trait,
		"file:///vendor/ValidationRuleParser.php": ruleParserSource,
	}
	idx := symbols.NewIndex()
	for uri, src := range sources {
		idx.IndexFileWithSource(uri, src, symbols.SourceVendor)
	}
	ext := NewValidationExtensions(idx.GrammarOf)
	v := NewValidationRules(idx, ext, func(uri string) string { return sources[uri] })
	if v.Complete() {
		t.Error("complete before the index is ready")
	}
	idx.MarkReady()
	if !v.Complete() {
		t.Error("not complete with the framework's rules indexed and nothing unread")
	}
	for alias, want := range map[string]string{"int": "integer", "req": "required"} {
		if r, ok := v.Lookup(alias); !ok || r.Name != want {
			t.Errorf("Lookup(%q) = %+v %v, want %s", alias, r, ok, want)
		}
	}
	for _, name := range []string{"gone", "x"} {
		if r, ok := v.Lookup(name); ok {
			t.Errorf("Lookup(%q) = %+v: a short name for a rule that doesn't exist, or outside normalizeRule, is no rule", name, r)
		}
	}
	ext.IndexFile("file:///app/Providers/AppServiceProvider.php", "<?php\nIlluminate\\Support\\Facades\\Validator::extend($name, fn () => true);\n")
	if v.Complete() {
		t.Error("complete while a rule registered under a computed name is unknown")
	}

	empty := NewValidationRules(idx, NewValidationExtensions(idx.GrammarOf), func(string) string { return "" })
	if r, ok := empty.Lookup("int"); ok {
		t.Errorf("a rule parser whose source can't be read expands nothing: %+v", r)
	}
}

func TestValidationExtensionsFindTheValidatorReceivers(t *testing.T) {
	e := NewValidationExtensions(latestGrammar)
	e.IndexFile("file:///app/Providers/RulesProvider.php", `<?php
namespace App\Providers;

use Illuminate\Contracts\Validation\Factory;
use Illuminate\Validation\Factory as ValidationFactory;

class RulesProvider
{
    private Factory $validator;

    public function __construct(private ?ValidationFactory $factory, Factory $notAProperty) {}

    public function boot(Factory $rules): void
    {
        $this->app->make('validator')->extend('made', fn () => true);
        app()->makeWith(Factory::class, [])->extend('made_with', fn () => true);
        \App::make('validator')->extend('facade_made', fn () => true);
        resolve('validator')->extend('resolved', fn () => true);
        resolve(Factory::class)->extend('resolved_factory', fn () => true);
        validator()->extend('helper', fn () => true);
        app(ValidationFactory::class)->extend('app_factory', fn () => true);
        $this->app[Factory::class]->extend('offset_factory', fn () => true);
        $rules->extend('parameter', fn () => true);
        $this->validator->extend('property', fn () => true);
        $this->factory->extend('promoted', fn () => true);
        $local = app('validator');
        $local->extend('local', fn () => true);
        $later = function () use ($rules) {
            $rules->extend('closure_use', fn () => true);
        };
        $arrow = fn () => $rules->extend('arrow', fn () => true);
    }

    public function register(): void
    {
        $rules->extend('other_method', fn () => true);
        $this->notAProperty->extend('not_promoted', fn () => true);
    }
}

function helper(Factory $f): void
{
    $f->extend('function_parameter', fn () => true);
}
`)
	want := "app_factory arrow closure_use facade_made function_parameter helper local made made_with offset_factory parameter promoted property resolved resolved_factory"
	if got := extensionNames(e); got != want {
		t.Errorf("rules:\n got %q\nwant %q", got, want)
	}
	snap := e.snapshot()
	if got := strings.Join(snap.possible, " "); got != "not_promoted other_method" {
		t.Errorf("extend() on receivers the scan can't place: %q", got)
	}
	if snap.incomplete {
		t.Error("every registration here is named")
	}
}

func TestValidationExtensionsPossibleNames(t *testing.T) {
	e := NewValidationExtensions(latestGrammar)
	e.IndexFile("file:///a.php", "<?php\n$this->manager->extend('mongo', fn () => null);\n$this->manager->extend($driver, fn () => null);\nCache::extend('redis_cluster', fn () => null);\n")
	e.IndexFile("file:///b.php", "<?php\n$other->extend('mongo', fn () => null);\n$other->extend('iban', fn () => null);\n")
	before := e.currentVersion()
	snap := e.snapshot()
	if got := strings.Join(snap.possible, " "); got != "iban mongo" {
		t.Errorf("possible names, sorted and unique, without static calls on other classes: %q", got)
	}
	if len(snap.rules) != 0 || snap.incomplete {
		t.Errorf("possible names are no rules and leave the set complete: %+v", snap)
	}
	e.IndexFile("file:///b.php", "<?php\n$other->extend('mongo', fn () => null);\n$other->extend('iban', fn () => null);\n")
	if e.currentVersion() != before {
		t.Error("indexing a file again unchanged keeps the version")
	}
	e.IndexFile("file:///b.php", "")
	if got := strings.Join(e.snapshot().possible, " "); got != "mongo" {
		t.Errorf("a removed file's possible names go with it: %q", got)
	}
}

func TestValidationExtensionsTruncated(t *testing.T) {
	e := NewValidationExtensions(latestGrammar)
	before := e.currentVersion()
	e.SetTruncated(true)
	if !e.snapshot().incomplete || e.currentVersion() == before {
		t.Error("a truncated walk leaves rules unknown")
	}
	at := e.currentVersion()
	e.SetTruncated(true)
	if e.currentVersion() != at {
		t.Error("marking it again changes nothing")
	}
	e.SetTruncated(false)
	if e.snapshot().incomplete {
		t.Error("a full walk reads every file")
	}
	var none *ValidationExtensions
	none.SetTruncated(true)
}

func TestValidationExtensionsWalkTraitsEnumsAndAnonymousClasses(t *testing.T) {
	e := NewValidationExtensions(latestGrammar)
	e.IndexFile("file:///app/Rules.php", `<?php
namespace App;
use Illuminate\Contracts\Validation\Factory;
trait RegistersRules
{
    protected Factory $rules;
    public function registerRules(): void
    {
        $this->rules->extend('from_trait', fn () => true);
    }
}
abstract class AbstractRegistrar
{
    abstract public function register(Factory $f): void;
}
interface Registers
{
    public function register(Factory $f): void;
}
enum Registrar
{
    public function register(Factory $f): void
    {
        $f->extend('from_enum', fn () => true);
    }
}
$made = new class(validator()->extend('in_class_args', fn () => true)) {};
$make()->extend('called_closure', fn () => true);
$this->app->get('validator')->extend('got', fn () => true);
$this->manager->extend();
`)
	if got := extensionNames(e); got != "from_enum from_trait in_class_args" {
		t.Errorf("rules: %q", got)
	}
	if got := strings.Join(e.snapshot().possible, " "); got != "called_closure got" {
		t.Errorf("possible: %q", got)
	}
}
