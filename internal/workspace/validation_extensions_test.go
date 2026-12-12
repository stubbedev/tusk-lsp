package workspace

import (
	"io"
	"log"
	"path/filepath"
	"testing"

	"github.com/Tusk-PHP/lsp/internal/config"
	frameworklaravel "github.com/Tusk-PHP/lsp/internal/framework/laravel"
	"github.com/Tusk-PHP/lsp/internal/symbols"
)

func TestValidationExtensionsFollowIndexing(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"composer.json":           `{"autoload": {"psr-4": {"App\\": "app/"}}}`,
		"bootstrap/app.php":       "<?php\nIlluminate\\Support\\Facades\\Validator::extend('slug', fn () => true);\n",
		"app/Rules/Registers.php": "<?php\nnamespace App\\Rules;\nuse Illuminate\\Support\\Facades\\Validator;\nValidator::extendImplicit('isbn', fn () => true);\n",
	})
	ws := New(Options{RootPath: root, Framework: "laravel", Config: config.DefaultConfig(), Logger: log.New(io.Discard, "", 0), BuiltinProfile: symbols.BuiltinProfile{PHPVersion: "8.3"}})
	ws.IndexWorkspace()
	rules := frameworklaravel.NewValidationRules(ws.Index, ws.ValidationExtensions, func(string) string { return "" })
	for _, name := range []string{"slug", "isbn"} {
		if _, ok := rules.Lookup(name); !ok {
			t.Errorf("%s is registered outside the providers", name)
		}
	}

	uri := symbols.PathToURI(filepath.Join(root, "app/Rules/Registers.php"))
	ws.IndexFile(uri, "<?php\nnamespace App\\Rules;\nuse Illuminate\\Support\\Facades\\Validator;\nValidator::extend('ean', fn () => true);\n")
	if _, ok := rules.Lookup("isbn"); ok {
		t.Error("isbn is gone once its file no longer registers it")
	}
	if _, ok := rules.Lookup("ean"); !ok {
		t.Error("ean comes with the edit")
	}
	ws.RemoveFile(uri)
	if _, ok := rules.Lookup("ean"); ok {
		t.Error("a removed file registers nothing")
	}
}

func TestValidationExtensionsFollowComposerPackages(t *testing.T) {
	root := t.TempDir()
	register := func(rule string) string {
		return "<?php\nnamespace Acme;\nuse Illuminate\\Support\\Facades\\Validator;\nValidator::extend('" + rule + "', fn () => true);\n"
	}
	writeFiles(t, root, map[string]string{
		"composer.json":                  `{"autoload": {"files": ["bootstrap/rules.php"]}}`,
		"bootstrap/rules.php":            "<?php\nIlluminate\\Support\\Facades\\Validator::extend('app_rule', fn () => true);\n",
		"vendor/composer/installed.json": `{"packages": [{"name": "acme/lib", "install-path": "../acme/lib", "autoload": {"psr-4": {"Acme\\": "src/"}}}]}`,
		"vendor/acme/lib/src/Rules.php":  register("acme_rule"),
	})
	ws := New(Options{RootPath: root, Framework: "laravel", Config: config.DefaultConfig(), Logger: log.New(io.Discard, "", 0), BuiltinProfile: symbols.BuiltinProfile{PHPVersion: "8.3"}})
	ws.IndexComposerDependencies()
	rules := frameworklaravel.NewValidationRules(ws.Index, ws.ValidationExtensions, func(string) string { return "" })
	for _, name := range []string{"app_rule", "acme_rule"} {
		if _, ok := rules.Lookup(name); !ok {
			t.Errorf("%s is registered by a file Composer loads", name)
		}
	}

	writeFiles(t, root, map[string]string{"vendor/acme/lib/src/Rules.php": register("acme_patched")})
	refreshPaths(t, ws, root, "vendor/acme/lib/src/Rules.php")
	if _, ok := rules.Lookup("acme_rule"); ok {
		t.Error("acme_rule is gone once the package file no longer registers it")
	}
	if _, ok := rules.Lookup("acme_patched"); !ok {
		t.Error("the package file's new rule is read from disk")
	}

	writeFiles(t, root, map[string]string{"vendor/composer/installed.json": `{"packages": []}`})
	refreshPaths(t, ws, root, "vendor/composer/installed.json")
	if _, ok := rules.Lookup("acme_patched"); ok {
		t.Error("a package Composer removed registers nothing")
	}
	if _, ok := rules.Lookup("app_rule"); !ok {
		t.Error("the project's own rule stays")
	}
}

func TestValidationRulesIncompleteWhenTheWalkStopsAtMaxIndexFiles(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"composer.json":                  `{"autoload": {"psr-4": {"App\\": "app/"}}}`,
		"vendor/composer/installed.json": `{"packages": [{"name": "laravel/framework", "install-path": "../laravel/framework", "autoload": {"psr-4": {"Illuminate\\": "src/Illuminate/"}}}]}`,
		"vendor/laravel/framework/src/Illuminate/Validation/Concerns/ValidatesAttributes.php": "<?php\nnamespace Illuminate\\Validation\\Concerns;\ntrait ValidatesAttributes { public function validateRequired($attribute, $value) {} }\n",
		"app/A.php": "<?php\nnamespace App;\nclass A {}\n",
		"app/B.php": "<?php\nnamespace App;\nclass B {}\n",
	})
	complete := func(limit int) bool {
		cfg := config.DefaultConfig()
		cfg.MaxIndexFiles = limit
		ws := New(Options{RootPath: root, Framework: "laravel", Config: cfg, Logger: log.New(io.Discard, "", 0), BuiltinProfile: symbols.BuiltinProfile{PHPVersion: "8.3"}})
		ws.IndexComposerDependencies()
		ws.IndexWorkspace()
		ws.Index.MarkReady()
		return frameworklaravel.NewValidationRules(ws.Index, ws.ValidationExtensions, func(string) string { return "" }).Complete()
	}
	if !complete(0) {
		t.Error("every rule is known once the whole workspace is read")
	}
	if complete(1) {
		t.Error("files past maxIndexFiles may register rules")
	}
}
